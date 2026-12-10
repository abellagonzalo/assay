package report

import (
	"strconv"
	"strings"
	"testing"
)

const sectionsDoc = `A confirmed order gets exactly one invoice.

Requirement: Confirming an order creates one invoice
with no discount

Pre-conditions:
- Staging runs the PR build
- Deployment Available

Test data:
- Locale en-GB

Notes: The invoice number is not checked.`

func TestFlowSectionGivesItsDocstringSectionsBeforeItsSteps(t *testing.T) {
	got := renderWith(t, t.TempDir(), nil, nil, lines(started,
		ev(2, `"type":"flow_started","description":`+strconv.Quote(sectionsDoc)),
		ev(3, `"type":"phase_started","phase":"setup"`),
		ev(4, `"type":"uid","phase":"setup","uid":"ord-r1-ab-1","prefix":"ord"`),
		ev(5, `"type":"clock","phase":"setup","time":"2026-12-04T16:41:37Z"`),
		ev(6, `"type":"phase_finished","phase":"setup"`),
		ev(7, `"type":"phase_started","phase":"verify"`),
		ev(8, `"type":"step_started","phase":"verify","step":"Read"`),
		ev(9, `"type":"uid","phase":"verify","uid":"inv-r1-ab-2","prefix":"inv"`),
		ev(10, `"type":"step_finished","phase":"verify","step":"Read","duration_ms":0`),
		ev(11, `"type":"flow_finished","verdict":"pass"`),
		finished)...)
	want := "— A confirmed order gets exactly one invoice. — ✅ pass\n\n" +
		"**Requirement:** Confirming an order creates one invoice with no discount\n\n" +
		"**Pre-conditions**\n\n1. Staging runs the PR build\n2. Deployment Available\n\n" +
		"**Test data**\n\n- Locale en-GB\n- uid `ord` → `ord-r1-ab-1`\n- clock → `2026-12-04 16:41:37.000Z`\n\n" +
		"**Notes:** The invoice number is not checked.\n\n" +
		"**Steps**\n"
	if !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
	if strings.Contains(got, "inv-r1-ab-2`\n\n**Notes") || strings.Contains(got, "uid `inv`") {
		t.Errorf("a uid minted in verify is in Test data:\n%s", got)
	}
}

func TestTestDataListsWhatSetupRecordedWithoutAuthorItems(t *testing.T) {
	got := renderWith(t, t.TempDir(), nil, nil, lines(started,
		ev(2, `"type":"flow_started","description":"Makes an order."`),
		ev(3, `"type":"phase_started","phase":"setup"`),
		ev(4, `"type":"uid","phase":"setup","uid":"ord-r1-ab-1","prefix":"ord"`),
		ev(5, `"type":"phase_finished","phase":"setup"`),
		ev(6, `"type":"flow_finished","verdict":"pass"`),
		finished)...)
	if want := "**Test data**\n\n- uid `ord` → `ord-r1-ab-1`\n\n"; !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
}

func TestSectionsTheAuthorLeftOutAreOmitted(t *testing.T) {
	got := render(t, started, ev(2, `"type":"flow_started","description":"Checks the limit."`), ev(3, `"type":"flow_finished","verdict":"pass"`), finished)
	for _, s := range []string{"Requirement", "Pre-conditions", "Test data", "Notes"} {
		if strings.Contains(got, "**"+s) {
			t.Errorf("report gives %s for a docstring without it:\n%s", s, got)
		}
	}
}

func TestSkippedFlowGivesItsNotesBeforeItsReason(t *testing.T) {
	got := render(t, started,
		ev(2, `"type":"flow_started","description":"Checks the limit.\n\nNotes: Needs the db."`),
		ev(3, `"type":"flow_finished","verdict":"skipped","reason":"surface \"db\" is not bound"`), finished)
	want := "— Checks the limit. — ⏭️ skipped\n\n**Notes:** Needs the db.\n\nSkipped: "
	if !strings.Contains(got, want) {
		t.Errorf("want\n%s\ngot:\n%s", want, got)
	}
}

func TestAMultiLineGoalIsJoinedInTheTableAndHeading(t *testing.T) {
	got := render(t, started, ev(2, `"type":"flow_started","description":"Checks the\nlimit."`), ev(3, `"type":"flow_finished","verdict":"pass"`), finished)
	if !strings.Contains(got, "| g/a | Checks the limit. |") || !strings.Contains(got, "— Checks the limit. — ✅ pass") {
		t.Errorf("goal is not the first paragraph joined:\n%s", got)
	}
}
