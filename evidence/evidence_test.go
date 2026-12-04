package evidence_test

import (
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/evidence"
)

const twoEvents = `{"seq":1,"ts":"2026-12-04T16:41:37Z","type":"flow_started","flow":"a","description":"","seed":"00"}
{"seq":2,"ts":"2026-12-04T16:41:37Z","type":"log","flow":"a","message":"hi"}
`

func TestAPartiallyWrittenLastLineIsIgnored(t *testing.T) {
	events, err := evidence.ReadEvents(strings.NewReader(twoEvents + `{"seq":3,"ts":"2026-12-04T16:41:3`))
	if err != nil {
		t.Fatalf("ReadEvents: %v", err)
	}
	if len(events) != 2 || events[1].Seq != 2 {
		t.Errorf("events = %+v, want the two complete ones", events)
	}
}

func TestACompleteLastLineWithoutANewlineIsRead(t *testing.T) {
	events, err := evidence.ReadEvents(strings.NewReader(strings.TrimSuffix(twoEvents, "\n")))
	if err != nil || len(events) != 2 {
		t.Errorf("ReadEvents = %d events, %v; want 2", len(events), err)
	}
}

func TestAMalformedLineBeforeTheLastIsAnError(t *testing.T) {
	_, err := evidence.ReadEvents(strings.NewReader("{\"seq\":1,\n" + twoEvents))
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("ReadEvents error = %v, want one naming line 1", err)
	}
}
