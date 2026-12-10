// Package terminal is the built-in Terminal surface type: non-interactive
// processes run with run(cmd, …). It is implemented only through the public
// surface package.
package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/abellagonzalo/assay/surface"
)

// StreamCap is the most output run accepts on each of stdout and stderr.
const StreamCap = 4 << 20

// inherited are the variables a process always inherits from assay's own
// environment, when set. A binding adds more with inherit_env.
var inherited = []string{"PATH", "HOME", "USER", "LANG", "TMPDIR", "KUBECONFIG"}

// Config is a Terminal binding.
type Config struct {
	Cwd        string            `assay:"cwd" desc:"working directory for every process, relative to the repo root (default: the repo root)"`
	Env        map[string]string `assay:"env" desc:"variables added to every process's environment"`
	InheritEnv []string          `assay:"inherit_env" desc:"variables inherited from assay's environment, on top of PATH, HOME, USER, LANG, TMPDIR and KUBECONFIG"`
}

// CommandResult is what run returns.
var CommandResult = &surface.Object{
	Name: "CommandResult",
	Fields: []surface.Field{
		{Name: "exit_code", Kind: surface.Int, Desc: "the process's exit code"},
		{Name: "stdout", Kind: surface.String, Desc: "everything the process wrote to stdout"},
		{Name: "stderr", Kind: surface.String, Desc: "everything the process wrote to stderr"},
	},
	Methods: []surface.Method{
		{Name: "json", Desc: "stdout parsed as JSON", Func: parseJSON},
	},
}

// Type is the Terminal surface type.
var Type = surface.Type{
	Name:    "terminal",
	Version: "0.1.0",
	Config:  Config{},
	Open:    open,
	Primitives: []surface.Primitive{{
		Name: "run",
		Params: []surface.Param{
			{Name: "cmd", Kind: surface.String | surface.List, Required: true, Desc: "an argv list, run directly, or a string, run through sh -c"},
			{Name: "stdin", Kind: surface.String | surface.Bytes, Desc: "what the process reads on stdin (default: nothing)"},
			{Name: "env", Kind: surface.Map, Desc: "variables added on top of the binding's"},
			{Name: "cwd", Kind: surface.String, Desc: "working directory, relative to the binding's"},
		},
		Returns: CommandResult,
		Func:    run,
		Summary: func(args map[string]any, _ any) string { return "$ " + commandLine(args["cmd"]) },
		Render:  render,
	}},
}

type instance struct {
	cwd string
	env map[string]string
}

func open(_ context.Context, b surface.Binding) (surface.Instance, error) {
	cfg := b.Config.(Config)
	cwd := resolve(b.Root, cfg.Cwd)
	env := map[string]string{}
	for _, name := range append(slices.Clone(inherited), cfg.InheritEnv...) {
		if v, ok := os.LookupEnv(name); ok {
			env[name] = v
		}
	}
	maps.Copy(env, cfg.Env)
	return &instance{cwd: cwd, env: env}, nil
}

// resolve gives dir relative to base, unless dir is absolute.
func resolve(base, dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(base, dir)
}

func (*instance) Ping(context.Context) error { return nil }
func (*instance) Close() error               { return nil }

func run(c *surface.Call) (any, error) {
	inst := c.Instance().(*instance)

	var argv []string
	switch cmd := c.Arg("cmd").(type) {
	case string:
		argv = []string{"sh", "-c", cmd}
	case []any:
		for _, a := range cmd {
			s, ok := a.(string)
			if !ok {
				return nil, surface.AuthorError("terminal.argv", fmt.Sprintf("run: argv element %v is not a string", a), "pass every argument as a string")
			}
			argv = append(argv, s)
		}
	}
	if len(argv) == 0 {
		return nil, surface.AuthorError("terminal.argv", "run: cmd is empty", "pass an argv list or a command string")
	}

	env := maps.Clone(inst.env)
	if extra, ok := c.Arg("env").(map[string]any); ok {
		for k, v := range extra {
			s, ok := v.(string)
			if !ok {
				return nil, surface.AuthorError("terminal.env", fmt.Sprintf("run: env[%q] is not a string", k), "pass every variable as a string")
			}
			env[k] = s
		}
	}
	cwd := inst.cwd
	if dir, ok := c.Arg("cwd").(string); ok {
		cwd = resolve(inst.cwd, dir)
	}

	c.Record("argv", argv)
	c.Record("env", env)
	c.Record("cwd", cwd)

	cmd := exec.CommandContext(c.Context(), argv[0], argv[1:]...)
	cmd.Dir = cwd
	for _, k := range slices.Sorted(maps.Keys(env)) {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	switch in := c.Arg("stdin").(type) {
	case string:
		cmd.Stdin = bytes.NewReader([]byte(in))
	case []byte:
		cmd.Stdin = bytes.NewReader(in)
	}
	// The process gets its own group, so a timeout kills what it spawned too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second

	stdout := &cappedBuffer{name: "stdout"}
	stderr := &cappedBuffer{name: "stderr"}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	stdout.kill = func() { _ = cmd.Cancel() }
	stderr.kill = stdout.kill

	err := cmd.Run()
	if err := c.Context().Err(); err != nil {
		return nil, surface.Transport(err)
	}
	for _, b := range []*cappedBuffer{stdout, stderr} {
		if b.over {
			return nil, surface.CapExceeded(
				fmt.Sprintf("run: %s is over the %d MiB cap", b.name, StreamCap>>20),
				"narrow the output, e.g. pipe it through `head` or filter it in the command")
		}
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, surface.Transport(err)
	}
	res := CommandResult.New(map[string]any{
		"exit_code": int64(cmd.ProcessState.ExitCode()),
		"stdout":    stdout.String(),
		"stderr":    stderr.String(),
	})
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		return nil, surface.Protocol(res, fmt.Sprintf("command exited with code %d", code))
	}
	return res, nil
}

// cappedBuffer holds a stream's output up to StreamCap. Past the cap it keeps
// nothing more and kills the process. It must not offer ReadFrom, or io.Copy
// would bypass Write.
type cappedBuffer struct {
	buf  bytes.Buffer
	name string
	over bool
	kill func()
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.over {
		return len(p), nil
	}
	if b.buf.Len()+len(p) > StreamCap {
		b.over = true
		b.kill()
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *cappedBuffer) String() string { return b.buf.String() }

func parseJSON(self surface.Value, _ map[string]any) (any, error) {
	stdout, _ := self.Fields["stdout"].(string)
	dec := json.NewDecoder(bytes.NewReader([]byte(stdout)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, surface.Protocol(nil, fmt.Sprintf("stdout is not JSON (%v): %q", err, stdout))
	}
	if dec.More() {
		return nil, surface.Protocol(nil, fmt.Sprintf("stdout holds more than one JSON value: %q", stdout))
	}
	return fromJSON(v), nil
}

// fromJSON turns decoded JSON into surface values: integral numbers become
// int64 and the rest float64.
func fromJSON(v any) any {
	switch v := v.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	case []any:
		for i := range v {
			v[i] = fromJSON(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = fromJSON(v[k])
		}
	}
	return v
}

// render shows a call as a console transcript: the command after "$ ",
// then stdout and stderr, divided by "# stderr" when both have output.
// Its meta is the exit code, and the working directory when it is not the
// repo root.
func render(r surface.Recorded) surface.Rendering {
	var b strings.Builder
	b.WriteString("$ " + commandLine(r.Args["cmd"]) + "\n")
	var meta []string
	if res, ok := r.Result.(surface.Value); ok {
		stdout, _ := res.Fields["stdout"].(string)
		stderr, _ := res.Fields["stderr"].(string)
		writeOutput(&b, stdout)
		if stdout != "" && stderr != "" {
			b.WriteString("# stderr\n")
		}
		writeOutput(&b, stderr)
		if code, ok := surface.IntOf(res.Fields["exit_code"]); ok {
			meta = append(meta, fmt.Sprintf("exit %d", code))
		}
	}
	if cwd, ok := r.Detail["cwd"].(string); ok && r.Root != "" && filepath.Clean(cwd) != filepath.Clean(r.Root) {
		if rel, err := filepath.Rel(r.Root, cwd); err == nil && !strings.HasPrefix(rel, "..") {
			cwd = rel
		}
		meta = append(meta, "cwd "+cwd)
	}
	return surface.Rendering{Blocks: []surface.Block{{Lang: "console", Text: b.String()}}, Meta: meta}
}

// commandLine gives a command as a shell would run it: a string as it
// is, an argv list shell-quoted onto one line.
func commandLine(cmd any) string {
	switch cmd := cmd.(type) {
	case string:
		return cmd
	case []any:
		parts := make([]string, len(cmd))
		for i, a := range cmd {
			parts[i] = shellQuote(fmt.Sprint(a))
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// writeOutput writes a stream's output, ending it with a newline.
func writeOutput(b *strings.Builder, s string) {
	if s == "" {
		return
	}
	b.WriteString(s)
	if !strings.HasSuffix(s, "\n") {
		b.WriteByte('\n')
	}
}

// shellSafe matches an argument a POSIX shell reads as itself, unquoted.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote gives an argument as a POSIX shell would need it written.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
