// Package k8s opens Kubernetes port-forward tunnels, so that a binding can
// reach an in-cluster service from outside the cluster. Every step that
// can fail before the tunnel is up (the kubeconfig, credentials, access,
// the target) fails with an *Error of its own Kind, so that pre-flight can
// say what to fix.
package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/term"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/klog/v2"
)

// Kind says which step of opening a tunnel failed.
type Kind string

// The kinds of failure, one per step.
const (
	// KindConfig: the kubeconfig cannot be loaded, or lacks the context.
	KindConfig Kind = "k8s_config"
	// KindCredentials: the credentials cannot be had, e.g. an exec plugin
	// that fails or needs a prompt without a TTY.
	KindCredentials Kind = "k8s_credentials"
	// KindForbidden: the user may not do what a port-forward needs.
	KindForbidden Kind = "k8s_forbidden"
	// KindTarget: the target does not exist, has no Ready pod, or does
	// not expose the port.
	KindTarget Kind = "k8s_target"
	// KindTunnel: the cluster cannot be reached, or the tunnel does not
	// come up.
	KindTunnel Kind = "k8s_tunnel"
)

// Error is a tunnel that could not be opened.
type Error struct {
	Kind Kind
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func fail(kind Kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// Target is what a tunnel forwards to: Port of Target (svc/<name> or
// pod/<name>) in Namespace, through the kubeconfig context Context, or the
// current one when it is empty.
type Target struct {
	Context   string
	Namespace string
	Kind      string // "pod" or "service"
	Name      string
	Port      int
}

func (t Target) String() string {
	return fmt.Sprintf("%s/%s:%d in namespace %s", t.Kind, t.Name, t.Port, t.Namespace)
}

// StepTimeout bounds each step that talks to the cluster, so that a stuck
// API server cannot hang a run, and an exec credential plugin's run when
// stdin is a TTY, so that a person has time to log in.
var StepTimeout = 30 * time.Second

// Tunnel is an open port-forward.
type Tunnel struct {
	addr string

	target Target
	cancel context.CancelFunc
	done   chan struct{} // closed once the tunnel stops listening
	err    error         // why it stopped, set before done is closed
	closed atomic.Bool
	once   sync.Once
}

// Addr is the tunnel's local address, 127.0.0.1:<port>.
func (t *Tunnel) Addr() string { return t.addr }

// Close tears the tunnel down and waits for it to stop listening.
func (t *Tunnel) Close() error {
	t.once.Do(func() {
		t.closed.Store(true)
		t.cancel()
		<-t.done
	})
	return nil
}

// Dropped says why the tunnel stopped, other than by Close, waiting up to
// wait for it to: a connection that just failed may have failed because
// the tunnel is going down. It is nil while the tunnel is up.
func (t *Tunnel) Dropped(wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-t.done:
	case <-timer.C:
		return nil
	}
	if t.closed.Load() {
		return nil
	}
	why := "it stopped"
	if t.err != nil {
		why = t.err.Error()
	}
	return fmt.Errorf("the port-forward to %s dropped: %s", t.target, why)
}

// Open opens a tunnel to target. The kubeconfig is found as kubectl finds
// it: KUBECONFIG, then ~/.kube/config; target.Context picks the context.
// An exec credential plugin's credential is fetched up front, without a
// prompt when stdin is not a TTY, and shared with the other tunnels on the
// same kubeconfig user through the Credentials ctx carries
// (WithCredentials). It checks with a SelfSubjectAccessReview that the user may get
// services, list pods, and get and create pods/portforward; resolves a
// service to a Ready pod, and its port to the pod's, as kubectl does; and
// dials WebSocket first, falling back to SPDY.
//
// A tunnel that drops stops listening, so that later connections are
// refused rather than left hanging; connections open at the time end.
func Open(ctx context.Context, target Target) (*Tunnel, error) {
	cfg, u, err := restConfig(ctx, target.Context)
	if err != nil {
		return nil, err
	}
	if u != nil {
		if err := useCredentials(ctx, cfg, u); err != nil {
			return nil, err
		}
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fail(KindConfig, "kubeconfig: %v", err)
	}
	if err := checkAccess(ctx, client, target); err != nil {
		return nil, err
	}
	pod, port, err := resolve(ctx, client, target)
	if err != nil {
		return nil, err
	}
	return forward(ctx, cfg, client, target, pod, port)
}

// restConfig loads the kubeconfig for the context name, or the current one. When
// its user has an exec credential plugin, it gives that user's entry in
// the Credentials ctx carries, or in ones of its own for this tunnel.
func restConfig(ctx context.Context, name string) (*rest.Config, *user, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	loader := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: name})
	cfg, err := loader.ClientConfig()
	if err != nil {
		hint := ""
		if clientcmd.IsEmptyConfig(err) {
			hint = " (set KUBECONFIG, or create ~/.kube/config)"
		}
		return nil, nil, fail(KindConfig, "kubeconfig: %v%s", err, hint)
	}
	cfg.WarningHandler = rest.NoWarnings{}
	exec := cfg.ExecProvider
	if exec == nil {
		return cfg, nil, nil
	}
	raw, err := loader.RawConfig()
	if err != nil {
		return nil, nil, fail(KindConfig, "kubeconfig: %v", err)
	}
	if name == "" {
		name = raw.CurrentContext
	}
	key := "context " + name
	if kc := raw.Contexts[name]; kc != nil {
		key = "user " + kc.AuthInfo
	}
	var cluster *execCluster
	if exec.ProvideClusterInfo {
		if cluster, err = clusterInfo(cfg); err != nil {
			return nil, nil, fail(KindConfig, "kubeconfig: %v", err)
		}
		// The plugin is told of the cluster, so its answer may be for
		// that cluster only.
		key += " on " + cluster.Server
	}
	creds := credentialsFrom(ctx)
	if creds == nil {
		creds = NewCredentials()
		// Nothing closes these; a plugin they run is still bounded by
		// its timeout.
	}
	return cfg, creds.user(key, exec, cluster, name), nil
}

// bounded runs f under ctx with StepTimeout, giving up on it if it does
// not return in time, such as a request to a stuck API server that does
// not watch ctx. A step that times out fails as kind.
func bounded(ctx context.Context, what string, kind Kind, f func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, StepTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fail(kind, "%s: no answer within %s", what, StepTimeout)
		}
		return ctx.Err()
	}
}

// classify gives the Error for err, from a request to the cluster made to
// do what.
func classify(what string, err error) error {
	var e *Error
	switch {
	case errors.As(err, &e), errors.Is(err, context.Canceled):
		return err
	case strings.Contains(err.Error(), "getting credentials") || strings.Contains(err.Error(), "exec plugin"):
		return fail(KindCredentials, "%s: %v", what, err)
	case apierrors.IsUnauthorized(err):
		return fail(KindCredentials, "%s: the cluster rejected the credentials: %v", what, err)
	case apierrors.IsForbidden(err):
		return fail(KindForbidden, "%s: %v", what, err)
	}
	return fail(KindTunnel, "%s: %v", what, err)
}

// access is one permission a port-forward needs.
type access struct{ verb, resource, subresource string }

func (a access) String() string {
	if a.subresource != "" {
		return a.verb + " " + a.resource + "/" + a.subresource
	}
	return a.verb + " " + a.resource
}

var needed = []access{{"get", "services", ""}, {"list", "pods", ""}, {"get", "pods", "portforward"}, {"create", "pods", "portforward"}}

// checkAccess asks the cluster whether the user may do what a
// port-forward needs in the target's namespace.
func checkAccess(ctx context.Context, client kubernetes.Interface, target Target) error {
	var denied []string
	err := bounded(ctx, "checking access", KindTunnel, func(ctx context.Context) error {
		for _, a := range needed {
			review := &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authorizationv1.ResourceAttributes{Namespace: target.Namespace, Verb: a.verb, Resource: a.resource, Subresource: a.subresource},
			}}
			res, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
			if err != nil {
				return classify("checking access", err)
			}
			if !res.Status.Allowed {
				denied = append(denied, a.String())
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(denied) > 0 {
		return fail(KindForbidden, "not allowed to %s in namespace %s; a port-forward needs %s", strings.Join(denied, ", "), target.Namespace, accessList())
	}
	return nil
}

func accessList() string {
	var out []string
	for _, a := range needed {
		out = append(out, a.String())
	}
	return strings.Join(out, ", ")
}

// resolve gives the pod to forward to and the pod's port, resolving a
// service to a Ready pod it selects and its port to the target port, as
// kubectl does.
func resolve(ctx context.Context, client kubernetes.Interface, target Target) (pod string, port int, err error) {
	err = bounded(ctx, "finding "+target.Kind+"/"+target.Name, KindTunnel, func(ctx context.Context) error {
		pods := client.CoreV1().Pods(target.Namespace)
		if target.Kind == "pod" {
			p, err := pods.Get(ctx, target.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return fail(KindTarget, "pod %s not found in namespace %s", target.Name, target.Namespace)
			}
			if err != nil {
				return classify("finding pod/"+target.Name, err)
			}
			if p.Status.Phase != corev1.PodRunning {
				return fail(KindTarget, "pod %s is %s, not Running", target.Name, p.Status.Phase)
			}
			pod, port = p.Name, target.Port
			return nil
		}
		svc, err := client.CoreV1().Services(target.Namespace).Get(ctx, target.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return fail(KindTarget, "service %s not found in namespace %s", target.Name, target.Namespace)
		}
		if err != nil {
			return classify("finding svc/"+target.Name, err)
		}
		if len(svc.Spec.Selector) == 0 {
			return fail(KindTarget, "service %s has no selector, so no pod to forward to", target.Name)
		}
		list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(svc.Spec.Selector).String()})
		if err != nil {
			return classify("listing the pods of svc/"+target.Name, err)
		}
		p := readyPod(list.Items)
		if p == nil {
			return fail(KindTarget, "service %s has no Ready pod (%d selected)", target.Name, len(list.Items))
		}
		pod = p.Name
		port, err = podPort(svc, p, target.Port)
		return err
	})
	return pod, port, err
}

// readyPod gives the Ready, Running pod to forward to, preferring the
// oldest, or nil.
func readyPod(pods []corev1.Pod) *corev1.Pod {
	var ready []*corev1.Pod
	for i := range pods {
		p := &pods[i]
		if p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning && isReady(p) {
			ready = append(ready, p)
		}
	}
	if len(ready) == 0 {
		return nil
	}
	slices.SortStableFunc(ready, func(a, b *corev1.Pod) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp.Time); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return ready[0]
}

func isReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podPort maps a service's port to the pod's: its targetPort, by number,
// or by name among the pod's container ports.
func podPort(svc *corev1.Service, pod *corev1.Pod, port int) (int, error) {
	for _, sp := range svc.Spec.Ports {
		if int(sp.Port) != port {
			continue
		}
		tp := sp.TargetPort
		switch {
		case tp.Type == intstr.Int && tp.IntVal == 0:
			return port, nil
		case tp.Type == intstr.Int:
			return int(tp.IntVal), nil
		}
		for _, c := range pod.Spec.Containers {
			for _, cp := range c.Ports {
				if cp.Name == tp.StrVal {
					return int(cp.ContainerPort), nil
				}
			}
		}
		return 0, fail(KindTarget, "pod %s has no container port named %q, the target port of service %s's port %d", pod.Name, tp.StrVal, svc.Name, port)
	}
	var ports []string
	for _, sp := range svc.Spec.Ports {
		ports = append(ports, strconv.Itoa(int(sp.Port)))
	}
	return 0, fail(KindTarget, "service %s has no port %d (it has %s)", svc.Name, port, strings.Join(ports, ", "))
}

// forward opens the tunnel to port of pod and waits until it listens.
func forward(ctx context.Context, cfg *rest.Config, client *kubernetes.Clientset, target Target, pod string, port int) (*Tunnel, error) {
	url := client.CoreV1().RESTClient().Post().Resource("pods").Namespace(target.Namespace).Name(pod).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return nil, fail(KindConfig, "kubeconfig: %v", err)
	}
	spdyDialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	wsDialer, err := portforward.NewSPDYOverWebsocketDialer(url, cfg)
	if err != nil {
		return nil, fail(KindConfig, "kubeconfig: %v", err)
	}
	dialer := portforward.NewFallbackDialer(wsDialer, spdyDialer, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})

	// The tunnel outlives ctx, which only bounds opening it; client-go's
	// own complaints go nowhere, since what matters reaches the caller.
	life, cancel := context.WithCancel(klog.NewContext(context.Background(), logr.Discard()))
	ready := make(chan struct{})
	pf, err := portforward.NewOnAddressesWithContext(life, dialer, []string{"127.0.0.1"}, []string{"0:" + strconv.Itoa(port)}, ready, io.Discard, io.Discard)
	if err != nil {
		cancel()
		return nil, fail(KindTunnel, "port-forward to %s: %v", target, err)
	}
	t := &Tunnel{target: target, cancel: cancel, done: make(chan struct{})}
	errc := make(chan error, 1)
	go func() {
		t.err = pf.ForwardPorts()
		close(t.done)
		errc <- t.err
	}()
	timer := time.NewTimer(StepTimeout)
	defer timer.Stop()
	select {
	case <-ready:
	case err := <-errc:
		cancel()
		if err == nil {
			err = errors.New("stopped before it listened")
		}
		return nil, classify(fmt.Sprintf("port-forward to %s (pod %s)", target, pod), err)
	case <-timer.C:
		_ = t.Close()
		return nil, fail(KindTunnel, "port-forward to %s (pod %s): not up within %s", target, pod, StepTimeout)
	case <-ctx.Done():
		_ = t.Close()
		return nil, ctx.Err()
	}
	ports, err := pf.GetPorts()
	if err != nil || len(ports) == 0 {
		_ = t.Close()
		return nil, fail(KindTunnel, "port-forward to %s: no local port: %v", target, err)
	}
	t.addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(ports[0].Local)))
	return t, nil
}

// isTTY says whether f is a terminal: a person may answer a prompt on it.
// /dev/null, a character device too, is not.
func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
