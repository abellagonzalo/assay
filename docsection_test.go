package assay_test

import (
	"strings"
	"testing"
)

// docFlow is a flow whose docstring is doc.
func docFlow(doc string) string {
	return "\"\"\"" + doc + "\"\"\"\n\ndef verify(ctx):\n    ctx.step(\"s\")\n"
}

func TestAParagraphHeadedByAnUnknownSectionIsWarned(t *testing.T) {
	problems := checkFlow(t, docFlow("A confirmed order gets one invoice.\n\nTest Data:\n- Locale en-GB\n"))
	p := wantWarning(t, problems, "unknown_doc_section", 3, 1)
	for _, h := range []string{"Requirement", "Pre-conditions", "Test data", "Notes"} {
		if !strings.Contains(p.Hint, h) {
			t.Errorf("hint = %q, want it to list %s", p.Hint, h)
		}
	}
	if !strings.Contains(p.Message, "Test Data") {
		t.Errorf("message = %q, want it to name the heading", p.Message)
	}
}

func TestKnownDocSectionsAndProseAreQuiet(t *testing.T) {
	doc := `A confirmed order gets exactly one invoice.

It reads the invoice back from the database.

Requirement: Confirming an order creates one invoice

Pre-conditions:
- Staging runs the PR build
- Deployment Available

Test data:
- Locale en-GB

Notes: the invoice number is not checked.
`
	if problems := checkFlow(t, docFlow(doc)); len(problems) != 0 {
		t.Errorf("problems = %v, want none", problems)
	}
}

func TestAWordAndColonInsideAParagraphIsNotASection(t *testing.T) {
	doc := "Checks the invoice.\n\nThe order holds two lines\nNote: this line is inside a paragraph.\n"
	if problems := checkFlow(t, docFlow(doc)); len(problems) != 0 {
		t.Errorf("problems = %v, want none", problems)
	}
}

func TestAnIndentedUnknownSectionIsWarnedAtItsColumn(t *testing.T) {
	problems := checkFlow(t, docFlow("Checks the invoice.\n\n    Note: indented.\n"))
	wantWarning(t, problems, "unknown_doc_section", 3, 5)
}

func TestTheParagraphUnderABareHeadingIsItsBodyNotASection(t *testing.T) {
	doc := "Checks the invoice.\n\nTest data:\n\nLocale: en-GB\n"
	if problems := checkFlow(t, docFlow(doc)); len(problems) != 0 {
		t.Errorf("problems = %v, want none", problems)
	}
}
