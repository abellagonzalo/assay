package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/internal/problem"
)

// helpersPrefix starts the target of every load a flow may make; such a
// target resolves under the project's helpers/.
const helpersPrefix = "@helpers/"

// helper is a helper module a flow loads, directly or through another
// helper, parsed and compiled.
type helper struct {
	// module is the load target, such as "@helpers/customers.star".
	module string
	// file is the module's file as problems cite it; see Layout.Label.
	file string
	sha  string
	prog *starlark.Program
	// exports are the names its top level defines.
	exports map[string]bool
	// tree is its syntax tree, which the schema check follows a flow's
	// surfaces into.
	tree *syntax.File
}

// helperSet is the helpers a flow loads, by module.
type helperSet struct {
	byModule map[string]*helper
}

// HelperSources gives the helpers the flow file at path loads, directly or
// through other helpers, in the project laid out as l: each file relative
// to the project directory with its sha256. It reads only what parses and
// exists, leaving to Load the problems with the rest.
func HelperSources(l Layout, path string) []evidence.Source {
	var out []evidence.Source
	seen := map[string]bool{}
	var walk func(file string)
	walk = func(file string) {
		src, err := os.ReadFile(file)
		if err != nil {
			return
		}
		tree, err := fileOptions.Parse(file, src, 0)
		if err != nil {
			return
		}
		for _, ld := range loadStmts(tree) {
			rest, why := resolveHelper(ld.ModuleName())
			if why != "" || seen[rest] {
				continue
			}
			seen[rest] = true
			abs, _ := l.helperFile(rest)
			if l.helperEscapes(abs) {
				continue
			}
			data, err := os.ReadFile(abs)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(data)
			out = append(out, evidence.Source{File: l.Source(abs), SHA256: hex.EncodeToString(sum[:])})
			walk(abs)
		}
	}
	walk(path)
	return out
}

// helperSymlinkHint says how to mend a helper that leaves helpers/.
const helperSymlinkHint = "point the symlink at a file inside the project's helpers/, or copy the helper there"

// helperLoader finds, parses and checks the helpers a flow loads.
type helperLoader struct {
	layout Layout
	set    *helperSet
	// bad holds the modules that could not be loaded, whose problems are
	// already reported.
	bad map[string]bool
	// stack is the modules being loaded, to find a cycle.
	stack []string
}

// newHelperLoader gives a loader for the helpers of flows in the project
// laid out as l.
func newHelperLoader(l Layout) *helperLoader {
	return &helperLoader{layout: l, set: &helperSet{byModule: map[string]*helper{}}, bad: map[string]bool{}}
}

// resolveHelper maps a load target to the helper file it names, relative to
// the project's helpers/, or says why it names none there.
func resolveHelper(module string) (rest, why string) {
	rest, ok := strings.CutPrefix(module, helpersPrefix)
	if !ok {
		return "", fmt.Sprintf("load target %q does not start with %s", module, helpersPrefix)
	}
	if rest == "" || strings.HasPrefix(rest, "/") || filepath.IsAbs(rest) || strings.Contains(rest, `\`) {
		return "", fmt.Sprintf("load target %q is an absolute path", module)
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." {
			return "", fmt.Sprintf("load target %q leaves helpers/", module)
		}
	}
	if path.Clean(rest) != rest || !strings.HasSuffix(rest, ".star") {
		return "", fmt.Sprintf("load target %q is not a clean path to a .star file", module)
	}
	return rest, ""
}

// checkLoads checks the load statements at the top of tree, which is file's,
// loading each helper they name, and reports a problem for every one that
// cannot be loaded, to c.
func (l *helperLoader) checkLoads(c *checker, tree *syntax.File) {
	for _, ld := range loadStmts(tree) {
		module := ld.ModuleName()
		pos := ld.Module.TokenPos
		rest, why := resolveHelper(module)
		if why != "" {
			c.add(problem.HelperPath, pos, why,
				`load helpers as load("@helpers/<file>.star", "name"), a path under the project's helpers/`)
			continue
		}
		if slices.Contains(l.stack, module) {
			c.add(problem.HelperCycle, pos,
				fmt.Sprintf("helper %s loads itself through %s", module, strings.Join(l.stack, " → ")),
				"move what they share into a third helper")
			continue
		}
		h := l.get(c, module, rest, pos)
		if h == nil {
			continue
		}
		for _, from := range ld.From {
			switch {
			case strings.HasPrefix(from.Name, "_"):
				c.add(problem.HelperName, from.NamePos,
					fmt.Sprintf("%s is private to %s: a name that starts with _ cannot be loaded", from.Name, module),
					"rename it without the leading underscore, with a docstring, to share it")
			case !h.exports[from.Name]:
				c.add(problem.HelperName, from.NamePos,
					fmt.Sprintf("%s defines no %s", module, from.Name),
					"check its spelling against the functions and values the helper defines at top level")
			}
		}
	}
}

// get gives the helper module names, loading it on first use, or nil, after
// reporting to c why it cannot be loaded.
func (l *helperLoader) get(c *checker, module, rest string, pos syntax.Position) *helper {
	if h := l.set.byModule[module]; h != nil {
		return h
	}
	if l.bad[module] {
		return nil
	}
	abs, file := l.layout.helperFile(rest)
	if l.layout.helperEscapes(abs) {
		l.bad[module] = true
		c.add(problem.HelperPath, pos, fmt.Sprintf("helper %s leaves helpers/ through a symlink", module), helperSymlinkHint)
		return nil
	}
	src, err := os.ReadFile(abs)
	if err != nil {
		l.bad[module] = true
		c.add(problem.HelperMissing, pos, fmt.Sprintf("helper %s does not exist: no file %s", module, file),
			"create the file, or fix the name in load()")
		return nil
	}
	// Positions print as problems cite files.
	tree, err := fileOptions.Parse(file, src, 0)
	if err != nil {
		l.bad[module] = true
		c.problems = append(c.problems, parseProblems(file, src, err)...)
		return nil
	}
	hc := &checker{file: file}
	l.stack = append(l.stack, module)
	l.checkLoads(hc, tree)
	l.stack = l.stack[:len(l.stack)-1]
	hc.checkRecursion(tree)
	hc.checkHelperDocstrings(tree)
	hc.checkResources(l.layout, tree)
	hc.lint(tree)
	prog, err := starlark.FileProgram(tree, predeclared.Has)
	if err != nil {
		hc.resolveProblems(err)
	}
	c.problems = append(c.problems, hc.problems...)
	if hc.blocking() {
		l.bad[module] = true
		return nil
	}
	sum := sha256.Sum256(src)
	h := &helper{module: module, file: file, sha: hex.EncodeToString(sum[:]), prog: prog, exports: topLevelNames(tree), tree: tree}
	l.set.byModule[module] = h
	return h
}

// def gives the function the helper defines at top level by name, or nil.
func (h *helper) def(name string) *syntax.DefStmt {
	for _, stmt := range h.tree.Stmts {
		if def, ok := stmt.(*syntax.DefStmt); ok && def.Name.Name == name {
			return def
		}
	}
	return nil
}

// mentions counts how often the helper's file names name, its def included.
func (h *helper) mentions(name string) int {
	n := 0
	syntax.Walk(h.tree, func(node syntax.Node) bool {
		if id, ok := node.(*syntax.Ident); ok && id.Name == name {
			n++
		}
		return true
	})
	return n
}

// loadedByHelpers gives the functions of the set that one of its helpers
// loads.
func (s *helperSet) loadedByHelpers() map[*syntax.DefStmt]bool {
	out := map[*syntax.DefStmt]bool{}
	for _, h := range s.byModule {
		for _, ld := range loadStmts(h.tree) {
			if other := s.byModule[ld.ModuleName()]; other != nil {
				for _, from := range ld.From {
					if def := other.def(from.Name); def != nil {
						out[def] = true
					}
				}
			}
		}
	}
	return out
}

// loadStmts gives the load statements of f.
func loadStmts(f *syntax.File) []*syntax.LoadStmt {
	var out []*syntax.LoadStmt
	for _, stmt := range f.Stmts {
		if ld, ok := stmt.(*syntax.LoadStmt); ok {
			out = append(out, ld)
		}
	}
	return out
}

// topLevelNames are the names a file's top level defines.
func topLevelNames(f *syntax.File) map[string]bool {
	names := map[string]bool{}
	for _, stmt := range f.Stmts {
		switch s := stmt.(type) {
		case *syntax.DefStmt:
			names[s.Name.Name] = true
		case *syntax.AssignStmt:
			if id, ok := s.LHS.(*syntax.Ident); ok {
				names[id.Name] = true
			}
		}
	}
	return names
}

// checkHelperDocstrings requires a docstring of every public function a
// helper defines at top level: one whose name does not start with _.
func (c *checker) checkHelperDocstrings(f *syntax.File) {
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || strings.HasPrefix(def.Name.Name, "_") || defDocstring(def) {
			continue
		}
		c.add(problem.HelperDocstring, def.Name.NamePos,
			fmt.Sprintf("public helper %s has no docstring", def.Name.Name),
			`start its body with a """…""" string saying what it does, or prefix its name with _ to keep it private`)
	}
}

// defDocstring says whether a function's body starts with a string literal.
func defDocstring(def *syntax.DefStmt) bool {
	if len(def.Body) == 0 {
		return false
	}
	stmt, ok := def.Body[0].(*syntax.ExprStmt)
	if !ok {
		return false
	}
	lit, ok := stmt.X.(*syntax.Literal)
	return ok && lit.Token == syntax.STRING
}

// loadModule is the thread's Load: it runs the helper a flow loads, once
// per flow run, and gives its frozen globals.
func (fl *Flow) loadModule(st *state) func(*starlark.Thread, string) (starlark.StringDict, error) {
	// The cache is the flow run's, so a cleanup's thread shares it.
	cache := st.modules
	var load func(thread *starlark.Thread, module string) (starlark.StringDict, error)
	load = func(thread *starlark.Thread, module string) (starlark.StringDict, error) {
		if g, ok := cache[module]; ok {
			return g, nil
		}
		h := fl.helpers.byModule[module]
		if h == nil {
			return nil, fmt.Errorf("no helper %s was loaded when the flow was checked", module)
		}
		child := &starlark.Thread{Name: fl.ID + " " + module, Load: load}
		child.SetMaxExecutionSteps(maxExecutionSteps)
		child.SetLocal(stateKey, st)
		g, err := h.prog.Init(child, predeclared)
		if err != nil {
			return nil, err
		}
		g.Freeze()
		cache[module] = g
		return g, nil
	}
	return load
}

// inHelper says whether the Starlark function that called the builtin on
// thread is one a helper defines, not the flow.
func inHelper(thread *starlark.Thread) bool {
	if thread.CallStackDepth() < 2 {
		return false
	}
	return stateOf(thread).layout.inHelpers(thread.CallFrame(1).Pos.Filename())
}
