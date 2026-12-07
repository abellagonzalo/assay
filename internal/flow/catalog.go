package flow

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.starlark.net/syntax"
)

// HelperFunc is a public function a helper defines at top level.
type HelperFunc struct {
	Name string
	// Signature is the parameter list as written, on one line, without the
	// parentheses.
	Signature string
	// Doc is the function's docstring, dedented, or "".
	Doc string
}

// HelperModule is one helper file under .assay/helpers/.
type HelperModule struct {
	// Module is the load target, such as "@helpers/customers.star".
	Module string
	// Funcs are its public functions, in file order.
	Funcs []HelperFunc
	// Unparsed says the file does not parse, so Funcs is not known.
	Unparsed bool
}

// Helpers lists the helper files in the project directory dir, sorted by module,
// with the public functions each defines. It reads the files only: it
// does not check them. A symlink is not a helper.
func Helpers(projectDir string) ([]HelperModule, error) {
	dir := Layout{Dir: projectDir}.helpersDir()
	var out []HelperModule
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == dir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(path, ".star") {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		module := helpersPrefix + filepath.ToSlash(rel)
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		m := HelperModule{Module: module}
		tree, err := fileOptions.Parse(module, src, 0)
		if err != nil {
			m.Unparsed = true
		} else {
			m.Funcs = publicFuncs(tree, string(src))
		}
		out = append(out, m)
		return nil
	})
	slices.SortFunc(out, func(a, b HelperModule) int { return strings.Compare(a.Module, b.Module) })
	return out, err
}

// publicFuncs gives the functions tree defines at top level whose names
// do not start with _.
func publicFuncs(tree *syntax.File, src string) []HelperFunc {
	var out []HelperFunc
	for _, stmt := range tree.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || strings.HasPrefix(def.Name.Name, "_") {
			continue
		}
		fn := HelperFunc{Name: def.Name.Name, Signature: signature(def, src)}
		if len(def.Body) > 0 {
			if es, ok := def.Body[0].(*syntax.ExprStmt); ok {
				if lit, ok := es.X.(*syntax.Literal); ok && lit.Token == syntax.STRING {
					fn.Doc = dedent(lit.Value.(string))
				}
			}
		}
		out = append(out, fn)
	}
	return out
}

// signature gives def's parameter list as written, with its whitespace
// collapsed to single spaces.
func signature(def *syntax.DefStmt, src string) string {
	start, end := offset(src, def.Lparen), offset(src, def.Rparen)
	if start < 0 || end < start+1 {
		return ""
	}
	return strings.Join(strings.Fields(src[start+1:end]), " ")
}

// offset gives the byte offset of pos in src, or -1.
func offset(src string, pos syntax.Position) int {
	line, off := int32(1), 0
	for line < pos.Line {
		i := strings.IndexByte(src[off:], '\n')
		if i < 0 {
			return -1
		}
		off += i + 1
		line++
	}
	off += int(pos.Col) - 1
	if off > len(src) {
		return -1
	}
	return off
}

// dedent trims a docstring and removes the indentation its continuation
// lines share.
func dedent(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	indent := -1
	for _, l := range lines[min(1, len(lines)):] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " \t"))
		if indent < 0 || n < indent {
			indent = n
		}
	}
	for i, l := range lines {
		if i > 0 && indent > 0 && len(l) >= indent {
			l = l[indent:]
		}
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.Join(lines, "\n")
}
