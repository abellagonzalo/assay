package report

import (
	"encoding/xml"
	"fmt"
	"path"
	"strings"

	"github.com/abellagonzalo/assay/evidence"
)

// JUnit renders run as JUnit XML: one testsuite for the run, and one
// testcase per flow, its classname the flow's directory and its name the
// flow's file stem. fail, error and skipped become <failure>, <error> and
// <skipped>, each citing its e<seq>. Findings go in the suite's
// <system-err> and in their flow's, and never change a testcase. A failed
// pre-flight adds a synthetic preflight testcase whose <error> lists the
// problems.
func JUnit(run *evidence.Run) []byte {
	x := newIndex(run)
	var started evidence.RunStartedData
	if x.started != nil {
		started = *x.started.Payload.(*evidence.RunStartedData)
	}
	s := junitSuite{Name: "assay run " + started.RunID}
	if x.started != nil {
		s.Timestamp = x.started.TS.UTC().Format("2006-01-02T15:04:05")
	}
	if x.finished != nil && x.finished.DurationMS != nil {
		s.Time = seconds(*x.finished.DurationMS)
	}
	s.Props = []junitProperty{{"run_id", started.RunID}, {"environment", started.Env}, {"engine_version", started.EngineVersion}}
	if started.Git != nil {
		s.Props = append(s.Props, junitProperty{"git_commit", started.Git.Commit})
	}
	outcome := "incomplete"
	if x.finished != nil {
		outcome = string(x.finished.Payload.(*evidence.RunFinishedData).Outcome)
	}
	s.Props = append(s.Props, junitProperty{"outcome", outcome})

	findings := map[string][]string{}
	var runFindings []string
	for _, e := range x.findingEvents {
		fd := e.Payload.(*evidence.FindingData)
		line := fmt.Sprintf("e%d %s: %s", e.Seq, e.Flow, oneLine(fd.Message)) + leftoversLine(fd.Leftovers)
		findings[e.Flow] = append(findings[e.Flow], line)
		runFindings = append(runFindings, line)
	}
	for _, e := range x.unrecorded() {
		dr := e.Payload.(*evidence.DeferRegisteredData)
		line := fmt.Sprintf("e%d %s: cleanup %s outcome unknown: %s", e.Seq, e.Flow, dr.Name, noOutcome) + leftoversLine(x.unrecordedLeftovers(e))
		findings[e.Flow] = append(findings[e.Flow], line)
		runFindings = append(runFindings, line)
	}
	s.SystemErr = strings.Join(runFindings, "\n")

	if x.preflightFailed() {
		var lines []string
		for _, e := range x.problems {
			pd := e.Payload.(*evidence.ProblemData)
			line := fmt.Sprintf("e%d %s %s: %s", e.Seq, pd.Severity, pd.Code, oneLine(pd.Message))
			if loc := location(pd); loc != "" {
				line += " at " + loc
			}
			if pd.Hint != "" {
				line += "\n  hint: " + oneLine(pd.Hint)
			}
			lines = append(lines, line)
		}
		s.add(junitCase{Classname: "assay", Name: "preflight", Time: seconds(0), Error: &junitOutcome{
			Message: fmt.Sprintf("pre-flight failed with %d problem%s (e%d)", len(x.problems), plural(len(x.problems)), x.finished.Seq),
			Type:    string(evidence.OutcomePreflightFailed),
			Body:    strings.Join(lines, "\n"),
		}})
	}

	for _, f := range x.flows {
		c := newCase(f.id)
		c.SystemErr = strings.Join(findings[f.id], "\n")
		if f.finished == nil {
			c.Error = &junitOutcome{Message: "no verdict: the evidence has no flow_finished event", Type: "incomplete"}
			s.add(c)
			continue
		}
		ff := f.finished.Payload.(*evidence.FlowFinishedData)
		if f.finished.DurationMS != nil {
			c.Time = seconds(*f.finished.DurationMS)
		}
		switch ff.Verdict {
		case evidence.VerdictSkipped:
			c.Skipped = &junitOutcome{Message: fmt.Sprintf("e%d: %s", f.finished.Seq, oneLine(ff.Reason))}
		case evidence.VerdictFail, evidence.VerdictError:
			at, body := x.failure(f, ff, x.cause(f))
			outcome := &junitOutcome{Message: fmt.Sprintf("e%d: %s", at, cut(oneLine(body))), Body: body}
			if ff.Verdict == evidence.VerdictFail {
				outcome.Type = "fail"
				c.Failure = outcome
			} else {
				outcome.Type = string(ff.Kind)
				c.Error = outcome
			}
		}
		s.add(c)
	}
	// The flows a failed pre-flight or a killed run kept from starting.
	for _, id := range x.unstarted() {
		c := newCase(id)
		c.Skipped = &junitOutcome{Message: "not reached: the run is incomplete"}
		if x.finished != nil {
			c.Skipped.Message = fmt.Sprintf("e%d: preflight", x.finished.Seq)
		}
		s.add(c)
	}

	out, _ := xml.MarshalIndent(junitSuites{Suites: []junitSuite{s}}, "", "  ")
	return append([]byte(xml.Header), append(out, '\n')...)
}

func leftoversLine(uids []string) string {
	if len(uids) == 0 {
		return ""
	}
	return "\n  leftovers: " + strings.Join(uids, ", ")
}

// newCase gives the testcase of flow id: its directory as classname, its
// stem as name.
func newCase(id string) junitCase {
	dir, name := path.Split(id)
	return junitCase{Classname: strings.TrimSuffix(dir, "/"), Name: name}
}

func seconds(ms int64) string { return fmt.Sprintf("%d.%03d", ms/1000, ms%1000) }

type junitSuites struct {
	XMLName xml.Name     `xml:"testsuites"`
	Suites  []junitSuite `xml:"testsuite"`
}

type junitSuite struct {
	Name      string          `xml:"name,attr"`
	Tests     int             `xml:"tests,attr"`
	Failures  int             `xml:"failures,attr"`
	Errors    int             `xml:"errors,attr"`
	Skipped   int             `xml:"skipped,attr"`
	Time      string          `xml:"time,attr,omitempty"`
	Timestamp string          `xml:"timestamp,attr,omitempty"`
	Props     []junitProperty `xml:"properties>property"`
	Cases     []junitCase     `xml:"testcase"`
	SystemErr string          `xml:"system-err,omitempty"`
}

func (s *junitSuite) add(c junitCase) {
	s.Tests++
	switch {
	case c.Failure != nil:
		s.Failures++
	case c.Error != nil:
		s.Errors++
	case c.Skipped != nil:
		s.Skipped++
	}
	s.Cases = append(s.Cases, c)
}

type junitProperty struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type junitCase struct {
	Classname string        `xml:"classname,attr"`
	Name      string        `xml:"name,attr"`
	Time      string        `xml:"time,attr,omitempty"`
	Failure   *junitOutcome `xml:"failure"`
	Error     *junitOutcome `xml:"error"`
	Skipped   *junitOutcome `xml:"skipped"`
	SystemErr string        `xml:"system-err,omitempty"`
}

type junitOutcome struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr,omitempty"`
	Body    string `xml:",chardata"`
}
