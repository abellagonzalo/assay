package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// CredentialTimeout bounds one run of an exec credential plugin when
// stdin is not a TTY: nobody can log in then, so a plugin that does not
// answer by then is waiting for a login that will not come. With a TTY a
// run is bounded by StepTimeout, so that a person has time to log in.
var CredentialTimeout = 10 * time.Second

// Credentials holds what the exec credential plugins of a run gave, one
// result per kubeconfig user, so that every tunnel on that user shares
// it: a credential while it has not expired, a failure for good. Close it
// when the run ends: it kills the plugins still running, and runs none
// after.
//
// assay runs exec plugins itself, rather than through client-go, so that
// it can bound them and kill their process groups (ADR 0004).
type Credentials struct {
	life context.Context
	end  context.CancelFunc

	mu     sync.Mutex
	users  map[string]*user
	groups []int // the process groups of the plugins started
}

// NewCredentials gives an empty Credentials, for one run.
func NewCredentials() *Credentials {
	life, cancel := context.WithCancel(context.Background())
	return &Credentials{life: life, end: cancel, users: map[string]*user{}}
}

// Close kills the plugins still running, and what any plugin left
// running in its process group, and makes any later run fail.
func (c *Credentials) Close() {
	c.end()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.groups {
		_ = syscall.Kill(-g, syscall.SIGKILL)
	}
	c.groups = nil
}

// started records the process group of a plugin, for Close to kill.
func (c *Credentials) started(pgid int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.groups = append(c.groups, pgid)
}

type credentialsKey struct{}

// WithCredentials gives ctx carrying c, for Open to share.
func WithCredentials(ctx context.Context, c *Credentials) context.Context {
	return context.WithValue(ctx, credentialsKey{}, c)
}

func credentialsFrom(ctx context.Context) *Credentials {
	c, _ := ctx.Value(credentialsKey{}).(*Credentials)
	return c
}

// user gives the entry for the kubeconfig user key, whose plugin is exec
// and whose cluster, as the plugin may be told it, is cluster.
func (c *Credentials) user(key string, exec *clientcmdapi.ExecConfig, cluster *execCluster, kubeContext string) *user {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.users[key]
	if u == nil {
		u = &user{creds: c, exec: exec, cluster: cluster, context: kubeContext}
		c.users[key] = u
	}
	return u
}

// user is one kubeconfig user's exec plugin and what it last gave.
type user struct {
	creds   *Credentials
	exec    *clientcmdapi.ExecConfig
	cluster *execCluster
	context string // the kubeconfig context, for the hint to log in

	mu   sync.Mutex
	cred *credential
	err  error // a failure, given again without running the plugin
}

// credential is what a plugin gave.
type credential struct {
	token     string
	cert, key []byte
	expires   time.Time // zero when it does not expire
}

func (c *credential) valid() bool { return c.expires.IsZero() || time.Now().Before(c.expires) }

// get gives the user's credential, running the plugin when there is none
// yet or it has expired. A failure is kept and given again; a run cut
// short by ctx is not.
func (u *user) get(ctx context.Context) (*credential, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.err != nil {
		return nil, u.err
	}
	if u.cred != nil && u.cred.valid() {
		return u.cred, nil
	}
	cred, err := u.run(ctx)
	if err != nil {
		if ctx.Err() == nil {
			u.err = err
		}
		return nil, err
	}
	u.cred = cred
	return cred, nil
}

// reject drops cred, which the cluster rejected, so that the next request
// runs the plugin again.
func (u *user) reject(cred *credential) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cred == cred {
		u.cred = nil
	}
}

// maxStderr bounds the stderr a failed plugin's problem quotes.
const maxStderr = 512

// run runs the plugin as client-go would, but in a process group of its
// own that is killed when its time is up, ctx is done or the run ends.
func (u *user) run(ctx context.Context) (*credential, error) {
	e := u.exec
	tty := isTTY(os.Stdin)
	if !tty && e.InteractiveMode == clientcmdapi.AlwaysExecInteractiveMode {
		return nil, fail(KindCredentials, "the exec credential plugin %q needs a prompt (interactiveMode: Always), and stdin is not a TTY", e.Command)
	}
	interactive := tty && e.InteractiveMode != clientcmdapi.NeverExecInteractiveMode
	timeout := CredentialTimeout
	if tty {
		timeout = StepTimeout
	}
	life := u.creds.life
	if err := life.Err(); err != nil {
		return nil, fail(KindCredentials, "the exec credential plugin %q: the run has ended", e.Command)
	}
	info, err := execInfo(e.APIVersion, interactive, u.cluster)
	if err != nil {
		return nil, fail(KindCredentials, "the exec credential plugin %q: %v", e.Command, err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(life, cancel)
	defer stop()
	cmd := exec.CommandContext(runCtx, e.Command, e.Args...)
	cmd.Env = os.Environ()
	for _, v := range e.Env {
		cmd.Env = append(cmd.Env, v.Name+"="+v.Value)
	}
	cmd.Env = append(cmd.Env, "KUBERNETES_EXEC_INFO="+string(info))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if interactive {
		// A person may have to answer it: it gets the terminal, and
		// what it says reaches them.
		cmd.Stdin = os.Stdin
		cmd.Stderr = io.MultiWriter(&stderr, os.Stderr)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if err = cmd.Start(); err == nil {
		u.creds.started(cmd.Process.Pid)
		err = cmd.Wait()
	}
	switch {
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		msg := fmt.Sprintf("the exec credential plugin %q was not found", e.Command)
		if e.InstallHint != "" {
			msg += ": " + strings.TrimSpace(e.InstallHint)
		}
		return nil, fail(KindCredentials, "%s", msg)
	case ctx.Err() != nil:
		// Cut short by the caller, such as a step's own bound: that
		// says nothing about the plugin.
		return nil, ctx.Err()
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return nil, fail(KindCredentials, "the exec credential plugin %q gave no credential within %s; it is probably waiting for a login: run kubectl%s get pods in a terminal to log in, then run assay again", e.Command, timeout, contextFlag(u.context))
	case life.Err() != nil:
		return nil, fail(KindCredentials, "the exec credential plugin %q: the run ended before it answered", e.Command)
	case err != nil:
		return nil, fail(KindCredentials, "the exec credential plugin %q failed (%v)%s", e.Command, err, stderrTail(stderr.String()))
	}
	cred, err := parseCredential(e.APIVersion, stdout.Bytes())
	if err != nil {
		return nil, fail(KindCredentials, "the exec credential plugin %q: %v", e.Command, err)
	}
	return cred, nil
}

func contextFlag(kubeContext string) string {
	if kubeContext == "" {
		return ""
	}
	return " --context " + kubeContext
}

// stderrTail gives "; stderr: " and the last line of a plugin's stderr, or
// nothing when it is empty.
func stderrTail(stderr string) string {
	s := strings.TrimSpace(stderr)
	if s == "" {
		return ""
	}
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[i+1:])
	}
	if len(s) > maxStderr {
		s = s[:maxStderr] + "…"
	}
	return "; stderr: " + s
}

// The ExecCredential API versions a plugin may speak.
var execAPIVersions = map[string]bool{
	"client.authentication.k8s.io/v1":      true,
	"client.authentication.k8s.io/v1beta1": true,
}

// execCluster is the cluster a plugin is told of, in
// KUBERNETES_EXEC_INFO, when its provideClusterInfo is set.
type execCluster struct {
	Server                   string          `json:"server"`
	TLSServerName            string          `json:"tls-server-name,omitempty"`
	InsecureSkipTLSVerify    bool            `json:"insecure-skip-tls-verify,omitempty"`
	CertificateAuthorityData []byte          `json:"certificate-authority-data,omitempty"`
	ProxyURL                 string          `json:"proxy-url,omitempty"`
	DisableCompression       bool            `json:"disable-compression,omitempty"`
	Config                   json.RawMessage `json:"config,omitempty"`
}

// clusterInfo gives the cluster of cfg as an exec plugin is told it.
func clusterInfo(cfg *rest.Config) (*execCluster, error) {
	c, err := rest.ConfigToExecCluster(cfg)
	if err != nil {
		return nil, err
	}
	out := &execCluster{
		Server: c.Server, TLSServerName: c.TLSServerName, InsecureSkipTLSVerify: c.InsecureSkipTLSVerify,
		CertificateAuthorityData: c.CertificateAuthorityData, ProxyURL: c.ProxyURL, DisableCompression: c.DisableCompression,
	}
	switch obj := c.Config.(type) {
	case nil:
	case *runtime.Unknown:
		out.Config = obj.Raw
	default:
		if out.Config, err = json.Marshal(obj); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// execInfo gives KUBERNETES_EXEC_INFO.
func execInfo(apiVersion string, interactive bool, cluster *execCluster) ([]byte, error) {
	if !execAPIVersions[apiVersion] {
		return nil, fmt.Errorf("apiVersion %q is not supported (use client.authentication.k8s.io/v1 or v1beta1)", apiVersion)
	}
	type spec struct {
		Interactive bool         `json:"interactive"`
		Cluster     *execCluster `json:"cluster,omitempty"`
	}
	return json.Marshal(struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Spec       spec   `json:"spec"`
	}{apiVersion, "ExecCredential", spec{interactive, cluster}})
}

// parseCredential reads the ExecCredential a plugin printed.
func parseCredential(apiVersion string, out []byte) (*credential, error) {
	var ec struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Status     *struct {
			Token                 string     `json:"token"`
			ClientCertificateData string     `json:"clientCertificateData"`
			ClientKeyData         string     `json:"clientKeyData"`
			ExpirationTimestamp   *time.Time `json:"expirationTimestamp"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &ec); err != nil {
		return nil, fmt.Errorf("it did not print an ExecCredential: %v", err)
	}
	switch {
	case ec.Kind != "ExecCredential":
		return nil, fmt.Errorf("it printed kind %q, not ExecCredential", ec.Kind)
	case ec.APIVersion != apiVersion:
		return nil, fmt.Errorf("it printed apiVersion %q; the kubeconfig asks for %q", ec.APIVersion, apiVersion)
	case ec.Status == nil:
		return nil, errors.New("its ExecCredential has no status")
	}
	s := ec.Status
	cred := &credential{token: s.Token}
	if s.ExpirationTimestamp != nil {
		cred.expires = *s.ExpirationTimestamp
	}
	if (s.ClientCertificateData == "") != (s.ClientKeyData == "") {
		return nil, errors.New("its ExecCredential has only one of clientCertificateData and clientKeyData")
	}
	if s.ClientCertificateData != "" {
		cred.cert, cred.key = []byte(s.ClientCertificateData), []byte(s.ClientKeyData)
	}
	if cred.token == "" && cred.cert == nil {
		return nil, errors.New("its ExecCredential has neither a token nor a client certificate")
	}
	return cred, nil
}

// useCredentials gives cfg the credential of u, fetching it now, and
// takes the plugin away from client-go. A token goes on each request
// through a source that runs the plugin again once it has expired or
// the cluster rejected it; a client certificate is fixed for the tunnel.
func useCredentials(ctx context.Context, cfg *rest.Config, u *user) error {
	cred, err := u.get(ctx)
	if err != nil {
		return err
	}
	cfg.ExecProvider = nil
	if cred.cert != nil {
		cfg.CertData, cfg.KeyData = cred.cert, cred.key
		cfg.CertFile, cfg.KeyFile = "", ""
	}
	if cred.token != "" {
		cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return &tokenSource{user: u, next: rt} })
	}
	return nil
}

// tokenSource puts the user's token on each request.
type tokenSource struct {
	user *user
	next http.RoundTripper
}

func (s *tokenSource) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") != "" {
		return s.next.RoundTrip(req)
	}
	cred, err := s.user.get(req.Context())
	if err != nil {
		return nil, fmt.Errorf("getting credentials: %w", err)
	}
	req = req.Clone(req.Context())
	if cred.token != "" {
		req.Header.Set("Authorization", "Bearer "+cred.token)
	}
	res, err := s.next.RoundTrip(req)
	if err == nil && res.StatusCode == http.StatusUnauthorized {
		s.user.reject(cred)
	}
	return res, err
}
