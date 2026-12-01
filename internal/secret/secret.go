// Package secret parses and resolves the ${source:arg} references config
// strings may hold, so that secrets stay out of the repo.
//
// A reference is ${env:VAR}, ${cmd:command} or ${file:path}; $${ writes a
// literal ${. An argument may hold balanced braces, so that a command
// such as ${cmd:jq '{a}' x.json} reads as one reference.
package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The sources a reference can name.
const (
	SourceEnv  = "env"
	SourceCmd  = "cmd"
	SourceFile = "file"
)

var sources = []string{SourceEnv, SourceCmd, SourceFile}

// Ref is one reference: where its value comes from, and the argument that
// says which: the variable's name, the command's text or the file's path.
type Ref struct {
	Source string
	Arg    string
}

func (r Ref) String() string { return "${" + r.Source + ":" + r.Arg + "}" }

// part is a piece of a parsed string: literal text, or a reference.
type part struct {
	lit string
	ref *Ref
}

// parse splits s into literal text and references. It fails on a ${ that
// does not close, has no source, names an unknown source or has an empty
// argument.
func parse(s string) ([]part, error) {
	var parts []part
	var lit strings.Builder
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "$${"):
			lit.WriteString("${")
			i += 3
		case strings.HasPrefix(s[i:], "${"):
			end, ok := closing(s, i+2)
			if !ok {
				return nil, fmt.Errorf("%q does not close: write ${source:arg}, or $${ for a literal ${", s[i:])
			}
			body := s[i+2 : end]
			source, arg, found := strings.Cut(body, ":")
			switch {
			case !found:
				return nil, fmt.Errorf("${%s} names no source: write ${source:arg} with a source of %s", body, strings.Join(sources, ", "))
			case !known(source):
				return nil, fmt.Errorf("${%s}: unknown source %q; sources are %s", body, source, strings.Join(sources, ", "))
			case arg == "":
				return nil, fmt.Errorf("${%s}: the %s source needs an argument", body, source)
			}
			if lit.Len() > 0 {
				parts = append(parts, part{lit: lit.String()})
				lit.Reset()
			}
			parts = append(parts, part{ref: &Ref{Source: source, Arg: arg}})
			i = end + 1
		default:
			lit.WriteByte(s[i])
			i++
		}
	}
	if lit.Len() > 0 {
		parts = append(parts, part{lit: lit.String()})
	}
	return parts, nil
}

// closing gives the index of the } that closes a reference whose body
// starts at from, skipping balanced braces inside it.
func closing(s string, from int) (int, bool) {
	depth := 0
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			if depth == 0 {
				return i, true
			}
			depth--
		}
	}
	return 0, false
}

func known(source string) bool {
	for _, s := range sources {
		if s == source {
			return true
		}
	}
	return false
}

// Check says why s is not a valid config string, or nil when it is.
func Check(s string) error {
	_, err := parse(s)
	return err
}

// Has says whether s holds a reference or an escape, so that it needs
// interpolating.
func Has(s string) bool { return strings.Contains(s, "${") }

// CmdTimeout bounds each ${cmd:} command.
var CmdTimeout = 30 * time.Second

// Resolver resolves the references of one run. Each distinct reference is
// resolved once, the first time it is needed, and remembered.
type Resolver struct {
	// Root is the repo root: commands run there, and file paths are
	// relative to it.
	Root string
	// OnResolve, if set, observes each distinct reference once, right
	// after it is first resolved, and whether that failed.
	OnResolve func(ref Ref, err error)

	done map[Ref]result
	// order lists the references resolved, in the order they were.
	order []Ref
	// Failed lists the references that did not resolve, in the order they
	// were first resolved.
	Failed []Failure
}

type result struct {
	value string
	err   error
}

// Failure is a reference that did not resolve, and why.
type Failure struct {
	Ref Ref
	Err error
}

// ErrUnresolved is wrapped by the error of Interpolate when a reference
// in the string did not resolve; why is in Resolver.Failed.
var ErrUnresolved = errors.New("a reference did not resolve")

// Interpolate gives s with each reference replaced by its value and each
// $${ by ${. s must be valid, as Check says.
func (r *Resolver) Interpolate(ctx context.Context, s string) (string, error) {
	parts, err := parse(s)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	var failed []string
	for _, p := range parts {
		if p.ref == nil {
			out.WriteString(p.lit)
			continue
		}
		v, err := r.resolve(ctx, *p.ref)
		if err != nil {
			failed = append(failed, p.ref.String())
			continue
		}
		out.WriteString(v)
	}
	if failed != nil {
		return "", fmt.Errorf("%w: %s", ErrUnresolved, strings.Join(failed, ", "))
	}
	return out.String(), nil
}

func (r *Resolver) resolve(ctx context.Context, ref Ref) (string, error) {
	if res, ok := r.done[ref]; ok {
		return res.value, res.err
	}
	var v string
	var err error
	switch ref.Source {
	case SourceEnv:
		v, err = fromEnv(ref.Arg)
	case SourceCmd:
		v, err = r.fromCmd(ctx, ref.Arg)
	case SourceFile:
		v, err = r.fromFile(ref.Arg)
	}
	if r.done == nil {
		r.done = map[Ref]result{}
	}
	r.done[ref] = result{v, err}
	r.order = append(r.order, ref)
	if err != nil {
		r.Failed = append(r.Failed, Failure{Ref: ref, Err: err})
	}
	if r.OnResolve != nil {
		r.OnResolve(ref, err)
	}
	return v, err
}

// Resolved is a reference that resolved, and its value.
type Resolved struct {
	Ref   Ref
	Value string
}

// Resolved gives the references that resolved, with their values, in the
// order they were first resolved.
func (r *Resolver) Resolved() []Resolved {
	var out []Resolved
	for _, ref := range r.order {
		if res := r.done[ref]; res.err == nil {
			out = append(out, Resolved{Ref: ref, Value: res.value})
		}
	}
	return out
}

func fromEnv(name string) (string, error) {
	v, ok := os.LookupEnv(name)
	switch {
	case !ok:
		return "", fmt.Errorf("variable %s is not set", name)
	case v == "":
		return "", fmt.Errorf("variable %s is empty", name)
	}
	return v, nil
}

// maxStderr bounds the stderr a failed command's problem quotes.
const maxStderr = 2048

func (r *Resolver) fromCmd(ctx context.Context, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, CmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = r.Root
	// Without a TTY, nothing can answer a prompt: stdin stays /dev/null,
	// so a command that would prompt fails fast instead of hanging.
	if isTTY(os.Stdin) {
		cmd.Stdin = os.Stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	value := trimNewline(stdout.String())
	why := ""
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		why = fmt.Sprintf("timed out after %s", CmdTimeout)
	case ctx.Err() != nil:
		why = "interrupted"
	case err != nil:
		why = err.Error()
	case value == "":
		why = "printed nothing"
	}
	if why != "" {
		if s := strings.TrimSpace(stderr.String()); s != "" {
			if len(s) > maxStderr {
				s = s[:maxStderr] + "…"
			}
			why += "; stderr: " + s
		}
		return "", errors.New(why)
	}
	return value, nil
}

func (r *Resolver) fromFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.Root, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	v := trimNewline(string(data))
	if v == "" {
		return "", errors.New("the file is empty")
	}
	return v, nil
}

// trimNewline trims one trailing newline, \n or \r\n.
func trimNewline(s string) string {
	if s, ok := strings.CutSuffix(s, "\n"); ok {
		s, _ = strings.CutSuffix(s, "\r")
		return s
	}
	return s
}

func isTTY(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
