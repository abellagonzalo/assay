package assay_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/evidence"
	"github.com/abellagonzalo/assay/surface"
)

// bus is a test-only surface type modelled on the non-normative Kafka
// sketch: a message bus with a topic, a per-flow consumer, a result object
// with methods and a derived surface.
type bus struct {
	mu     sync.Mutex
	log    []string
	failOn string // a primitive's name to fail with unclassifiedErr
}

func (b *bus) note(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, fmt.Sprintf(format, args...))
}

func (b *bus) lifecycle() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.log, " ")
}

type busConfig struct {
	Brokers string `assay:"brokers,required,endpoint" desc:"broker address"`
	Topic   string `assay:"topic" default:"events"`
}

type busInstance struct {
	b      *bus
	cfg    busConfig
	prefix string
}

func (i *busInstance) Ping(context.Context) error { i.b.note("ping"); return nil }
func (i *busInstance) Close() error               { i.b.note("close"); return nil }
func (i *busInstance) OpenFlow(_ context.Context, flow string) (surface.FlowInstance, error) {
	i.b.note("flow-open:%s", flow)
	return &busFlow{b: i.b}, nil
}

type busFlow struct{ b *bus }

func (f *busFlow) Close() error { f.b.note("flow-close"); return nil }

var unclassifiedErr = errors.New("kafka: broker exploded")

var busMessage = &surface.Object{
	Name:   "BusMessage",
	Fields: []surface.Field{{Name: "topic", Kind: surface.String}, {Name: "value", Kind: surface.String}},
	Methods: []surface.Method{{
		Name: "upper",
		Func: func(self surface.Value, _ map[string]any) (any, error) {
			return strings.ToUpper(self.Fields["value"].(string)), nil
		},
	}},
}

func (b *bus) surfaceType() *surface.Type {
	return &surface.Type{
		Name:    "bus",
		Version: "0.1",
		Config:  busConfig{},
		Open: func(_ context.Context, bd surface.Binding) (surface.Instance, error) {
			b.note("open")
			return &busInstance{b: b, cfg: bd.Config.(busConfig)}, nil
		},
		Primitives: []surface.Primitive{
			{
				Name:    "publish",
				Params:  []surface.Param{{Name: "value", Kind: surface.String, Required: true}},
				Returns: busMessage,
				Func: func(c *surface.Call) (any, error) {
					inst := c.Instance().(*busInstance)
					if c.FlowInstance() == nil {
						return nil, errors.New("no flow instance")
					}
					b.note("publish")
					c.Record("topic", inst.cfg.Topic)
					return busMessage.New(map[string]any{"topic": inst.cfg.Topic, "value": c.Arg("value")}), nil
				},
			},
			{
				Name:    "scoped",
				Params:  []surface.Param{{Name: "prefix", Kind: surface.String, Required: true}},
				Derives: true,
				Func: func(c *surface.Call) (any, error) {
					inst := *c.Instance().(*busInstance)
					inst.prefix = c.Arg("prefix").(string)
					return &inst, nil
				},
			},
			{
				Name: "prefix",
				Func: func(c *surface.Call) (any, error) { return c.Instance().(*busInstance).prefix, nil },
			},
			{Name: "protocol", Func: func(*surface.Call) (any, error) {
				return nil, surface.Protocol(map[string]any{"code": 503}, "broker said 503")
			}},
			{Name: "transport", Func: func(*surface.Call) (any, error) {
				return nil, surface.Transport(errors.New("dial tcp: refused"))
			}},
			{Name: "author", Func: func(*surface.Call) (any, error) {
				return nil, surface.AuthorError("bad_topic", "topic is not allowed", "use events")
			}},
			{Name: "cap", Func: func(*surface.Call) (any, error) {
				return nil, surface.CapExceeded("too many messages", "narrow the offset range")
			}},
			{Name: "mystery", Func: func(*surface.Call) (any, error) { return nil, unclassifiedErr }},
			{Name: "token", Func: func(c *surface.Call) (any, error) {
				c.Redact("bus-runtime-token-8841")
				return map[string]any{"token": "bus-runtime-token-8841"}, nil
			}},
		},
	}
}

const busConfigYAML = `version: 1
defaults: { environment: local }
surfaces:
  events: { type: bus }
environments:
  local:
    events: { brokers: "kafka:9092" }
`

func busRun(t *testing.T, b *bus, config, flowSrc string) *assay.RunResult {
	t.Helper()
	root := project(t, map[string]string{"config.yaml": config, "flows/f.star": flowSrc})
	p, err := assay.Open(root, assay.WithSurfaceTypes(b.surfaceType()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func TestACustomSurfaceTypeRunsLikeABuiltInOne(t *testing.T) {
	b := &bus{}
	res := busRun(t, b, busConfigYAML, `"""Publishes to the bus."""

def setup(ctx, events):
    m = events.publish("setup")
    ctx.defer(events.publish, "cleanup")

def verify(ctx, events):
    ctx.step("Publish")
    m = events.publish("hello")
    expect(m.topic, "default applied").to_equal("events")
    expect(m.upper(), "method").to_equal("HELLO")
    scoped = events.scoped("a-")
    expect(scoped.prefix(), "derived surface").to_equal("a-")
`)
	passes(t, res)
	want := "open ping flow-open:f publish publish publish flow-close close"
	if got := b.lifecycle(); got != want {
		t.Errorf("lifecycle = %q, want %q: the flow instance opens at flow start and closes after cleanups", got, want)
	}
	started, finished := calls(t, res.RunDir)
	if started[1].Type != "bus" {
		t.Errorf("call type = %q, want bus", started[1].Type)
	}
	if got := finished[1].Detail["topic"]; got != "events" {
		t.Errorf("call detail = %v, want what Record added", finished[1].Detail)
	}
	for _, e := range readEvents(t, res.RunDir) {
		if e.Type == evidence.RunStarted {
			types := e.Payload.(*evidence.RunStartedData).SurfaceTypes
			if !strings.Contains(fmt.Sprint(types), "bus") {
				t.Errorf("run_started surface types = %v, want bus", types)
			}
		}
	}
}

func TestFlowInstanceClosesAfterCleanupsEvenWhenTheFlowFails(t *testing.T) {
	b := &bus{}
	res := busRun(t, b, busConfigYAML, `"""Fails."""

def verify(ctx, events):
    ctx.step("Publish")
    ctx.defer(events.publish, "undo")
    expect(1, "one is two").to_equal(2)
`)
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictFail {
		t.Fatalf("verdict = %s, want fail", v.Verdict)
	}
	if got, want := b.lifecycle(), "open ping flow-open:f publish flow-close close"; got != want {
		t.Errorf("lifecycle = %q, want %q", got, want)
	}
}

func TestEachErrorClassOfACustomSurfaceTypeMapsToItsVerdict(t *testing.T) {
	cases := []struct {
		call     string
		verdict  assay.Verdict
		kind     assay.ErrorKind
		contains string
	}{
		{"events.protocol()", assay.VerdictFail, "", "broker said 503"},
		{"events.transport()", assay.VerdictError, assay.KindEnvironment, "refused"},
		{"events.author()", assay.VerdictError, assay.KindAuthor, "topic is not allowed"},
		{"events.cap()", assay.VerdictError, assay.KindEnvironment, "hint: narrow the offset range"},
		{"events.mystery()", assay.VerdictError, assay.KindEnvironment, "broker exploded"},
	}
	for _, c := range cases {
		t.Run(c.call, func(t *testing.T) {
			res := busRun(t, &bus{}, busConfigYAML, `"""One call."""

def verify(ctx, events):
    ctx.step("Call")
    `+c.call+"\n")
			v := flowVerdict(t, res)
			if v.Verdict != c.verdict || v.Kind != c.kind || !strings.Contains(v.Reason, c.contains) {
				t.Errorf("verdict = %s/%s (%s), want %s/%s mentioning %q", v.Verdict, v.Kind, v.Reason, c.verdict, c.kind, c.contains)
			}
		})
	}
}

func TestAProtocolErrorUnderCheckFalseReturnsItsResult(t *testing.T) {
	res := busRun(t, &bus{}, busConfigYAML, `"""Negative path."""

def verify(ctx, events):
    ctx.step("Call")
    r = events.protocol(check = False)
    expect(r["code"], "code").to_equal(503)
`)
	passes(t, res)
}

func TestAnUnclassifiedErrorIsTransportAndRecordsAFindingNamingTheSurfaceType(t *testing.T) {
	res := busRun(t, &bus{}, busConfigYAML, `"""Mystery."""

def verify(ctx, events):
    ctx.step("Call")
    events.mystery()
`)
	if v := flowVerdict(t, res); v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment {
		t.Errorf("verdict = %s/%s, want error/environment", v.Verdict, v.Kind)
	}
	if len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Message, "bus") || !strings.Contains(res.Findings[0].Message, "mystery") {
		t.Fatalf("findings = %+v, want one naming surface type bus and the primitive", res.Findings)
	}
	var recorded int
	for _, e := range readEvents(t, res.RunDir) {
		if e.Type == evidence.Finding {
			recorded++
		}
	}
	if recorded != 1 {
		t.Errorf("recorded %d finding events, want 1", recorded)
	}
}

func TestAClassifiedErrorRecordsNoFinding(t *testing.T) {
	res := busRun(t, &bus{}, busConfigYAML, `"""Transport."""

def verify(ctx, events):
    ctx.step("Call")
    events.transport()
`)
	if len(res.Findings) != 0 {
		t.Errorf("findings = %+v, want none", res.Findings)
	}
}

func TestAValueACustomSurfaceRedactsStaysOutOfEvidence(t *testing.T) {
	res := busRun(t, &bus{}, busConfigYAML, `"""Token."""

def verify(ctx, events):
    ctx.step("Token")
    t = events.token()["token"]
    ctx.log("token is " + t)
`)
	passes(t, res)
	noLeaks(t, res, "bus-runtime-token-8841")
}

func TestACustomSurfaceTypesConfigIsStrict(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": strings.Replace(busConfigYAML, `brokers: "kafka:9092"`, `brokers: "kafka:9092", brokerz: "x"`, 1)})
	p, err := assay.Open(root, assay.WithSurfaceTypes((&bus{}).surfaceType()))
	if err != nil {
		t.Fatal(err)
	}
	problems, err := p.Check(context.Background(), assay.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !problems.Blocking() || !strings.Contains(fmt.Sprint(problems), "brokerz") {
		t.Errorf("problems = %v, want the unknown key brokerz reported", problems)
	}
}

func TestTheStaticCheckCatchesAnUnknownPrimitiveOnACustomSurfaceType(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": busConfigYAML, "flows/f.star": `"""Typo."""

def verify(ctx, events):
    ctx.step("Publish")
    events.publsh("x")
`})
	p, err := assay.Open(root, assay.WithSurfaceTypes((&bus{}).surfaceType()))
	if err != nil {
		t.Fatal(err)
	}
	problems, err := p.Check(context.Background(), assay.CheckOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !problems.Blocking() || !strings.Contains(problemCodes(problems), "unknown_primitive") {
		t.Errorf("problems = %v, want unknown_primitive", problems)
	}
}

func TestRegisteringADuplicateOrBuiltInNameFailsAtOpen(t *testing.T) {
	root := project(t, map[string]string{"config.yaml": minimalConfig})
	custom := func(name string) *surface.Type {
		ty := (&bus{}).surfaceType()
		ty.Name = name
		return ty
	}
	for name, types := range map[string][]*surface.Type{
		"built-in":  {custom("http")},
		"duplicate": {custom("bus"), custom("bus")},
		"unnamed":   {custom("")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := assay.Open(root, assay.WithSurfaceTypes(types...)); err == nil {
				t.Fatal("Open succeeded, want an error")
			}
		})
	}
}

func TestTheReferenceListsACustomSurfaceType(t *testing.T) {
	out, err := assay.Reference("", assay.WithSurfaceTypes((&bus{}).surfaceType()))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Surface type `bus`", "brokers", "publish", "BusMessage"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("reference lacks %q", want)
		}
	}
	if !strings.Contains(strings.Join(assay.ReferenceSections(assay.WithSurfaceTypes((&bus{}).surfaceType())), ","), "bus") {
		t.Error("ReferenceSections lacks bus")
	}
}

type failingOpener struct{ busInstance }

func (f *failingOpener) OpenFlow(context.Context, string) (surface.FlowInstance, error) {
	return nil, errors.New("consumer group is locked")
}

func TestAFlowWhoseFlowInstanceCannotOpenEndsInEnvironmentErrorWithoutRunning(t *testing.T) {
	b := &bus{}
	ty := b.surfaceType()
	ty.Open = func(context.Context, surface.Binding) (surface.Instance, error) {
		return &failingOpener{busInstance{b: b}}, nil
	}
	root := project(t, map[string]string{"config.yaml": busConfigYAML, "flows/f.star": `"""Never runs."""

def verify(ctx, events):
    ctx.step("Publish")
    events.publish("x")
`})
	p, err := assay.Open(root, assay.WithSurfaceTypes(ty))
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(context.Background(), assay.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	v := flowVerdict(t, res)
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment || !strings.Contains(v.Reason, "consumer group is locked") {
		t.Errorf("verdict = %s/%s (%s), want an environment error naming the cause", v.Verdict, v.Kind, v.Reason)
	}
	if started, _ := calls(t, res.RunDir); len(started) != 0 {
		t.Errorf("%d calls ran, want none", len(started))
	}
}
