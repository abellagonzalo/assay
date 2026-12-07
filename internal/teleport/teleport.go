// Package teleport opens Teleport database tunnels, tsh proxy db
// --tunnel, so that a binding can reach a database behind Teleport. It
// drives tsh, never the Teleport API, and runs it with stdin on the null
// device, so that it never prompts. Every step that can fail before the
// tunnel is up (tsh itself, the session, the database, the tunnel) fails
// with an *Error of its own Kind, so that pre-flight can say what to fix.
package teleport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Kind says which step of opening a tunnel failed.
type Kind string

// The kinds of failure, one per step.
const (
	// KindTsh: tsh is not on PATH.
	KindTsh Kind = "teleport_tsh"
	// KindSession: there is no valid Teleport session.
	KindSession Kind = "teleport_session"
	// KindDatabase: the database is not listed, or does not allow the user.
	KindDatabase Kind = "teleport_database"
	// KindTunnel: tsh proxy db exits, or does not listen in time.
	KindTunnel Kind = "teleport_tunnel"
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

// Target is what a tunnel leads to: the database Service as DBUser and,
// when set, DBName, through the Teleport Proxy and Cluster.
type Target struct {
	Service string
	DBUser  string
	DBName  string
	Proxy   string
	Cluster string
}

func (t Target) String() string {
	return fmt.Sprintf("database %q as %q", t.Service, t.DBUser)
}

// StepTimeout bounds tsh status and tsh db ls, so that a tsh stuck on
// the network cannot hang a run.
var StepTimeout = 30 * time.Second

// ReadyTimeout is how long tsh proxy db gets to accept connections.
var ReadyTimeout = 15 * time.Second

// closeGrace is how long a closed tunnel's tsh gets to exit after
// SIGTERM, before its process group is killed.
const closeGrace = 2 * time.Second

// pipeGrace is how long, once tsh has exited, its stderr gets to close:
// a helper it started may hold it open, which must not keep tsh's exit
// from showing.
const pipeGrace = 100 * time.Millisecond

// tailLines is how many of tsh's last stderr lines an error quotes.
const tailLines = 5

// open holds the tunnels that are up, for KillAll.
var open = struct {
	sync.Mutex
	tunnels map[*Tunnel]bool
}{tunnels: map[*Tunnel]bool{}}

// Tunnel is an open tsh proxy db --tunnel, running in its own process
// group.
type Tunnel struct {
	target Target
	addr   string
	cmd    *exec.Cmd
	stderr *tail
	done   chan struct{} // closed once tsh has exited
	err    error         // how it exited, set before done is closed

	mu     sync.Mutex
	closed bool
	once   sync.Once
}

// Addr is the tunnel's local address, 127.0.0.1:<port>.
func (t *Tunnel) Addr() string { return t.addr }

// Close tears the tunnel down: SIGTERM to tsh's process group, then,
// after a grace period, SIGKILL to what is left of it.
func (t *Tunnel) Close() error {
	t.once.Do(func() {
		t.mu.Lock()
		t.closed = true
		t.mu.Unlock()
		pgid := t.cmd.Process.Pid
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		select {
		case <-t.done:
		case <-time.After(closeGrace):
		}
		// tsh may have left helpers in its group, or ignored SIGTERM.
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		<-t.done
		open.Lock()
		delete(open.tunnels, t)
		open.Unlock()
	})
	return nil
}

// Dropped says why the tunnel stopped, other than by Close, waiting up to
// wait for it to: a connection that just failed may have failed because
// tsh is going down. It is nil while the tunnel is up.
func (t *Tunnel) Dropped(wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-t.done:
	case <-timer.C:
		return nil
	}
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return nil
	}
	return fmt.Errorf("the Teleport tunnel to %s dropped: tsh %s%s", t.target, exitString(t.err), t.stderr.quote())
}

// KillAll kills the process group of every tunnel that is up, at once,
// for a process about to exit without closing them.
func KillAll() {
	open.Lock()
	defer open.Unlock()
	for t := range open.tunnels {
		_ = syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	}
}

// Open opens a tunnel to target. It checks that tsh is on PATH, that
// tsh status shows a valid session, and that tsh db ls lists the database
// and allows the user; then starts tsh proxy db --tunnel on a free local
// port and waits up to ReadyTimeout for it to accept connections.
func Open(ctx context.Context, target Target) (*Tunnel, error) {
	tsh, err := exec.LookPath("tsh")
	if err != nil {
		return nil, fail(KindTsh, "tsh is not on PATH")
	}
	if err := checkSession(ctx, tsh, target); err != nil {
		return nil, err
	}
	if err := checkDatabase(ctx, tsh, target); err != nil {
		return nil, err
	}
	return startProxy(ctx, tsh, target)
}

// globalFlags gives the flags every tsh call takes for target; cluster
// says whether the command takes --cluster, which tsh status does not.
func globalFlags(target Target, cluster bool) []string {
	var flags []string
	if target.Proxy != "" {
		flags = append(flags, "--proxy="+target.Proxy)
	}
	if cluster && target.Cluster != "" {
		flags = append(flags, "--cluster="+target.Cluster)
	}
	return flags
}

// run runs tsh with args, within StepTimeout, and gives its stdout.
func run(ctx context.Context, tsh string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, StepTimeout)
	defer cancel()
	// A nil Stdin is the null device: tsh cannot prompt.
	cmd := exec.CommandContext(ctx, tsh, args...)
	cmd.WaitDelay = pipeGrace
	var stdout bytes.Buffer
	stderr := &tail{}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("tsh %s did not finish within %s", args[0], StepTimeout)
		}
		return nil, fmt.Errorf("tsh %s %s%s", args[0], exitString(err), stderr.quote())
	}
	return stdout.Bytes(), nil
}

// checkSession checks that tsh status shows a session that is still
// valid.
func checkSession(ctx context.Context, tsh string, target Target) error {
	out, err := run(ctx, tsh, append([]string{"status", "--format=json"}, globalFlags(target, false)...)...)
	if err != nil {
		return &Error{Kind: KindSession, Err: err}
	}
	var status struct {
		Active *struct {
			ValidUntil time.Time `json:"valid_until"`
		} `json:"active"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return fail(KindSession, "tsh status printed no status: %v", err)
	}
	if status.Active == nil {
		return fail(KindSession, "tsh status shows no active session")
	}
	if !status.Active.ValidUntil.After(time.Now()) {
		return fail(KindSession, "the Teleport session expired at %s", status.Active.ValidUntil.Format(time.RFC3339))
	}
	return nil
}

// checkDatabase checks that tsh db ls lists target's database and, when
// it lists its users, allows target's user.
func checkDatabase(ctx context.Context, tsh string, target Target) error {
	out, err := run(ctx, tsh, append([]string{"db", "ls", "--format=json"}, globalFlags(target, true)...)...)
	if err != nil {
		return &Error{Kind: KindDatabase, Err: err}
	}
	var dbs []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Users *struct {
			Allowed []string `json:"allowed"`
		} `json:"users"`
	}
	if err := json.Unmarshal(out, &dbs); err != nil {
		return fail(KindDatabase, "tsh db ls printed no list of databases: %v", err)
	}
	for _, db := range dbs {
		if db.Metadata.Name != target.Service {
			continue
		}
		if db.Users != nil && !slices.Contains(db.Users.Allowed, "*") && !slices.Contains(db.Users.Allowed, target.DBUser) {
			return fail(KindDatabase, "database %q does not allow user %q; it allows %s", target.Service, target.DBUser, allowedList(db.Users.Allowed))
		}
		return nil
	}
	return fail(KindDatabase, "database %q not found in tsh db ls", target.Service)
}

func allowedList(users []string) string {
	if len(users) == 0 {
		return "no user"
	}
	return strings.Join(users, ", ")
}

// startProxy starts tsh proxy db --tunnel to target on a free local port,
// in a process group of its own, and waits for it to accept connections.
func startProxy(ctx context.Context, tsh string, target Target) (*Tunnel, error) {
	port, err := freePort()
	if err != nil {
		return nil, fail(KindTunnel, "no free local port: %v", err)
	}
	args := []string{"proxy", "db", "--tunnel", "--port", strconv.Itoa(port), "--db-user", target.DBUser}
	if target.DBName != "" {
		args = append(args, "--db-name", target.DBName)
	}
	args = append(args, globalFlags(target, true)...)
	args = append(args, target.Service)
	// A nil Stdin is the null device: tsh cannot prompt.
	cmd := exec.Command(tsh, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = pipeGrace
	t := &Tunnel{target: target, addr: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), cmd: cmd, stderr: &tail{}, done: make(chan struct{})}
	cmd.Stderr = t.stderr
	if err := cmd.Start(); err != nil {
		return nil, fail(KindTunnel, "starting tsh proxy db: %v", err)
	}
	go func() {
		t.err = cmd.Wait()
		close(t.done)
	}()
	open.Lock()
	open.tunnels[t] = true
	open.Unlock()
	if err := t.waitReady(ctx); err != nil {
		_ = t.Close()
		return nil, err
	}
	return t, nil
}

// waitReady waits for the tunnel to accept a TCP connection, for up to
// ReadyTimeout, while tsh runs.
func (t *Tunnel) waitReady(ctx context.Context) error {
	deadline := time.NewTimer(ReadyTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if conn, err := net.DialTimeout("tcp", t.addr, time.Second); err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-t.done:
			return fail(KindTunnel, "tsh proxy db %s before it listened%s", exitString(t.err), t.stderr.quote())
		case <-deadline.C:
			return fail(KindTunnel, "tsh proxy db did not listen on %s within %s%s", t.addr, ReadyTimeout, t.stderr.quote())
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// freePort gives a local port that was free a moment ago: it listens on
// 127.0.0.1:0 and closes the listener. Another process may take it first.
func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// exitString says how tsh exited, given what Wait or Run returned.
func exitString(err error) string {
	var exit *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return "exited"
	case errors.As(err, &exit):
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return "was killed by " + ws.Signal().String()
		}
		return fmt.Sprintf("exited with status %d", exit.ExitCode())
	}
	return "failed: " + err.Error()
}

// tail keeps the last lines written to it.
type tail struct {
	mu   sync.Mutex
	buf  []byte
	last []string
}

func (w *tail) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.push(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *tail) push(line string) {
	if line = strings.TrimSpace(line); line == "" {
		return
	}
	w.last = append(w.last, line)
	if len(w.last) > tailLines {
		w.last = w.last[len(w.last)-tailLines:]
	}
}

// quote gives the last lines, the unfinished one included, as a suffix
// for an error message, or nothing when there are none.
func (w *tail) quote() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	lines := slices.Clone(w.last)
	if rest := strings.TrimSpace(string(w.buf)); rest != "" {
		lines = append(lines, rest)
	}
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	if len(lines) == 0 {
		return ""
	}
	return "; its stderr ends: " + strings.Join(lines, " | ")
}
