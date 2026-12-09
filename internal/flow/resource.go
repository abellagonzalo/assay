package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/internal/problem"
	"github.com/abellagonzalo/assay/surface"
)

// resourcesPrefix starts every path resource() takes; such a path resolves
// under the project's resources/.
const resourcesPrefix = "@resources/"

// resolveResource maps a resource path to its file, relative to the
// project's resources/, or says why it names none there.
func resolveResource(p string) (rest, why string) {
	rest, ok := strings.CutPrefix(p, resourcesPrefix)
	if !ok {
		return "", fmt.Sprintf("resource path %q does not start with %s", p, resourcesPrefix)
	}
	if rest == "" || strings.HasPrefix(rest, "/") || filepath.IsAbs(rest) || strings.Contains(rest, `\`) {
		return "", fmt.Sprintf("resource path %q is an absolute path", p)
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." {
			return "", fmt.Sprintf("resource path %q leaves resources/", p)
		}
	}
	if path.Clean(rest) != rest {
		return "", fmt.Sprintf("resource path %q is not a clean path", p)
	}
	return rest, ""
}

// resourceHint says how to name a resource.
const resourceHint = `name a file under the project's resources/ as resource("@resources/<path>")`

// readResource reads the resource at p in the project laid out as l, or
// says why it cannot.
func readResource(l Layout, p string) (surface.Resource, error) {
	rest, why := resolveResource(p)
	if why != "" {
		return surface.Resource{}, fmt.Errorf("%s; %s", why, resourceHint)
	}
	abs, file := l.resourceFile(rest)
	if l.resourceEscapes(abs) {
		return surface.Resource{}, fmt.Errorf("%s; %s", escapingResource(p), resourceSymlinkHint)
	}
	if why := missingResource(abs, p, file); why != "" {
		return surface.Resource{}, errors.New(why)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return surface.Resource{}, fmt.Errorf("resource %s cannot be read: %v", p, err)
	}
	sum := sha256.Sum256(data)
	return surface.Resource{Path: p, Content: data, SHA256: hex.EncodeToString(sum[:])}, nil
}

// escapingResource says that the resource p leaves resources/ through a
// symlink.
func escapingResource(p string) string {
	return fmt.Sprintf("resource %s leaves resources/ through a symlink", p)
}

// resourceSymlinkHint says how to mend a resource that leaves resources/.
const resourceSymlinkHint = "point the symlink at a file inside the project's resources/, or copy the file there"

// missingResource says why the resource p, whose file is file at abs,
// cannot be read as a file, or gives "" when it can.
func missingResource(abs, p, file string) string {
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Sprintf("resource %s does not exist: no file %s", p, file)
	}
	return ""
}

// resourceBuiltin is resource(path): a file under .assay/resources/, read
// once, that a flow passes to a surface, such as in an upload's files=.
func resourceBuiltin(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var p string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &p); err != nil {
		return nil, err
	}
	r, err := readResource(stateOf(thread).layout, p)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	return &resourceValue{r: r}, nil
}

// resourceValue is a resource as flows see it.
type resourceValue struct{ r surface.Resource }

func (v *resourceValue) String() string        { return fmt.Sprintf("resource(%q)", v.r.Path) }
func (v *resourceValue) Type() string          { return "resource" }
func (v *resourceValue) Freeze()               {}
func (v *resourceValue) Truth() starlark.Bool  { return starlark.True }
func (v *resourceValue) Hash() (uint32, error) { return starlark.String(v.r.Path).Hash() }

// checkResources reports a problem for every resource() call in tree
// whose literal path names no file under resources/ in the project laid
// out as l. A path that is not a literal is only known when the flow runs.
func (c *checker) checkResources(l Layout, tree *syntax.File) {
	syntax.Walk(tree, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		if fn, ok := call.Fn.(*syntax.Ident); !ok || fn.Name != "resource" {
			return true
		}
		// The path may be passed by position or as path=.
		arg := call.Args[0]
		if kw, ok := arg.(*syntax.BinaryExpr); ok && kw.Op == syntax.EQ {
			if name, ok := kw.X.(*syntax.Ident); !ok || name.Name != "path" {
				return true
			}
			arg = kw.Y
		}
		lit, ok := arg.(*syntax.Literal)
		if !ok || lit.Token != syntax.STRING {
			return true
		}
		p := lit.Value.(string)
		rest, why := resolveResource(p)
		if why != "" {
			c.add(problem.ResourcePath, lit.TokenPos, why, resourceHint)
			return true
		}
		abs, file := l.resourceFile(rest)
		if l.resourceEscapes(abs) {
			c.add(problem.ResourcePath, lit.TokenPos, escapingResource(p), resourceSymlinkHint)
			return true
		}
		if why := missingResource(abs, p, file); why != "" {
			c.add(problem.ResourceMissing, lit.TokenPos, why, "add the file under the project's resources/, or fix the path")
		}
		return true
	})
}
