package assay_test

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/abellagonzalo/assay"
	"github.com/abellagonzalo/assay/internal/teleport/teleporttest"
)

// PostgresEnvVar names a DSN of a Postgres server the SQL tests may create
// databases on. Without it, they start a throwaway postgres container.
const PostgresEnvVar = "ASSAY_TEST_POSTGRES_DSN"

// RequirePostgresEnvVar, when set to any non-empty value, turns a missing
// Postgres from a skip into a failure, so CI can't lose the SQL tests silently.
const RequirePostgresEnvVar = "ASSAY_TEST_REQUIRE_POSTGRES"

var pg struct {
	once      sync.Once
	dsn       string // the server's admin DSN
	container string
	err       error
	databases atomic.Int64
}

func TestMain(m *testing.M) {
	teleporttest.Main()
	// Tests pick their environment themselves, never from the shell.
	os.Unsetenv(assay.EnvVar)
	code := m.Run()
	if pg.container != "" {
		_ = exec.Command("docker", "rm", "-f", pg.container).Run()
	}
	os.Exit(code)
}

// startPostgres gives the admin DSN of a Postgres server: $ASSAY_TEST_POSTGRES_DSN
// or a container started once per test binary and removed by TestMain. A
// test binary that panics leaves it running; find it with
// `docker ps --filter label=assay-test`.
func startPostgres() (string, error) {
	if dsn := os.Getenv(PostgresEnvVar); dsn != "" {
		return dsn, nil
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "-P", "--label", "assay-test",
		"-e", "POSTGRES_PASSWORD=assay", "postgres:17-alpine").Output()
	if err != nil {
		return "", fmt.Errorf("starting a postgres container (or set %s): %w", PostgresEnvVar, err)
	}
	pg.container = strings.TrimSpace(string(out))
	out, err = exec.Command("docker", "port", pg.container, "5432/tcp").Output()
	if err != nil {
		return "", fmt.Errorf("docker port: %w", err)
	}
	hostPort := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	hostPort = strings.Replace(hostPort, "0.0.0.0", "127.0.0.1", 1)
	dsn := "postgres://postgres:assay@" + hostPort + "/postgres?sslmode=disable"
	deadline := time.Now().Add(60 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := pgx.Connect(ctx, dsn)
		if err == nil {
			err = conn.Ping(ctx)
			_ = conn.Close(ctx)
		}
		cancel()
		if err == nil {
			return dsn, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("postgres did not become ready: %w", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// postgresDB creates a fresh database, runs seed in it and returns its DSN.
func postgresDB(t *testing.T, seed string) string {
	t.Helper()
	pg.once.Do(func() { pg.dsn, pg.err = startPostgres() })
	if pg.err != nil {
		if os.Getenv(RequirePostgresEnvVar) != "" {
			t.Fatalf("no postgres, and %s is set: %v", RequirePostgresEnvVar, pg.err)
		}
		t.Skipf("no postgres: %v", pg.err)
	}
	ctx := context.Background()
	name := fmt.Sprintf("assay_%d_%d", os.Getpid(), pg.databases.Add(1))
	admin, err := pgx.Connect(ctx, pg.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pg.dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	dsn := u.String()
	if seed != "" {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	return dsn
}

// sqlConfig declares one SQL surface, db, bound to dsn in the local
// environment, with extra binding fields.
func sqlConfig(dsn, extra string) string {
	return `version: 1
defaults: { environment: local }
surfaces:
  db: { type: sql }
environments:
  local:
    db: { dsn: "` + dsn + `"` + extra + ` }
`
}

const ordersSeed = `
CREATE TABLE orders (
  id      int PRIMARY KEY,
  status  text NOT NULL,
  total   numeric(10,2),
  ref     uuid,
  meta    jsonb,
  raw     json,
  created timestamptz,
  local   timestamp,
  day     date,
  blob    bytea,
  paid    bool,
  ratio   float8,
  tags    text[],
  span    interval
);
INSERT INTO orders VALUES
  (1, 'paid', 10.00, 'a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11', '{"n": 1, "x": [1.5, "a"]}', '{"k": null}',
   '2026-01-02 03:04:05.123456+00', '2026-01-02 03:04:05', '2026-01-02', '\xdeadbeef', true, 0.5, '{a,b}', '1 day'),
  (2, 'open', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);
`

func TestQueryReturnsRowsColumnsAndRowCountWithMappedTypes(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ""),
		"flows/query.star": `"""Orders read back with their documented types."""

def verify(ctx, db):
    res = db.query("SELECT * FROM orders WHERE id >= $1 ORDER BY id", [1])
    expect(res.row_count, "row_count").to_equal(2)
    expect(res.columns, "columns").to_equal(["id", "status", "total", "ref", "meta", "raw", "created", "local", "day", "blob", "paid", "ratio", "tags", "span"])
    expect(res.error, "error").to_equal(None)
    r = res.rows[0]
    expect(r["id"], "id").to_equal(1)
    expect(r["status"], "status").to_equal("paid")
    expect(r["total"], "numeric").to_equal("10.00")
    expect(r["ref"], "uuid").to_equal("a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11")
    expect(r["meta"], "jsonb").to_equal({"n": 1, "x": [1.5, "a"]})
    expect(r["raw"], "json").to_equal({"k": None})
    expect(r["created"], "timestamptz").to_equal("2026-01-02T03:04:05.123456Z")
    expect(r["local"], "timestamp").to_equal("2026-01-02T03:04:05Z")
    expect(r["day"], "date").to_equal("2026-01-02T00:00:00Z")
    expect(r["blob"], "bytea").to_equal(b"\xde\xad\xbe\xef")
    expect(r["paid"], "bool").to_equal(True)
    expect(r["ratio"], "float").to_equal(0.5)
    expect(r["tags"], "array").to_equal(["a", "b"])
    expect(r["span"], "other").to_equal("1 day")
    expect(res.rows[1]["total"], "null").to_equal(None)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	started, finished := calls(t, res.RunDir)
	if len(started) != 1 || started[0].Surface != "db" || started[0].Type != "sql" || started[0].Primitive != "query" {
		t.Fatalf("call_started = %+v, want one db.query", started)
	}
	if finished[0].Detail["read_only"] != true {
		t.Errorf("recorded detail = %#v, want read_only", finished[0].Detail)
	}
	result, _ := finished[0].Result.(map[string]any)
	if result["row_count"] != float64(2) {
		t.Errorf("recorded result = %#v", finished[0].Result)
	}
}

func TestWriteOnAReadOnlyBindingIsRejectedByTheServer(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ""),
		"flows/a_checked.star": `"""A write fails the flow."""

def verify(ctx, db):
    db.query("INSERT INTO orders (id, status) VALUES ($1, $2) RETURNING id", [3, "new"])
`,
		"flows/b_unchecked.star": `"""A write's server error is returned under check=False."""

def verify(ctx, db):
    res = db.query("UPDATE orders SET status = 'x' RETURNING id", check = False)
    expect(res.error["code"], "code").to_equal("25006")
    expect(res.error["message"], "message").to_equal("cannot execute UPDATE in a read-only transaction")
    expect(res.rows, "rows").to_equal([])
    after = db.query("SELECT count(*) AS n FROM orders WHERE status = 'x' OR id = 3")
    expect(after.rows, "unchanged").to_equal([{"n": 0}])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if len(res.Flows) != 2 {
		t.Fatalf("got %d flows", len(res.Flows))
	}
	if v := res.Flows[0]; v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "25006") {
		t.Errorf("checked write: verdict %q (%s), want fail citing SQLSTATE 25006", v.Verdict, v.Reason)
	}
	if v := res.Flows[1]; v.Verdict != assay.VerdictPass {
		t.Errorf("unchecked write: verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	_, finished := calls(t, res.RunDir)
	if result, _ := finished[0].Result.(map[string]any); result["error"] == nil {
		t.Errorf("recorded result of the rejected write = %#v, want its error", finished[0].Result)
	}
}

func TestExecuteCommitsWhenExpectRowsMatchesAndRollsBackWhenNot(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ", read_only: false"),
		"flows/a_match.star": `"""A guarded write that matches commits."""

def verify(ctx, db):
    res = db.execute("UPDATE orders SET status = $1 WHERE id = $2", ["refunded", 1], expect_rows = 1)
    expect(res.row_count, "row_count").to_equal(1)
    expect(res.command_tag, "command_tag").to_equal("UPDATE 1")
    expect(res.error, "error").to_equal(None)
`,
		"flows/b_mismatch.star": `"""A guarded write that touches the wrong number of rows fails."""

def verify(ctx, db):
    db.execute("UPDATE orders SET status = 'cancelled'", expect_rows = 1)
`,
		"flows/c_after.star": `"""The mismatched write was rolled back; the matched one was not."""

def verify(ctx, db):
    res = db.query("SELECT id, status FROM orders ORDER BY id")
    expect(res.rows, "rows").to_equal([{"id": 1, "status": "refunded"}, {"id": 2, "status": "open"}])
`,
		"flows/d_unchecked.star": `"""A mismatch under check=False is returned, still rolled back."""

def verify(ctx, db):
    res = db.execute("DELETE FROM orders", expect_rows = 0, check = False)
    expect(res.row_count, "row_count").to_equal(2)
    expect(res.error["code"], "code").to_equal("expect_rows")
    expect(res.command_tag, "command_tag").to_equal("DELETE 2")
    expect(db.query("SELECT id FROM orders").row_count, "kept").to_equal(2)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	want := []assay.Verdict{assay.VerdictPass, assay.VerdictFail, assay.VerdictPass, assay.VerdictPass}
	for i, v := range res.Flows {
		if v.Verdict != want[i] {
			t.Errorf("%s: verdict %q (%s), want %q", v.ID, v.Verdict, v.Reason, want[i])
		}
	}
	if r := res.Flows[1].Reason; !strings.Contains(r, "expected 1 row") || !strings.Contains(r, "2") || !strings.Contains(r, "rolled back") {
		t.Errorf("mismatch reason %q, want expected and actual counts and that it was rolled back", r)
	}
	_, finished := calls(t, res.RunDir)
	if finished[1].Detail["rolled_back"] != true {
		t.Errorf("mismatch detail = %#v, want rolled_back", finished[1].Detail)
	}
}

func TestExecuteOnAReadOnlyBindingFailsPreflight(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ""),
		"flows/write.star": `"""execute needs a writable binding."""

def verify(ctx, db):
    db.execute("DELETE FROM orders", expect_rows = 2)
`,
	})

	problems := preflightFailure(t, root, assay.RunOptions{})

	if problemCodes(problems) != "primitive_unavailable" || !strings.Contains(problems.Error(), "read_only") {
		t.Errorf("problems = %v, want primitive_unavailable naming read_only", problems)
	}
}

func TestMoreThanTenThousandRowsIsAnErrorWithAHintAndNotTruncated(t *testing.T) {
	dsn := postgresDB(t, "")
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ""),
		"flows/a_at_cap.star": `"""10,000 rows are fine."""

def verify(ctx, db):
    expect(db.query("SELECT g FROM generate_series(1, 10000) g").row_count, "rows").to_equal(10000)
`,
		"flows/b_over_cap.star": `"""10,001 rows are too many."""

def verify(ctx, db):
    db.query("SELECT g FROM generate_series(1, 10001) g")
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := res.Flows[0]; v.Verdict != assay.VerdictPass {
		t.Errorf("at the cap: verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	v := res.Flows[1]
	if v.Verdict != assay.VerdictError || v.Kind != assay.KindEnvironment {
		t.Fatalf("over the cap: verdict %q kind %q (%s), want an environment error", v.Verdict, v.Kind, v.Reason)
	}
	if !strings.Contains(v.Reason, "10000-row cap") || !strings.Contains(v.Reason, "LIMIT") {
		t.Errorf("reason %q, want the cap and a LIMIT hint", v.Reason)
	}
	_, finished := calls(t, res.RunDir)
	if finished[1].Result != nil {
		t.Errorf("over-cap call recorded a result; want none rather than a truncated one")
	}
}

func TestUnreachableServerFailsPreflight(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	root := project(t, map[string]string{
		"config.yaml": sqlConfig("postgres://qa:secret-pw@"+addr+"/orders?sslmode=disable&connect_timeout=2", ""),
		"flows/q.star": `"""Needs the database."""

def verify(ctx, db):
    db.query("SELECT 1")
`,
	})

	problems := preflightFailure(t, root, assay.RunOptions{})

	if problemCodes(problems) != "surface_unreachable" {
		t.Errorf("problems = %v, want surface_unreachable", problems)
	}
	if strings.Contains(problems.Error(), "secret-pw") {
		t.Errorf("problems %v leak the DSN's password", problems)
	}
}

// Reachability runs SELECT 1: a server that accepts the connection but
// cannot serve the binding's database fails pre-flight, where a TCP
// connect alone would pass.
func TestReachabilityRunsAQueryNotJustAConnect(t *testing.T) {
	u, err := url.Parse(postgresDB(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/no_such_database"
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(u.String(), ""),
		"flows/q.star": `"""Needs the database."""

def verify(ctx, db):
    db.query("SELECT 1")
`,
	})

	problems := preflightFailure(t, root, assay.RunOptions{})

	if problemCodes(problems) != "surface_unreachable" || !strings.Contains(problems.Error(), "no_such_database") {
		t.Errorf("problems = %v, want surface_unreachable naming the missing database", problems)
	}
}

func TestSlowStatementIsACallTimeout(t *testing.T) {
	dsn := postgresDB(t, "")
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ""),
		"flows/a_slow.star": `"""A statement slower than its timeout."""

def verify(ctx, db):
    db.query("SELECT pg_sleep(5)", timeout = "200ms")
`,
		"flows/b_after.star": `"""The surface still works after a timed-out call."""

def verify(ctx, db):
    expect(db.query("SELECT 1 AS one").rows, "rows").to_equal([{"one": 1}])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := res.Flows[0]; v.Verdict != assay.VerdictError || !strings.Contains(v.Reason, "scope: call") {
		t.Errorf("slow: verdict %q (%s), want a call-scope timeout", v.Verdict, v.Reason)
	}
	if v := res.Flows[1]; v.Verdict != assay.VerdictPass {
		t.Errorf("after: verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
}

func TestParamOfTheWrongTypeIsAnAuthorError(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ""),
		"flows/a_bad.star": `"""A uuid placeholder given a dict."""

def verify(ctx, db):
    db.query("SELECT id FROM orders WHERE ref = $1", [{"not": "a uuid"}])
`,
		"flows/b_ok.star": `"""Strings, ints, None and bytes bind to their placeholders."""

def verify(ctx, db):
    res = db.query("SELECT id FROM orders WHERE ref = $1 AND id = $2 AND total = $3 AND ($4::text IS NULL) AND blob = $5",
                   ["a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11", 1, "10.00", None, b"\xde\xad\xbe\xef"])
    expect(res.rows, "rows").to_equal([{"id": 1}])
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := res.Flows[0]; v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "params") {
		t.Errorf("bad param: verdict %q kind %q (%s), want an author error about params", v.Verdict, v.Kind, v.Reason)
	}
	if v := res.Flows[1]; v.Verdict != assay.VerdictPass {
		t.Errorf("good params: verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
}

func TestExecuteRunsOneStatementSoItCannotEscapeItsTransaction(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ", read_only: false"),
		"flows/a_escape.star": `"""A second statement is rejected, not run."""

def verify(ctx, db):
    db.execute("COMMIT; DELETE FROM orders", expect_rows = 0)
`,
		"flows/b_after.star": `"""Nothing was deleted."""

def verify(ctx, db):
    expect(db.query("SELECT id FROM orders").row_count, "kept").to_equal(2)
`,
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := res.Flows[0]; v.Verdict != assay.VerdictFail || !strings.Contains(v.Reason, "42601") {
		t.Errorf("two statements: verdict %q (%s), want fail citing SQLSTATE 42601", v.Verdict, v.Reason)
	}
	if v := res.Flows[1]; v.Verdict != assay.VerdictPass {
		t.Errorf("after: verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
}

func TestExecuteServerErrorIsReturnedUnderCheckFalse(t *testing.T) {
	dsn := postgresDB(t, ordersSeed)
	root := project(t, map[string]string{
		"config.yaml": sqlConfig(dsn, ", read_only: false"),
		"flows/dup.star": `"""A duplicate key comes back as result.error."""

def verify(ctx, db):
    res = db.execute("INSERT INTO orders (id, status) VALUES ($1, $2)", [1, "dup"], expect_rows = 1, check = False)
    expect(res.error["code"], "code").to_equal("23505")
    expect(res.row_count, "row_count").to_equal(0)
`,
	})

	if v := flowVerdict(t, runWith(t, root, assay.RunOptions{})); v.Verdict != assay.VerdictPass {
		t.Errorf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
}
