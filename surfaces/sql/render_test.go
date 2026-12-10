package sql_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay/surface"
	"github.com/abellagonzalo/assay/surfaces/sql"
)

func renderOf(t *testing.T, primitive string, rec surface.Recorded) surface.Rendering {
	t.Helper()
	for _, p := range sql.Type.Primitives {
		if p.Name == primitive {
			return p.Render(rec)
		}
	}
	t.Fatalf("no primitive %s", primitive)
	return surface.Rendering{}
}

func queryResult(columns []any, rows ...map[string]any) surface.Value {
	list := make([]any, len(rows))
	for i, r := range rows {
		list[i] = r
	}
	return sql.QueryResult.New(map[string]any{"columns": columns, "rows": list, "row_count": float64(len(rows)), "error": nil})
}

func TestRenderShowsAQueryAsAPsqlTable(t *testing.T) {
	got := renderOf(t, "query", surface.Recorded{
		Args: map[string]any{"sql": "SELECT id, country, status FROM orders WHERE id = $1\n"},
		Result: queryResult([]any{"id", "country", "status"},
			map[string]any{"id": "2f1c9a7e-0000-4000-8000-000000000001", "country": "DE", "status": "CONFIRMED"}),
	})
	want := surface.Rendering{
		Blocks: []surface.Block{
			{Lang: "sql", Text: "SELECT id, country, status FROM orders WHERE id = $1\n"},
			{Text: "                  id                  | country |  status\n" +
				"--------------------------------------+---------+-----------\n" +
				" 2f1c9a7e-0000-4000-8000-000000000001 | DE      | CONFIRMED\n" +
				"(1 row)\n"},
		},
		Meta: []string{"1 row"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestRenderShowsNullAndRightAlignsNumbers(t *testing.T) {
	got := renderOf(t, "query", surface.Recorded{
		Args: map[string]any{"sql": "SELECT n, note, ok, doc FROM t"},
		Result: queryResult([]any{"n", "note", "ok", "doc"},
			map[string]any{"n": float64(7), "note": nil, "ok": true, "doc": map[string]any{"a": float64(1)}},
			map[string]any{"n": float64(1234), "note": "", "ok": false, "doc": nil}),
	})
	want := "  n   | note | ok |   doc\n" +
		"------+------+----+---------\n" +
		"    7 | NULL | t  | {\"a\":1}\n" +
		" 1234 |      | f  | NULL\n" +
		"(2 rows)\n"
	if got.Blocks[1].Text != want {
		t.Errorf("got\n%s\nwant\n%s", got.Blocks[1].Text, want)
	}
}

func TestRenderShowsAnEmptyResultWithItsHeaders(t *testing.T) {
	got := renderOf(t, "query", surface.Recorded{
		Args:   map[string]any{"sql": "SELECT id FROM orders WHERE false"},
		Result: queryResult([]any{"id"}),
	})
	if want := " id\n----\n(0 rows)\n"; got.Blocks[1].Text != want {
		t.Errorf("got %q, want %q", got.Blocks[1].Text, want)
	}
	if !reflect.DeepEqual(got.Meta, []string{"0 rows"}) {
		t.Errorf("meta %q", got.Meta)
	}
}

func TestRenderSwitchesToVerticalPastOneHundredTwentyColumns(t *testing.T) {
	row := func(width int) surface.Rendering {
		return renderOf(t, "query", surface.Recorded{
			Args: map[string]any{"sql": "SELECT a, b"},
			Result: queryResult([]any{"a", "b"},
				map[string]any{"a": strings.Repeat("x", width), "b": "y"}),
		})
	}
	// A line is " " + a + " | " + b, so a 115-wide a makes it 120 columns.
	if fits := row(115).Blocks[1].Text; strings.HasPrefix(fits, "-[ RECORD") {
		t.Errorf("a 120-column table went vertical:\n%s", fits)
	}
	got := row(116).Blocks[1].Text
	want := "-[ RECORD 1 ]-+-" + strings.Repeat("-", 116) + "\n" +
		"a             | " + strings.Repeat("x", 116) + "\n" +
		"b             | y\n" +
		"(1 row)\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestRenderShowsAVerticalNullAsNull(t *testing.T) {
	got := renderOf(t, "query", surface.Recorded{
		Args: map[string]any{"sql": "SELECT order_id, discount"},
		Result: queryResult([]any{"order_id", "discount"},
			map[string]any{"order_id": strings.Repeat("9", 130), "discount": nil}),
	})
	if !strings.Contains(got.Blocks[1].Text, "\ndiscount      | NULL\n") {
		t.Errorf("got\n%s", got.Blocks[1].Text)
	}
}

func TestRenderShowsAnExecuteCommandTag(t *testing.T) {
	for _, tag := range []string{"UPDATE 3", "INSERT 0 1", "DELETE 0"} {
		got := renderOf(t, "execute", surface.Recorded{
			Args:   map[string]any{"sql": "UPDATE orders SET status = $1", "params": []any{"refunded"}},
			Result: sql.ExecResult.New(map[string]any{"row_count": float64(3), "command_tag": tag, "error": nil}),
		})
		want := surface.Rendering{
			Blocks: []surface.Block{
				{Lang: "sql", Text: "UPDATE orders SET status = $1\n-- $1 = 'refunded'\n"},
				{Text: tag + "\n"},
			},
			Meta: []string{tag},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %#v\nwant %#v", got, want)
		}
	}
}

func TestRenderShowsAServerErrorAfterTheStatement(t *testing.T) {
	got := renderOf(t, "execute", surface.Recorded{
		Args: map[string]any{"sql": "DELETE FROM orders"},
		Result: sql.ExecResult.New(map[string]any{"row_count": float64(0), "command_tag": "",
			"error": map[string]any{"code": "25006", "message": "cannot execute DELETE in a read-only transaction"}}),
	})
	want := surface.Rendering{
		Blocks: []surface.Block{
			{Lang: "sql", Text: "DELETE FROM orders\n"},
			{Text: "ERROR:  cannot execute DELETE in a read-only transaction\nSQLSTATE: 25006\n"},
		},
		Meta: []string{"ERROR 25006"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %#v\nwant %#v", got, want)
	}
}

func TestRenderShowsAnExpectRowsMismatchWithoutASQLSTATE(t *testing.T) {
	got := renderOf(t, "execute", surface.Recorded{
		Args: map[string]any{"sql": "DELETE FROM orders", "expect_rows": float64(1)},
		Result: sql.ExecResult.New(map[string]any{"row_count": float64(2), "command_tag": "DELETE 2",
			"error": map[string]any{"code": "expect_rows", "message": "execute: expected 1 row, got 2; rolled back"}}),
	})
	if want := "ERROR:  execute: expected 1 row, got 2; rolled back\n"; got.Blocks[1].Text != want {
		t.Errorf("got %q, want %q", got.Blocks[1].Text, want)
	}
}

func TestRenderOfACallWithNoResultShowsTheStatementAlone(t *testing.T) {
	got := renderOf(t, "query", surface.Recorded{Args: map[string]any{"sql": "SELECT pg_sleep(9)"}, Error: "timed out"})
	want := surface.Rendering{Blocks: []surface.Block{{Lang: "sql", Text: "SELECT pg_sleep(9)\n"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v", got)
	}
}
