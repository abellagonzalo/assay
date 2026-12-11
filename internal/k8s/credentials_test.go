package k8s_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/abellagonzalo/assay/internal/k8s"
)

// cluster is a fake API server that allows every access review, finds
// nothing else, and records how each request authenticated.
type cluster struct {
	srv *httptest.Server
	// reject is a token it answers 401 to.
	reject string

	mu    sync.Mutex
	auths []string // the Authorization header of each request
	certs []string // the client certificate's common name, per request
}

func newCluster(t *testing.T) *cluster {
	c := &cluster{}
	c.srv = httptest.NewUnstartedServer(http.HandlerFunc(c.handle))
	c.srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	c.srv.StartTLS()
	t.Cleanup(c.srv.Close)
	return c
}

func (c *cluster) handle(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	cn := ""
	if len(r.TLS.PeerCertificates) > 0 {
		cn = r.TLS.PeerCertificates[0].Subject.CommonName
	}
	c.mu.Lock()
	c.auths, c.certs = append(c.auths, auth), append(c.certs, cn)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if c.reject != "" && auth == "Bearer "+c.reject {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Unauthorized","code":401}`))
		return
	}
	if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
		_, _ = w.Write([]byte(`{"kind":"SelfSubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`))
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
}

func (c *cluster) seen() (auths, certs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.auths...), append([]string(nil), c.certs...)
}

// kubeconfig points KUBECONFIG at a kubeconfig for c, whose user is user.
func (c *cluster) kubeconfig(t *testing.T, user string) {
	t.Helper()
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.srv.Certificate().Raw}))
	path := filepath.Join(t.TempDir(), "kubeconfig")
	data := `apiVersion: v1
kind: Config
clusters: [ { name: fake, cluster: { server: "` + c.srv.URL + `", certificate-authority-data: ` + ca + ` } } ]
users: [ { name: fake, user: ` + user + ` } ]
contexts: [ { name: fake, context: { cluster: fake, user: fake } } ]
current-context: fake
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
}

// plugin is an exec plugin that appends a line to the file starts each
// time it runs, then prints the file outputs[n-1] for its nth run, or the
// last when it has run more often.
type plugin struct {
	dir     string
	starts  string
	outputs []string
}

func newPlugin(t *testing.T, outputs ...string) *plugin {
	dir := t.TempDir()
	p := &plugin{dir: dir, starts: filepath.Join(dir, "starts")}
	for i, out := range outputs {
		path := filepath.Join(dir, "out"+string(rune('0'+i)))
		if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
			t.Fatal(err)
		}
		p.outputs = append(p.outputs, path)
	}
	return p
}

// user gives the kubeconfig user entry that runs p, speaking apiVersion.
func (p *plugin) user(apiVersion string) string {
	script := "echo x >> " + p.starts + "; n=$(wc -l < " + p.starts + ")"
	for i, out := range p.outputs {
		if i == len(p.outputs)-1 {
			script += "; cat " + out
			break
		}
		script += "; if [ $n -eq " + string(rune('1'+i)) + " ]; then cat " + out + "; exit 0; fi"
	}
	return `{ exec: { apiVersion: ` + apiVersion + `, command: sh, args: [-c, "` + script + `"], interactiveMode: Never } }`
}

func (p *plugin) runs(t *testing.T) int {
	data, err := os.ReadFile(p.starts)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "x")
}

// execCredential is a plugin's answer.
func execCredential(apiVersion string, status map[string]any) string {
	out, _ := json.Marshal(map[string]any{"apiVersion": apiVersion, "kind": "ExecCredential", "status": status})
	return string(out)
}

const (
	v1      = "client.authentication.k8s.io/v1"
	v1beta1 = "client.authentication.k8s.io/v1beta1"
)

var target = k8s.Target{Namespace: "shop", Kind: "service", Name: "api", Port: 80}

// open opens a tunnel to target, sharing creds, and gives the error:
// the fake finds no target, so a tunnel that got past the access check
// fails as KindTarget.
func open(t *testing.T, creds *k8s.Credentials) *k8s.Error {
	t.Helper()
	tunnel, err := k8s.Open(k8s.WithCredentials(context.Background(), creds), target)
	if err == nil {
		tunnel.Close()
		t.Fatal("Open succeeded against a fake that finds no target")
	}
	var ke *k8s.Error
	if !errors.As(err, &ke) {
		t.Fatalf("Open: %v, not a *k8s.Error", err)
	}
	return ke
}

func credentials(t *testing.T) *k8s.Credentials {
	c := k8s.NewCredentials()
	t.Cleanup(c.Close)
	return c
}

func TestATokenFromTheCredentialPluginAuthenticatesEachRequest(t *testing.T) {
	for _, version := range []string{v1, v1beta1} {
		t.Run(version, func(t *testing.T) {
			c := newCluster(t)
			p := newPlugin(t, execCredential(version, map[string]any{"token": "tok-123"}))
			c.kubeconfig(t, p.user(version))

			if err := open(t, credentials(t)); err.Kind != k8s.KindTarget {
				t.Fatalf("Open: %v (%s), want it past the access check, at the target", err, err.Kind)
			}

			auths, _ := c.seen()
			for i, a := range auths {
				if a != "Bearer tok-123" {
					t.Errorf("request %d: Authorization %q, want Bearer tok-123", i, a)
				}
			}
			if n := p.runs(t); n != 1 {
				t.Errorf("the plugin ran %d times, want once", n)
			}
		})
	}
}

func TestAClientCertificateFromTheCredentialPluginAuthenticates(t *testing.T) {
	c := newCluster(t)
	cert, key := clientCertificate(t, "plugin-user")
	p := newPlugin(t, execCredential(v1, map[string]any{"clientCertificateData": cert, "clientKeyData": key}))
	c.kubeconfig(t, p.user(v1))

	if err := open(t, credentials(t)); err.Kind != k8s.KindTarget {
		t.Fatalf("Open: %v (%s), want it past the access check, at the target", err, err.Kind)
	}

	auths, certs := c.seen()
	if len(certs) == 0 {
		t.Fatal("the cluster got no request")
	}
	for i := range certs {
		if certs[i] != "plugin-user" || auths[i] != "" {
			t.Errorf("request %d: client certificate %q, Authorization %q; want plugin-user and none", i, certs[i], auths[i])
		}
	}
}

func TestAnExpiredTokenRunsThePluginAgainOnTheNextRequest(t *testing.T) {
	c := newCluster(t)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	p := newPlugin(t, execCredential(v1, map[string]any{"token": "tok", "expirationTimestamp": past}))
	c.kubeconfig(t, p.user(v1))

	open(t, credentials(t))

	auths, _ := c.seen()
	if n := p.runs(t); n != len(auths)+1 {
		t.Errorf("the plugin ran %d times for %d requests; an expired token is fetched again for each", n, len(auths))
	}
}

func TestARejectedTokenRunsThePluginAgainOnTheNextRequest(t *testing.T) {
	c := newCluster(t)
	c.reject = "old"
	p := newPlugin(t, execCredential(v1, map[string]any{"token": "old"}), execCredential(v1, map[string]any{"token": "new"}))
	c.kubeconfig(t, p.user(v1))
	creds := credentials(t)

	if err := open(t, creds); err.Kind != k8s.KindCredentials {
		t.Fatalf("first Open: %v (%s), want %s for the rejected token", err, err.Kind, k8s.KindCredentials)
	}
	if err := open(t, creds); err.Kind != k8s.KindTarget {
		t.Fatalf("second Open: %v (%s), want it past the access check with a new token", err, err.Kind)
	}

	if n := p.runs(t); n != 2 {
		t.Errorf("the plugin ran %d times, want twice: once more after the rejection", n)
	}
	auths, _ := c.seen()
	if last := auths[len(auths)-1]; last != "Bearer new" {
		t.Errorf("last request's Authorization %q, want Bearer new", last)
	}
}

func TestAMissingCredentialPluginGivesItsInstallHint(t *testing.T) {
	c := newCluster(t)
	c.kubeconfig(t, `{ exec: { apiVersion: client.authentication.k8s.io/v1, command: no-such-login-helper, interactiveMode: Never, installHint: "install it with brew install login-helper" } }`)

	err := open(t, credentials(t))

	if err.Kind != k8s.KindCredentials || !strings.Contains(err.Error(), "brew install login-helper") {
		t.Errorf("Open: %v (%s), want %s with the install hint", err, err.Kind, k8s.KindCredentials)
	}
	if auths, _ := c.seen(); len(auths) != 0 {
		t.Errorf("the cluster got %d requests; a credential that cannot be had needs none", len(auths))
	}
}

// clientCertificate gives a self-signed client certificate for cn and its
// key, PEM-encoded.
func clientCertificate(t *testing.T, cn string) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}))
}

func TestWhatACredentialPluginLeavesRunningIsKilledWhenTheRunEnds(t *testing.T) {
	c := newCluster(t)
	dir := t.TempDir()
	pidfile := filepath.Join(dir, "pid")
	out := filepath.Join(dir, "out")
	if err := os.WriteFile(out, []byte(execCredential(v1, map[string]any{"token": "tok"})), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "sleep 120 > /dev/null 2>&1 & echo $! > " + pidfile + "; cat " + out
	c.kubeconfig(t, `{ exec: { apiVersion: client.authentication.k8s.io/v1, command: sh, args: [-c, "`+script+`"], interactiveMode: Never } }`)
	creds := k8s.NewCredentials()

	open(t, creds)
	creds.Close()

	data, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for alive(pid) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the plugin's child %d outlived the run", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// alive says whether pid runs and is not a zombie.
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	return err != nil || !strings.Contains(string(stat), ") Z ")
}
