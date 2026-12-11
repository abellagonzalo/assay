package assay_test

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"k8s.io/client-go/kubernetes/scheme"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/internal/k8s"
)

// viaConfig declares an http surface api bound in local with the binding
// fields given, which may set via.
func viaConfig(binding string) string {
	return `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
environments:
  local:
    api: ` + binding + `
`
}

func TestViaWithoutTheEndpointPlaceholderIsAConfigProblem(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://localhost:8080", via: { k8s-port-forward: { namespace: shop, target: svc/api, port: 80 } } }`),
		"flows/a.star": pingFlow,
	})

	p := wantProblem(t, check(t, root), "endpoint_placeholder", ".assay/config.yaml", 0, 0)
	if p.Hint == "" {
		t.Errorf("problem %+v has no hint", p)
	}
}

func TestTheEndpointPlaceholderWithoutViaIsAConfigProblem(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}" }`),
		"flows/a.star": pingFlow,
	})

	wantProblem(t, check(t, root), "endpoint_placeholder", ".assay/config.yaml", 0, 0)
}

func TestAMalformedViaIsABindingProblem(t *testing.T) {
	for name, via := range map[string]string{
		"unknown tunnel":    `{ ssh: { host: x } }`,
		"missing port":      `{ k8s-port-forward: { namespace: shop, target: svc/api } }`,
		"bad target kind":   `{ k8s-port-forward: { namespace: shop, target: deploy/api, port: 80 } }`,
		"unknown key":       `{ k8s-port-forward: { namespace: shop, target: svc/api, port: 80, local_port: 9 } }`,
		"reference":         `{ k8s-port-forward: { namespace: "${env:NS}", target: svc/api, port: 80 } }`,
		"port out of range": `{ k8s-port-forward: { namespace: shop, target: svc/api, port: 70000 } }`,
	} {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{
				"config.yaml":  viaConfig(`{ base_url: "http://{endpoint}", via: ` + via + ` }`),
				"flows/a.star": pingFlow,
			})

			wantProblem(t, check(t, root), "binding_invalid", ".assay/config.yaml", 0, 0)
		})
	}
}

func TestASurfaceTypeWithoutAnEndpointFieldCannotTakeVia(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  shell: { type: terminal }
environments:
  local:
    shell: { via: { k8s-port-forward: { namespace: shop, target: svc/api, port: 80 } } }
`,
		"flows/a.star": passingFlow,
	})

	p := wantProblem(t, check(t, root), "binding_invalid", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "endpoint") {
		t.Errorf("message %q does not say the surface type has no endpoint field", p.Message)
	}
}

// fakeKube is a stand-in for a Kubernetes API server, as far as pre-flight
// talks to one before a tunnel's upgrade: access reviews, services and
// pods. It cannot forward a port.
type fakeKube struct {
	// denied holds the access reviews it denies, as "verb resource" or
	// "verb resource/subresource".
	denied map[string]bool
	// service and pods are what the namespace holds.
	service *corev1.Service
	pods    []corev1.Pod
	// requests counts the requests it got.
	requests atomic.Int32
}

// serve starts the fake and points KUBECONFIG at a kubeconfig for it,
// with user given (a token by default).
func (k *fakeKube) serve(t *testing.T, user string) {
	t.Helper()
	srv := httptest.NewTLSServer(nethttp.HandlerFunc(k.handle))
	t.Cleanup(srv.Close)
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if user == "" {
		user = "{ token: fake-token-123 }"
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	kubeconfig := `apiVersion: v1
kind: Config
clusters: [ { name: fake, cluster: { server: "` + srv.URL + `", certificate-authority-data: ` + ca + ` } } ]
users: [ { name: fake, user: ` + user + ` } ]
contexts: [ { name: fake, context: { cluster: fake, user: fake } } ]
current-context: fake
`
	if err := os.WriteFile(path, []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
}

func (k *fakeKube) handle(w nethttp.ResponseWriter, r *nethttp.Request) {
	k.requests.Add(1)
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == nethttp.MethodPost && strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
		body, _ := io.ReadAll(r.Body)
		obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
		review, ok := obj.(*authorizationv1.SelfSubjectAccessReview)
		if err != nil || !ok {
			nethttp.Error(w, fmt.Sprintf("bad review: %v", err), nethttp.StatusBadRequest)
			return
		}
		attrs := review.Spec.ResourceAttributes
		key := attrs.Verb + " " + attrs.Resource
		if attrs.Subresource != "" {
			key += "/" + attrs.Subresource
		}
		review.Status.Allowed = !k.denied[key]
		review.Kind, review.APIVersion = "SelfSubjectAccessReview", "authorization.k8s.io/v1"
		reply(review)
	case r.Method == nethttp.MethodGet && k.service != nil && r.URL.Path == "/api/v1/namespaces/shop/services/"+k.service.Name:
		reply(k.service)
	case r.Method == nethttp.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods":
		reply(&corev1.PodList{Items: k.pods})
	default:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(nethttp.StatusNotFound)
		_ = json.NewEncoder(w).Encode(&metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404, Message: r.URL.Path + " not found"})
	}
}

// viaService is a binding of api through a port-forward to svc/api in shop.
const viaService = `{ base_url: "http://{endpoint}", via: { k8s-port-forward: { namespace: shop, target: svc/api, port: 80 } } }`

func TestDeniedPortForwardAccessFailsPreflight(t *testing.T) {
	kube := &fakeKube{denied: map[string]bool{"create pods/portforward": true}}
	kube.serve(t, "")
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	problems := preflightFailure(t, root, assay.RunOptions{})

	p := wantProblem(t, problems, "k8s_forbidden", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "pods/portforward") {
		t.Errorf("message %q does not name the access denied", p.Message)
	}
}

// apiService is svc/api in shop, selecting app=api, whose port 80 goes to
// the pods' port named http.
func apiService() *corev1.Service {
	return &corev1.Service{
		TypeMeta:   metav1.TypeMeta{Kind: "Service", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "shop"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "api"},
			Ports:    []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromString("http")}},
		},
	}
}

// apiPod is a pod of svc/api, ready or not.
func apiPod(name string, ready bool) corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", Labels: map[string]string{"app": "api"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}},
	}
}

func TestAServiceWithoutAReadyPodFailsPreflight(t *testing.T) {
	kube := &fakeKube{service: apiService(), pods: []corev1.Pod{apiPod("api-1", false)}}
	kube.serve(t, "")
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_target", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "Ready") {
		t.Errorf("message %q does not say there is no Ready pod", p.Message)
	}
}

func TestAMissingTargetFailsPreflight(t *testing.T) {
	kube := &fakeKube{}
	kube.serve(t, "")
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_target", ".assay/config.yaml", 0, 0)
}

func TestACredentialPluginThatNeedsAPromptFailsPreflightWithoutATTY(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = devNull
	t.Cleanup(func() { os.Stdin = stdin; devNull.Close() })
	kube := &fakeKube{}
	kube.serve(t, `{ exec: { apiVersion: client.authentication.k8s.io/v1, command: login-helper, interactiveMode: Always } }`)
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_credentials", ".assay/config.yaml", 0, 0)
	if n := kube.requests.Load(); n != 0 {
		t.Errorf("the cluster got %d requests; a credential that cannot be had needs none", n)
	}
}

func TestAFailingCredentialPluginFailsPreflight(t *testing.T) {
	kube := &fakeKube{}
	kube.serve(t, `{ exec: { apiVersion: client.authentication.k8s.io/v1, command: sh, args: [-c, "echo token expired >&2; exit 1"], interactiveMode: Never } }`)
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_credentials", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "token expired") {
		t.Errorf("message %q does not quote the plugin's stderr", p.Message)
	}
}

func TestAMissingKubeconfigContextFailsPreflight(t *testing.T) {
	kube := &fakeKube{}
	kube.serve(t, "")
	binding := `{ base_url: "http://{endpoint}", via: { k8s-port-forward: { context: elsewhere, namespace: shop, target: svc/api, port: 80 } } }`
	root := project(t, map[string]string{"config.yaml": viaConfig(binding), "flows/a.star": pingFlow})

	wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_config", ".assay/config.yaml", 0, 0)
}

func TestATunnelThatDoesNotComeUpFailsPreflight(t *testing.T) {
	// The fake answers the port-forward upgrade with 404, as a server
	// that cannot forward would.
	kube := &fakeKube{service: apiService(), pods: []corev1.Pod{apiPod("api-1", false), apiPod("api-2", true)}}
	kube.serve(t, "")
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_tunnel", ".assay/config.yaml", 0, 0)
	if !strings.Contains(p.Message, "api-2") {
		t.Errorf("message %q does not name the Ready pod it forwarded to", p.Message)
	}
}

func TestAViaBindingNoSelectedFlowUsesOpensNoTunnel(t *testing.T) {
	kube := &fakeKube{denied: map[string]bool{"get services": true}}
	kube.serve(t, "")
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  api: { type: http }
  shell: { type: terminal }
environments:
  local:
    api: ` + viaService + `
    shell: {}
`,
		"flows/a.star": "\"\"\"Runs true.\"\"\"\ndef verify(ctx, shell):\n    ctx.step(\"Run\")\n    shell.run([\"true\"])\n",
	})

	res := runPreflight(t, root, assay.RunOptions{})

	if res.Outcome != assay.OutcomeCompleted || len(res.Problems) != 0 {
		t.Errorf("outcome %q, problems %+v; want completed without problems", res.Outcome, res.Problems)
	}
	if n := kube.requests.Load(); n != 0 {
		t.Errorf("the cluster got %d requests; a via binding no flow uses opens no tunnel", n)
	}
}

func TestACustomSurfaceTypeTakesViaThroughAFieldMarkedEndpoint(t *testing.T) {
	registerSurfaceType(t, (&bus{}).surfaceType())
	config := func(binding string) string {
		return `version: 1
defaults: { environment: local }
surfaces:
  events: { type: bus }
environments:
  local:
    events: ` + binding + `
`
	}
	flowSrc := "\"\"\"Publishes.\"\"\"\ndef verify(ctx, events):\n    ctx.step(\"Publish\")\n    events.publish(\"x\")\n"
	via := `via: { k8s-port-forward: { namespace: shop, target: svc/bus, port: 9092 } }`

	ok := project(t, map[string]string{"config.yaml": config(`{ brokers: "{endpoint}", ` + via + ` }`), "flows/a.star": flowSrc})
	if problems := check(t, ok); len(problems) != 0 && problemCodes(problems) != "environment_not_checked" {
		t.Errorf("problems = %s, want none", problemCodes(problems))
	}
	missing := project(t, map[string]string{"config.yaml": config(`{ brokers: "localhost:9092", ` + via + ` }`), "flows/a.star": flowSrc})
	wantProblem(t, check(t, missing), "endpoint_placeholder", ".assay/config.yaml", 0, 0)
}

// withoutTTY points stdin at /dev/null for the test.
func withoutTTY(t *testing.T) {
	t.Helper()
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = devNull
	t.Cleanup(func() { os.Stdin = stdin; devNull.Close() })
}

// shortCredentialTimeout shortens k8s.CredentialTimeout for the test.
func shortCredentialTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := k8s.CredentialTimeout
	k8s.CredentialTimeout = d
	t.Cleanup(func() { k8s.CredentialTimeout = old })
}

// blockingPlugin is a kube user whose exec plugin appends a line to
// starts, writes its pid (its process group's) to pidfile and waits for a
// login that never comes.
func blockingPlugin(starts, pidfile string) string {
	script := fmt.Sprintf("echo started >> %s; echo $$ > %s; sleep 120", starts, pidfile)
	// v1beta1, where interactiveMode may be left unset (IfAvailable).
	return `{ exec: { apiVersion: client.authentication.k8s.io/v1beta1, command: sh, args: [-c, "` + script + `"] } }`
}

func TestABlockingCredentialPluginFailsPreflightWithinTheCredentialTimeoutAndIsKilled(t *testing.T) {
	withoutTTY(t)
	shortCredentialTimeout(t, 500*time.Millisecond)
	dir := t.TempDir()
	starts, pidfile := filepath.Join(dir, "starts"), filepath.Join(dir, "pid")
	kube := &fakeKube{}
	kube.serve(t, blockingPlugin(starts, pidfile))
	root := project(t, map[string]string{"config.yaml": viaConfig(viaService), "flows/a.star": pingFlow})

	begin := time.Now()
	p := wantProblem(t, preflightFailure(t, root, assay.RunOptions{}), "k8s_credentials", ".assay/config.yaml", 0, 0)

	if took := time.Since(begin); took > 3*time.Second {
		t.Errorf("pre-flight took %s; the credential timeout is 500ms", took)
	}
	for _, want := range []string{"sh", "500ms", "waiting for a login", "kubectl"} {
		if !strings.Contains(p.Message+p.Hint, want) {
			t.Errorf("problem %+v does not mention %q", p, want)
		}
	}
	data, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatalf("the plugin did not write its pid: %v", err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(-pgid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			t.Fatalf("the plugin's process group %d is still alive after the run", pgid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSurfacesOnOneKubeUserShareOneCredentialPluginRun(t *testing.T) {
	withoutTTY(t)
	shortCredentialTimeout(t, 300*time.Millisecond)
	dir := t.TempDir()
	starts := filepath.Join(dir, "starts")
	kube := &fakeKube{}
	kube.serve(t, blockingPlugin(starts, filepath.Join(dir, "pid")))
	root := project(t, map[string]string{
		"config.yaml": `version: 1
defaults: { environment: local }
surfaces:
  a: { type: http }
  b: { type: http }
  c: { type: http }
environments:
  local:
    a: ` + viaService + `
    b: ` + viaService + `
    c: ` + viaService + `
`,
		"flows/a.star": "\"\"\"Pings three.\"\"\"\ndef verify(ctx, a, b, c):\n    ctx.step(\"Ping\")\n    a.get(\"/\")\n    b.get(\"/\")\n    c.get(\"/\")\n",
	})

	problems := preflightFailure(t, root, assay.RunOptions{})

	n := 0
	for _, p := range problems {
		if p.Code == "k8s_credentials" {
			n++
		}
	}
	if n != 3 {
		t.Errorf("problems = %+v; want k8s_credentials for each of the three surfaces", problems)
	}
	data, _ := os.ReadFile(starts)
	if got := strings.Count(string(data), "started"); got != 1 {
		t.Errorf("the plugin started %d times; want once for the one kube user", got)
	}
}
