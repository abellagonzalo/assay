package assay_test

import (
	"context"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

func TestFlowWithoutDocstringIsRejected(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": minimalConfig,
		"flows/no_doc.star": `def verify(ctx):
    ctx.step("x")
`,
	})
	p, err := assay.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Run(context.Background(), assay.RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "docstring") || !strings.Contains(err.Error(), "no_doc") {
		t.Fatalf("Run error = %v, want a clear missing-docstring error naming the flow", err)
	}
}

func TestDialectRejectsWhileRecursionAndGlobalReassignment(t *testing.T) {
	cases := map[string]string{
		"while": `"""Loops forever."""

def verify(ctx):
    while True:
        pass
`,
		"global reassignment": `"""Reassigns a global."""

x = 1
x = 2

def verify(ctx):
    pass
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": src})
			p, err := assay.Open(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Run(context.Background(), assay.RunOptions{}); err == nil {
				t.Fatal("Run succeeded, want the flow rejected")
			}
		})
	}

	t.Run("recursion", func(t *testing.T) {
		root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": `"""Recurses."""

def fact(n):
    return 1 if n <= 1 else n * fact(n - 1)

def verify(ctx):
    ctx.step("Factorial")
    expect(fact(3), "fact").to_equal(6)
`})
		p, err := assay.Open(root)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Run(context.Background(), assay.RunOptions{})
		if codes := problemCodes(err); codes != "dialect_recursion" {
			t.Fatalf("Run refused with %q (%v), want dialect_recursion", codes, err)
		}
	})

	// Recursion the static check cannot see still fails when it happens.
	t.Run("recursion through a value", func(t *testing.T) {
		root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": `"""Recurses through a dict."""

FNS = {}

def fact(n):
    return 1 if n <= 1 else n * FNS["fact"](n - 1)

def verify(ctx):
    ctx.step("Factorial")
    FNS["fact"] = fact
    expect(fact(3), "fact").to_equal(6)
`})
		res := run(t, root)
		if v := res.Flows[0]; v.Verdict != assay.VerdictError || !strings.Contains(v.Reason, "recursive") {
			t.Fatalf("flow = %+v, want error about recursion", v)
		}
	})
}

func TestDialectHasSet(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": `"""Uses sets."""

def verify(ctx):
    ctx.step("Dedupe")
    expect(len(set([1, 2, 2, 3])), "distinct").to_equal(3)
`})
	if v := run(t, root).Flows[0]; v.Verdict != assay.VerdictPass {
		t.Fatalf("flow = %+v, want pass", v)
	}
}

func TestExecutionBudgetStopsRunawayFlows(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/f.star": `"""Loops far past the execution budget."""

def verify(ctx):
    ctx.step("Spin")
    for i in range(1000000000):
        pass
`})
	if v := run(t, root).Flows[0]; v.Verdict != assay.VerdictError {
		t.Fatalf("flow = %+v, want error", v)
	}
}
