package flow

import (
	"math"
	"net/netip"
	"regexp"
	"strings"

	"go.starlark.net/syntax"

	"github.com/abellagonzalo/assay/internal/problem"
)

// lint reports, as warnings, the string literals in tree that hold a URL
// or hostname or look like a secret, and the fail calls that look like an
// expectation. Docstrings are prose and are skipped. The lints are
// heuristics: each is tuned to stay quiet on ordinary strings.
func (c *checker) lint(tree *syntax.File) {
	docs := docstrings(tree)
	var visit func(n syntax.Node) bool
	visit = func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.LoadStmt:
			return false
		case *syntax.Literal:
			if n.Token != syntax.STRING || docs[n] {
				return true
			}
			s := n.Value.(string)
			switch {
			case looksLikeURL(s):
				c.add(problem.URLLiteral, n.TokenPos, "this string holds a URL or hostname",
					"hosts belong in the environment's binding: set base_url (HTTP) or dsn (SQL) there, and pass a path from the flow")
			case looksLikeSecret(s):
				c.add(problem.SecretLiteral, n.TokenPos, "this string looks like a secret",
					`declare the secret under secrets: in .assay/config.yaml and read it with ctx.secret("name"); a literal ends up in the repo`)
			}
		case *syntax.IfStmt:
			if comparison(n.Cond) {
				c.failsIn(n.True)
				c.failsIn(n.False)
			}
		}
		return true
	}
	syntax.Walk(tree, visit)
}

// docstrings gives the string literals that are a docstring of the file
// or of a function.
func docstrings(tree *syntax.File) map[*syntax.Literal]bool {
	out := map[*syntax.Literal]bool{}
	first := func(body []syntax.Stmt) {
		if len(body) == 0 {
			return
		}
		if es, ok := body[0].(*syntax.ExprStmt); ok {
			if lit := stringLiteral(es.X); lit != nil {
				out[lit] = true
			}
		}
	}
	first(tree.Stmts)
	syntax.Walk(tree, func(n syntax.Node) bool {
		if def, ok := n.(*syntax.DefStmt); ok {
			first(def.Body)
		}
		return true
	})
	return out
}

// comparison says whether e compares two values, as an expectation does.
func comparison(e syntax.Expr) bool {
	switch e := e.(type) {
	case *syntax.BinaryExpr:
		switch e.Op {
		case syntax.EQL, syntax.NEQ, syntax.LT, syntax.GT, syntax.LE, syntax.GE, syntax.IN, syntax.NOT_IN:
			return true
		case syntax.AND, syntax.OR:
			return comparison(e.X) || comparison(e.Y)
		}
	case *syntax.UnaryExpr:
		return e.Op == syntax.NOT && comparison(e.X)
	case *syntax.ParenExpr:
		return comparison(e.X)
	}
	return false
}

// failsIn reports the fail calls in stmts, not those in a function
// defined there, which runs somewhere else.
func (c *checker) failsIn(stmts []syntax.Stmt) {
	for _, stmt := range stmts {
		syntax.Walk(stmt, func(n syntax.Node) bool {
			switch n := n.(type) {
			case *syntax.DefStmt, *syntax.LambdaExpr:
				return false
			case *syntax.CallExpr:
				if id, ok := n.Fn.(*syntax.Ident); ok && id.Name == "fail" && !c.reportedAt(id.NamePos) {
					c.add(problem.FailAsExpectation, id.NamePos, "fail inside an if that compares values looks like an expectation, but fail ends the flow with error, where a failed expect gives fail",
						`write expect(actual, "label").to_equal(expected) instead: it records the values and the verdict is fail`)
				}
			}
			return true
		})
	}
}

var (
	urlScheme = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/"'<>]+`)
	hostname  = regexp.MustCompile(`(?i)^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+([a-z]{2,})(?::\d{1,5})?$`)
	localhost = regexp.MustCompile(`(?i)^localhost(?::\d{1,5})?$`)
)

// hostTLDs are the last labels that make a dotted string a hostname:
// without a list, order.created or report.json would be.
var hostTLDs = map[string]bool{
	"com": true, "net": true, "org": true, "io": true, "dev": true, "app": true, "cloud": true, "co": true,
	"eu": true, "de": true, "fr": true, "es": true, "it": true, "uk": true, "us": true, "nl": true, "at": true,
	"internal": true, "local": true, "svc": true, "lan": true, "test": true, "example": true, "localhost": true,
}

// looksLikeURL says whether s holds a URL, or is a hostname or IP address,
// optionally with a port.
func looksLikeURL(s string) bool {
	if urlScheme.MatchString(s) {
		return true
	}
	if localhost.MatchString(s) {
		return true
	}
	if m := hostname.FindStringSubmatch(s); m != nil && hostTLDs[strings.ToLower(m[1])] {
		return true
	}
	host := s
	if i := strings.LastIndex(s, ":"); i > 0 {
		host = s[:i]
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is4()
}

var (
	bearer       = regexp.MustCompile(`(?i)\bbearer\s+([^\s]{8,})`)
	knownSecret  = regexp.MustCompile(`^(?:gh[pousr]_[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{10,}|sk_(?:live|test)_[A-Za-z0-9]{10,}|eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,})$`)
	secretChars  = regexp.MustCompile(`^[A-Za-z0-9+/_=-]{24,}$`)
	uuidLike     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	placeholders = regexp.MustCompile(`^[%{$]`)
)

// looksLikeSecret says whether s is a token of a known shape, a Bearer
// header holding a token, or a long string of random-looking characters.
func looksLikeSecret(s string) bool {
	if m := bearer.FindStringSubmatch(s); m != nil && !placeholders.MatchString(m[1]) {
		return true
	}
	if knownSecret.MatchString(s) {
		return true
	}
	if !secretChars.MatchString(s) || uuidLike.MatchString(s) {
		return false
	}
	var letters, digits bool
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits = true
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			letters = true
		}
	}
	return letters && digits && entropy(s) >= 4.0
}

// entropy is the Shannon entropy of s, in bits per character.
func entropy(s string) float64 {
	counts := map[rune]float64{}
	n := 0.0
	for _, r := range s {
		counts[r]++
		n++
	}
	h := 0.0
	for _, k := range counts {
		p := k / n
		h -= p * math.Log2(p)
	}
	return h
}
