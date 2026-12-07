// Package teleporttest gives tests a fake tsh: the test binary itself,
// which re-executes as tsh when Main is called first thing in TestMain,
// put first on PATH by Install and scripted per test. It needs no
// Teleport access.
package teleporttest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// dirVar names the directory of the fake: its tsh link, script and log.
const dirVar = "ASSAY_FAKE_TSH_DIR"

// Script is how the fake tsh behaves.
type Script struct {
	// Status is what tsh status does: "ok" (the default) prints a
	// session valid for an hour, "expired" one that ended an hour ago,
	// and "fail" exits 1 as tsh does when not logged in.
	Status string
	// DBs are the databases tsh db ls lists.
	DBs []DB
	// Proxy is what tsh proxy db does: "forward" (the default) listens on
	// --port and forwards each connection to ForwardTo, "silent" never
	// listens, and "exit" exits 1. Whatever it does, it first prints
	// Stderr to stderr and starts a child in its process group, which
	// outlives it unless the group is killed.
	Proxy string
	// ForwardTo is the address tsh proxy db forwards to.
	ForwardTo string
	// Stderr is what tsh proxy db prints to stderr first.
	Stderr string
	// IgnoreTerm makes tsh proxy db ignore SIGTERM.
	IgnoreTerm bool
}

// DB is a database tsh db ls lists: Name, with Allowed its allowed users
// or, when NoUsers is set, no users entry at all.
type DB struct {
	Name    string
	Allowed []string
	NoUsers bool
}

// Call is one invocation of the fake: its arguments and process id.
type Call struct {
	Args []string
	PID  int
}

// Fake is an installed fake tsh.
type Fake struct{ dir string }

// Install puts a fake tsh, scripted by s, first on PATH until the test
// ends. TestMain must call Main.
func Install(t testing.TB, s Script) *Fake {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, "tsh")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(s)
	if err := os.WriteFile(filepath.Join(dir, "script.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(dirVar, dir)
	return &Fake{dir: dir}
}

// Calls gives every invocation of the fake so far, in order.
func (f *Fake) Calls() []Call {
	raw, _ := os.ReadFile(filepath.Join(f.dir, "calls.jsonl"))
	var calls []Call
	for line := range strings.Lines(string(raw)) {
		var c Call
		if json.Unmarshal([]byte(line), &c) == nil {
			calls = append(calls, c)
		}
	}
	return calls
}

// Proxies gives the invocations of tsh proxy db so far.
func (f *Fake) Proxies() []Call {
	var out []Call
	for _, c := range f.Calls() {
		if len(c.Args) >= 2 && c.Args[0] == "proxy" && c.Args[1] == "db" {
			out = append(out, c)
		}
	}
	return out
}

// GroupAlive says whether any process is left in process group pgid.
func GroupAlive(pgid int) bool {
	return syscall.Kill(-pgid, 0) == nil
}

// WaitGroupGone waits up to wait for process group pgid to empty, and
// says whether it did.
func WaitGroupGone(pgid int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for GroupAlive(pgid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// Main acts as tsh and exits, when the test binary runs as the fake;
// otherwise it returns at once. Call it first thing in TestMain.
func Main() {
	dir := os.Getenv(dirVar)
	if dir == "" || filepath.Base(os.Args[0]) != "tsh" {
		return
	}
	os.Exit(fake(dir, os.Args[1:]))
}

func fake(dir string, args []string) int {
	var s Script
	raw, err := os.ReadFile(filepath.Join(dir, "script.json"))
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake tsh:", err)
		return 2
	}
	logCall(dir, args)
	switch {
	case len(args) >= 1 && args[0] == "status":
		return status(s)
	case len(args) >= 2 && args[0] == "db" && args[1] == "ls":
		return dbLs(s)
	case len(args) >= 2 && args[0] == "proxy" && args[1] == "db":
		return proxyDB(s, args)
	}
	fmt.Fprintf(os.Stderr, "fake tsh: unknown command %q\n", args)
	return 2
}

func logCall(dir string, args []string) {
	f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	line, _ := json.Marshal(Call{Args: args, PID: os.Getpid()})
	_, _ = f.Write(append(line, '\n'))
}

func status(s Script) int {
	valid := time.Now().Add(time.Hour)
	switch s.Status {
	case "fail":
		fmt.Fprintln(os.Stderr, "ERROR: Not logged in.")
		return 1
	case "expired":
		valid = time.Now().Add(-time.Hour)
	}
	out, _ := json.Marshal(map[string]any{"active": map[string]any{"username": "qa@example.com", "valid_until": valid.Format(time.RFC3339)}})
	fmt.Println(string(out))
	return 0
}

func dbLs(s Script) int {
	var dbs []map[string]any
	for _, db := range s.DBs {
		entry := map[string]any{"kind": "db", "metadata": map[string]any{"name": db.Name}}
		if !db.NoUsers {
			entry["users"] = map[string]any{"allowed": db.Allowed}
		}
		dbs = append(dbs, entry)
	}
	out, _ := json.Marshal(dbs)
	fmt.Println(string(out))
	return 0
}

func proxyDB(s Script, args []string) int {
	if s.IgnoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	fmt.Fprint(os.Stderr, s.Stderr)
	// A child in the process group, as tsh's own helpers would be.
	// It holds tsh's stderr, as a real helper would.
	child := exec.Command("sleep", "300")
	child.Stderr = os.Stderr
	_ = child.Start()
	switch s.Proxy {
	case "exit":
		return 1
	case "silent":
		time.Sleep(time.Hour)
		return 0
	}
	i := slices.Index(args, "--port")
	if i < 0 || i+1 >= len(args) {
		fmt.Fprintln(os.Stderr, "fake tsh: no --port")
		return 2
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+args[i+1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake tsh:", err)
		return 1
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return 1
		}
		go forward(conn, s.ForwardTo)
	}
}

func forward(conn net.Conn, to string) {
	defer conn.Close()
	up, err := net.Dial("tcp", to)
	if err != nil {
		return
	}
	defer up.Close()
	go func() { _, _ = io.Copy(up, bufio.NewReader(conn)) }()
	_, _ = io.Copy(conn, up)
}
