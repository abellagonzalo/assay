package assay_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
)

// pollEvents gives the poll_started and poll_finished events of a run, and
// the poll_attempt events recorded for its attempts, in order. A poll
// records no expect event of its own.
func pollEvents(t *testing.T, events []evidence.Event) (started, finished *evidence.Event, attempts []evidence.Event) {
	t.Helper()
	for i := range events {
		e := &events[i]
		switch {
		case e.Type == evidence.PollStarted:
			started = e
		case e.Type == evidence.PollFinished:
			finished = e
		case e.Type == evidence.PollAttempt:
			attempts = append(attempts, *e)
		case e.Type == evidence.Expect && e.Attempt > 0:
			t.Errorf("e%d: the poll recorded an expect event for attempt %d", e.Seq, e.Attempt)
		}
	}
	if started == nil || finished == nil {
		t.Fatalf("no poll_started/poll_finished in %v", types(events))
	}
	if got := finished.Payload.(*evidence.PollFinishedData).Poll; got != started.Seq {
		t.Errorf("poll_finished links to e%d, want e%d", got, started.Seq)
	}
	return started, finished, attempts
}

func TestPollReturnsTheValueThatMatchedAndRecordsEveryAttempt(t *testing.T) {
	v, events := runFlow(t, `"""A value becomes ready on the third attempt."""

def verify(ctx):
    ctx.step("Wait")
    seen = []
    got = poll(lambda: seen.append(1) or len(seen), until = lambda n: n == 3, interval = "1ms")
    expect(got, "value").to_equal(3)
`)
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	started, finished, attempts := pollEvents(t, events)
	if len(attempts) != 3 {
		t.Fatalf("attempts recorded = %d, want 3", len(attempts))
	}
	var elapsed int64 = -1
	for i, e := range attempts {
		d := e.Payload.(*evidence.PollAttemptData)
		if d.Poll != started.Seq || d.Attempt != i+1 || e.Attempt != i+1 || d.Value != fmt.Sprint(i+1) || d.Matched != (i == 2) || d.Failure != "" {
			t.Errorf("attempt %d = #%d %+v", i+1, e.Attempt, d)
		}
		if d.ElapsedMS < elapsed {
			t.Errorf("attempt %d elapsed_ms %d went back from %d", i+1, d.ElapsedMS, elapsed)
		}
		elapsed = d.ElapsedMS
	}
	fd := finished.Payload.(*evidence.PollFinishedData)
	if fd.Outcome != evidence.PollMatched || fd.Attempts != 3 || fd.Value != "3" || finished.DurationMS == nil {
		t.Errorf("poll_finished = %+v", fd)
	}
}

func TestExhaustedPollFailsCitingTheLastAttempt(t *testing.T) {
	v, events := runFlow(t, `"""A value never becomes ready."""

def verify(ctx):
    ctx.step("Wait")
    seen = []
    poll(lambda: seen.append(1) or "pending-%d" % len(seen), until = lambda s: s == "ready", timeout = "30ms", interval = "10ms")
    ctx.step("Never reached")
`)
	if v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "flow.star:6:9: poll exhausted") {
		t.Fatalf("verdict = %q (%s), want fail located at the poll", v.Verdict, v.Reason)
	}
	_, finished, attempts := pollEvents(t, events)
	fd := finished.Payload.(*evidence.PollFinishedData)
	last := fmt.Sprintf(`"pending-%d"`, len(attempts))
	if !strings.Contains(v.Reason, `returned `+last+`,`) {
		t.Errorf("reason %q does not cite the last attempt's %q", v.Reason, last)
	}
	if fd.Outcome != evidence.PollExhausted || fd.Attempts != len(attempts) || fd.Value != last || len(attempts) < 2 {
		t.Errorf("poll_finished = %+v after %d attempts", fd, len(attempts))
	}
	for i, e := range attempts {
		if d := e.Payload.(*evidence.PollAttemptData); d.Matched || d.Value != fmt.Sprintf(`"pending-%d"`, i+1) {
			t.Errorf("attempt %d = %+v, want a non-match", i+1, d)
		}
	}
}

func TestExhaustedPollWithCheckFalseReturnsWhatHappened(t *testing.T) {
	v, events := runFlow(t, `"""A wait that may run out."""

def verify(ctx):
    ctx.step("Wait")
    r = poll(lambda: "pending", until = lambda s: s == "ready", timeout = 0.05, interval = 0.01, check = False)
    expect(r.matched, "matched").to_equal(False)
    expect(r.value, "value").to_equal("pending")
    expect(r.attempts, "attempts").to_be_at_least(2)
`)
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	_, finished, attempts := pollEvents(t, events)
	if fd := finished.Payload.(*evidence.PollFinishedData); fd.Outcome != evidence.PollExhausted || fd.Attempts != len(attempts) {
		t.Errorf("poll_finished = %+v after %d attempts", fd, len(attempts))
	}
}

func TestPollTreatsSurfaceFailuresInFnAsNonMatches(t *testing.T) {
	root := project(t, map[string]string{
		"config.yaml": terminalConfig,
		"flows/flow.star": `"""A command fails until its file appears."""

def verify(ctx, shell):
    ctx.step("Wait")
    marker = ctx.uid("mark")
    seen = []
    r = poll(lambda: seen.append(1) or shell.run("test -f /tmp/" + marker + " && echo up") if len(seen) < 3 else shell.run("touch /tmp/" + marker + " && echo up"),
             until = lambda r: r.stdout.strip() == "up", interval = "1ms")
    shell.run("rm -f /tmp/" + marker)
    expect(len(seen), "attempts").to_equal(3)
`,
	})
	res := run(t, root)
	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	_, _, attempts := pollEvents(t, readEvents(t, res.RunDir))
	for i, e := range attempts[:2] {
		if d := e.Payload.(*evidence.PollAttemptData); d.Matched || d.Value != "" || !strings.Contains(d.Failure, "exit") {
			t.Errorf("attempt %d = %+v, want a non-match citing the failed command, with no value", i+1, d)
		}
	}
}

func TestPollKeepsGoingThroughADroppedConnection(t *testing.T) {
	var mu sync.Mutex
	dropped := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/health" && dropped < 2 {
			dropped++
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/flow.star": `"""The service comes up."""

def verify(ctx, api):
    ctx.step("Wait")
    poll(lambda: api.get("/health"), until = lambda r: r.status == 200, interval = "1ms")
`})
	res := runWith(t, root, assay.RunOptions{})
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
	events := readEvents(t, res.RunDir)
	var callAttempts []int
	var callsStarted [][]int64
	for _, e := range events {
		if e.Type == evidence.CallStarted || e.Type == evidence.CallFinished {
			callAttempts = append(callAttempts, e.Attempt)
		}
		if e.Type == evidence.CallStarted {
			callsStarted = append(callsStarted, []int64{e.Seq})
		}
	}
	if want := []int{1, 1, 2, 2, 3, 3}; !slices.Equal(callAttempts, want) {
		t.Errorf("call events' attempts = %v, want %v", callAttempts, want)
	}
	_, finished, attempts := pollEvents(t, events)
	if fd := finished.Payload.(*evidence.PollFinishedData); fd.Attempts != 3 || len(attempts) != 3 {
		t.Errorf("poll_finished = %+v, want a match on attempt 3", fd)
	}
	for i, e := range attempts {
		if d := e.Payload.(*evidence.PollAttemptData); !slices.Equal(d.Calls, callsStarted[i]) {
			t.Errorf("attempt %d calls = %v, want %v", i+1, d.Calls, callsStarted[i])
		}
	}
	if d := attempts[0].Payload.(*evidence.PollAttemptData); d.Matched || d.Failure == "" || d.Value != "" {
		t.Errorf("attempt 1 = %+v, want a non-match citing the transport failure", d)
	}
}

func TestErrorsInPollCallbacksEndTheFlowAtOnce(t *testing.T) {
	cases := map[string]struct{ call, reason string }{
		"starlark error in fn":    {`poll(lambda: 1 // 0, until = lambda n: True)`, "division by zero"},
		"starlark error in until": {`poll(lambda: 1, until = lambda n: n.missing)`, "missing"},
		"until not a bool":        {`poll(lambda: [1], until = lambda n: n)`, "until must return a bool"},
		"expect in until":         {`poll(lambda: 1, until = lambda n: expect(n, "n").to_equal(1))`, "expect cannot be called inside a poll callback"},
		"step in fn":              {`poll(lambda: ctx.step("Inner"), until = lambda n: True)`, "ctx.step cannot be called inside a poll callback"},
		"defer in fn":             {`poll(lambda: ctx.defer(print), until = lambda n: True)`, "ctx.defer cannot be called inside a poll callback"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			v, events := runFlow(t, `"""A poll whose callback is broken."""

def verify(ctx):
    ctx.step("Wait")
    `+tc.call+`
`)
			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, tc.reason) {
				t.Fatalf("verdict = %q kind %q (%s), want an author error saying %q", v.Verdict, v.Kind, v.Reason, tc.reason)
			}
			_, finished, _ := pollEvents(t, events)
			if fd := finished.Payload.(*evidence.PollFinishedData); fd.Outcome != evidence.PollError || fd.Attempts != 0 {
				t.Errorf("poll_finished = %+v, want error before any attempt completed", fd)
			}
		})
	}
}

func TestPollTimeoutsAndIntervalsAcceptSecondsAndDurations(t *testing.T) {
	for _, arg := range []string{`5`, `"5s"`, `5.0`, `time.second * 5`} {
		t.Run(arg, func(t *testing.T) {
			v, events := runFlow(t, `"""Timeouts in any form."""

def verify(ctx):
    ctx.step("Wait")
    poll(lambda: 1, until = lambda n: True, timeout = `+arg+`, interval = `+arg+`)
`)
			if v.Verdict != assay.VerdictPass {
				t.Fatalf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
			}
			started, _, _ := pollEvents(t, events)
			if d := started.Payload.(*evidence.PollStartedData); d.Timeout != "5s" || d.Interval != "5s" || !d.Check {
				t.Errorf("poll_started = %+v, want 5s/5s/check", d)
			}
		})
	}
}

func TestPollDefaultsToThirtySecondsEverySecond(t *testing.T) {
	_, events := runFlow(t, `"""Defaults."""

def verify(ctx):
    ctx.step("Wait")
    poll(lambda: 1, until = lambda n: True)
`)
	started, _, _ := pollEvents(t, events)
	if d := started.Payload.(*evidence.PollStartedData); d.Timeout != "30s" || d.Interval != "1s" {
		t.Errorf("poll_started = %+v, want 30s/1s", d)
	}
}

func TestPollRejectsNonPositiveDurations(t *testing.T) {
	v, _ := runFlow(t, `"""A zero interval."""

def verify(ctx):
    ctx.step("Wait")
    poll(lambda: 1, until = lambda n: True, interval = 0)
`)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "must be positive") {
		t.Errorf("verdict = %q kind %q (%s), want an author error", v.Verdict, v.Kind, v.Reason)
	}
}

func TestPollStopsWaitingWhenTheRunIsCancelled(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig, "flows/flow.star": `"""A long wait."""

def verify(ctx):
    ctx.step("Wait")
    poll(lambda: 1, until = lambda n: False, timeout = "2h", interval = "1h")
`})
	p, err := openWithTypes(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := p.Run(ctx, assay.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("poll kept waiting after the run was cancelled")
	}
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictError || v.Reason != "interrupted" {
		t.Errorf("verdict = %q (%s), want error with reason interrupted", v.Verdict, v.Reason)
	}
}

func TestTimeModuleGivesDurationsButNoUnrecordedClock(t *testing.T) {
	v, _ := runFlow(t, `"""Durations come from time; the clock from ctx.now()."""

def verify(ctx):
    ctx.step("Time")
    expect(str(time.second * 90), "duration").to_equal("1m30s")
    expect(hasattr(time, "now"), "time.now").to_equal(False)
`)
	if v.Verdict != assay.VerdictPass {
		t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
}

// slowServer answers after 3s, or when the client gives up.
func slowServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// callTimeouts gives the timeout each call_started recorded.
func callTimeouts(t *testing.T, events []evidence.Event) []time.Duration {
	t.Helper()
	var out []time.Duration
	for _, e := range events {
		if e.Type != evidence.CallStarted {
			continue
		}
		d, err := time.ParseDuration(e.Payload.(*evidence.CallStartedData).Args["timeout"].(string))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestPollTimeoutBoundsTheCallsInsideIt(t *testing.T) {
	for _, check := range []string{"True", "False"} {
		t.Run("check="+check, func(t *testing.T) {
			srv := slowServer(t)
			root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/flow.star": `"""The service is too slow."""

def verify(ctx, api):
    ctx.step("Wait")
    r = poll(lambda: api.get("/slow"), until = lambda r: r.status == 200, timeout = "1s", interval = "100ms", check = ` + check + `)
    expect(r.matched, "matched").to_equal(False)
`})
			start := time.Now()
			res := runWith(t, root, assay.RunOptions{})
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("run took %s, want the poll to end within about 1s", took)
			}
			v := flowVerdict(t, res)
			if check == "True" && (v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "poll exhausted")) {
				t.Errorf("verdict = %q (%s), want fail: poll exhausted", v.Verdict, v.Reason)
			}
			if check == "False" && v.Verdict != assay.VerdictPass {
				t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
			}
			events := readEvents(t, res.RunDir)
			_, finished, _ := pollEvents(t, events)
			if fd := finished.Payload.(*evidence.PollFinishedData); fd.Outcome != evidence.PollExhausted {
				t.Errorf("poll_finished = %+v, want exhausted", fd)
			}
			timeouts := callTimeouts(t, events)
			if len(timeouts) == 0 || timeouts[0] > time.Second {
				t.Errorf("calls ran with timeouts %v, want at most 1s", timeouts)
			}
		})
	}
}

func TestACallInsideAPollKeepsAShorterTimeoutOfItsOwn(t *testing.T) {
	srv := slowServer(t)
	root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/flow.star": `"""Each attempt gives up quickly."""

def verify(ctx, api):
    ctx.step("Wait")
    poll(lambda: api.get("/slow", timeout = "100ms"), until = lambda r: r.status == 200, timeout = "1s", interval = "1ms", check = False)
`})
	res := runWith(t, root, assay.RunOptions{})
	timeouts := callTimeouts(t, readEvents(t, res.RunDir))
	if len(timeouts) < 2 || timeouts[0] != 100*time.Millisecond {
		t.Errorf("calls ran with timeouts %v, want the first at its own 100ms", timeouts)
	}
}

func TestPollTimeoutBoundsCallsOfEverySurfaceType(t *testing.T) {
	cases := map[string]struct {
		config func(t *testing.T) string
		fn     string
	}{
		"terminal": {func(*testing.T) string { return terminalConfig }, `shell.run("sleep 3")`},
		"sql":      {func(t *testing.T) string { return sqlConfig(postgresDB(t, ""), "") }, `db.query("SELECT pg_sleep(3)")`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			surface := strings.SplitN(tc.fn, ".", 2)[0]
			root := project(t, map[string]string{"config.yaml": tc.config(t), "flows/flow.star": `"""The command is too slow."""

def verify(ctx, ` + surface + `):
    ctx.step("Wait")
    poll(lambda: ` + tc.fn + `, until = lambda r: True, timeout = "1s", check = False)
`})
			start := time.Now()
			res := runWith(t, root, assay.RunOptions{})
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("run took %s, want the poll to end within about 1s", took)
			}
			if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
				t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
			}
			events := readEvents(t, res.RunDir)
			_, _, attempts := pollEvents(t, events)
			if d := attempts[0].Payload.(*evidence.PollAttemptData); d.Matched || !strings.Contains(d.Failure, "scope: call") {
				t.Errorf("attempt 1 = %+v, want a call-scope timeout", d)
			}
			if timeouts := callTimeouts(t, events); len(timeouts) == 0 || timeouts[0] > time.Second {
				t.Errorf("calls ran with timeouts %v, want at most 1s", timeouts)
			}
		})
	}
}

func TestExhaustedHTTPPollCitesTheStatusAndTheStartOfTheBody(t *testing.T) {
	body := strings.Repeat("b", 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Internal-Token", "tok-123")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	root := project(t, map[string]string{"config.yaml": httpConfig(srv.URL, ""), "flows/flow.star": `"""The service never comes up."""

def verify(ctx, api):
    ctx.step("Wait")
    poll(lambda: api.get("/health", check = False), until = lambda r: r.status == 200, timeout = "50ms", interval = "10ms")
`})
	res := runWith(t, root, assay.RunOptions{})
	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, `returned HttpResponse(status=503, text="bbb`) {
		t.Fatalf("verdict = %q (%s), want fail citing the status and body", v.Verdict, v.Reason)
	}
	if strings.Contains(v.Reason, "tok-123") || strings.Contains(v.Reason, body[:300]) {
		t.Errorf("reason %q gives headers or more than about 200 characters of body", v.Reason)
	}
	_, finished, _ := pollEvents(t, readEvents(t, res.RunDir))
	fd := finished.Payload.(*evidence.PollFinishedData)
	if n := len([]rune(fd.Value)); n > 201 || !strings.HasSuffix(fd.Value, "…") || !strings.Contains(v.Reason, fd.Value) {
		t.Errorf("poll_finished.value = %q (%d characters), want the same short form the reason gives", fd.Value, n)
	}
}

func TestAnInnerPollEndsWhenTheOuterPollMust(t *testing.T) {
	start := time.Now()
	v, _ := runFlow(t, `"""A poll inside a poll."""

def verify(ctx):
    ctx.step("Wait")
    inner = lambda: poll(lambda: 1, until = lambda n: False, timeout = "30s", interval = "50ms", check = False)
    r = poll(inner, until = lambda r: r.matched, timeout = "300ms", check = False)
    expect(r.matched, "matched").to_equal(False)
`)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("run took %s, want the inner poll to end with the outer one's 300ms", took)
	}
	if v.Verdict != assay.VerdictPass {
		t.Errorf("verdict = %q (%s), want pass", v.Verdict, v.Reason)
	}
}

func TestSQLPollAttemptsRecordWhyTheStatementFailed(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": sqlConfig(postgresDB(t, ""), ""), "flows/flow.star": `"""The table never appears."""

def verify(ctx, db):
    ctx.step("Wait")
    poll(lambda: db.query("SELECT * FROM not_there", check = False), until = lambda r: r.error == None, timeout = "1s", interval = "200ms", check = False)
`})
	res := runWith(t, root, assay.RunOptions{})
	_, _, attempts := pollEvents(t, readEvents(t, res.RunDir))
	if d := attempts[0].Payload.(*evidence.PollAttemptData); !strings.Contains(d.Value, `error={"code": "42P01"`) {
		t.Errorf("attempt 1 value = %q, want it to give the statement's error", d.Value)
	}
}

func TestExhaustedSQLPollCitesTheStatementsErrorNotAnAttemptCutShort(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": sqlConfig(postgresDB(t, ""), ""), "flows/flow.star": `"""The table never appears."""

def verify(ctx, db):
    ctx.step("Wait")
    poll(lambda: db.query("SELECT * FROM not_there", check = False), until = lambda r: r.error == None, timeout = "50ms", interval = "10ms")
`})
	for range 5 {
		res := runWith(t, root, assay.RunOptions{})
		v := flowVerdict(t, res)
		if v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, `"42P01"`) {
			t.Fatalf("verdict = %q (%s), want fail citing the 42P01 error", v.Verdict, v.Reason)
		}
		_, finished, _ := pollEvents(t, readEvents(t, res.RunDir))
		if fd := finished.Payload.(*evidence.PollFinishedData); !strings.Contains(fd.Value, `"42P01"`) {
			t.Fatalf("poll_finished.value = %q, want the 42P01 error", fd.Value)
		}
	}
}

func TestExhaustedPollCitesItsLastAttemptNotCutShortByItsEnd(t *testing.T) {
	// Attempts 1 to 3 fail at once, each with its own exit code; attempt 4
	// outlasts the whole poll, so the poll's end cuts it short however
	// slowly the machine runs.
	count := filepath.Join(t.TempDir(), "count")
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/flow.star": `"""The command fails three times, then hangs."""

def verify(ctx, shell):
    ctx.step("Wait")
    poll(lambda: shell.run("echo x >> '` + count + `'; n=$(wc -l < '` + count + `'); if [ $n -gt 3 ]; then sleep 30; fi; exit $((10 + n))"),
         until = lambda r: False, timeout = "2s", interval = "10ms")
`})
	res := runWith(t, root, assay.RunOptions{})
	_, finished, attempts := pollEvents(t, readEvents(t, res.RunDir))
	if len(attempts) != 4 {
		t.Fatalf("%d attempts recorded, want 4", len(attempts))
	}
	last := attempts[3].Payload.(*evidence.PollAttemptData)
	if !strings.Contains(last.Failure, "timeout") {
		t.Fatalf("last attempt = %+v, want it cut short by the poll's end", last)
	}
	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "code 13") ||
		!strings.Contains(v.Reason, "attempt 4 was cut short by the poll's end, and attempt 3") {
		t.Fatalf("verdict = %q (%s), want fail citing attempt 3's exit, saying attempt 4 was cut short", v.Verdict, v.Reason)
	}
	if fd := finished.Payload.(*evidence.PollFinishedData); fd.Attempts != 4 {
		t.Errorf("poll_finished = %+v after 4 recorded attempts", fd)
	}
}

func TestOneSlowAttemptLeavesThePollItsRemainingChances(t *testing.T) {
	marker := t.TempDir() + "/seen"
	root := project(t, map[string]string{"config.yaml": terminalConfig, "flows/flow.star": `"""The first attempt is slow; later ones are quick and match."""

def verify(ctx, shell):
    ctx.step("Wait")
    poll(lambda: shell.run("if [ -f ` + marker + ` ]; then echo up; else touch ` + marker + `; sleep 0.3; echo down; fi"),
         until = lambda r: r.stdout.strip() == "up", timeout = "500ms", interval = "10ms")
`})
	res := runWith(t, root, assay.RunOptions{})
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict = %q (%s), want pass: a quick second attempt fits in the time left", v.Verdict, v.Reason)
	}
}
