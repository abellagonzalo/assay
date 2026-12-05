package assay_test

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/abellagonzalo/assay"
)

// tagged is a passing flow with the given header line.
func tagged(header string) string {
	return `"""Passes."""

` + header + `

def verify(ctx):
    ctx.step("One is one")
    expect(1, "one").to_equal(1)
`
}

func selectionProject(t *testing.T) *assay.Project {
	t.Helper()
	root := project(t, map[string]string{
		"config.yaml":                minimalConfig,
		"flows/smoke.star":           tagged(`flow(tags = ["smoke"])`),
		"flows/checkout/pay.star":    tagged(`flow(tags = ["smoke", "money"])`),
		"flows/checkout/refund.star": tagged(`flow(timeout = "2m", tags = ["money"])`),
		"flows/checkout/eu/vat.star": tagged(`flow(tags = ["eu"])`),
		"flows/profile/country.star": tagged(""),
	})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSelectByIdPathAndGlob(t *testing.T) {
	p := selectionProject(t)
	cases := []struct {
		name      string
		selectors []string
		want      []string
	}{
		{"nothing selects every flow", nil, []string{"checkout/eu/vat", "checkout/pay", "checkout/refund", "profile/country", "smoke"}},
		{"id", []string{"checkout/pay"}, []string{"checkout/pay"}},
		{"path", []string{filepath.Join(p.Root(), ".assay", "flows", "checkout", "refund.star")}, []string{"checkout/refund"}},
		{"directory path", []string{filepath.Join(p.Root(), ".assay", "flows", "checkout", "eu")}, []string{"checkout/eu/vat"}},
		{"one level", []string{"checkout/*"}, []string{"checkout/pay", "checkout/refund"}},
		{"any depth under a dir", []string{"checkout/**"}, []string{"checkout/eu/vat", "checkout/pay", "checkout/refund"}},
		{"everything", []string{"**"}, []string{"checkout/eu/vat", "checkout/pay", "checkout/refund", "profile/country", "smoke"}},
		{"union without duplicates, sorted", []string{"smoke", "checkout/*", "checkout/pay"}, []string{"checkout/pay", "checkout/refund", "smoke"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := p.Select(c.selectors, nil)
			if err != nil {
				t.Fatalf("Select: %v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Select(%q) = %q, want %q", c.selectors, got, c.want)
			}
		})
	}
}

func TestSelectByTagIsAnOr(t *testing.T) {
	p := selectionProject(t)
	cases := []struct {
		name      string
		selectors []string
		tags      []string
		want      []string
	}{
		{"one tag", nil, []string{"money"}, []string{"checkout/pay", "checkout/refund"}},
		{"two tags", nil, []string{"eu", "smoke"}, []string{"checkout/eu/vat", "checkout/pay", "smoke"}},
		{"tags narrow selectors", []string{"checkout/*"}, []string{"smoke"}, []string{"checkout/pay"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := p.Select(c.selectors, c.tags)
			if err != nil {
				t.Fatalf("Select: %v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Select(%q, %q) = %q, want %q", c.selectors, c.tags, got, c.want)
			}
		})
	}
}

func TestEmptySelectionIsAUsageError(t *testing.T) {
	p := selectionProject(t)
	cases := []struct {
		name      string
		selectors []string
		tags      []string
	}{
		{"unknown id", []string{"checkout/nope"}, nil},
		{"glob matching nothing", []string{"orders/*"}, nil},
		{"one selector of several matching nothing", []string{"smoke", "orders/*"}, nil},
		{"unknown tag", nil, []string{"nightly"}},
		{"tag outside the selection", []string{"profile/*"}, []string{"money"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := p.Select(c.selectors, c.tags)
			if !errors.Is(err, assay.ErrUsage) {
				t.Fatalf("Select(%q, %q) = %q, %v; want a usage error", c.selectors, c.tags, got, err)
			}
		})
	}
}
