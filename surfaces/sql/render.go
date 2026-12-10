package sql

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/abellagonzalo/assay/surface"
)

// tableWidth is the widest a horizontal table may be; a wider result is
// shown vertically, one record at a time, as psql's \x shows it.
const tableWidth = 120

// render shows a call as psql would: the statement, with its params as a
// comment, then the rows as a table, an execute's command tag, or the
// error.
func render(r surface.Recorded) surface.Rendering {
	stmt, _ := r.Args["sql"].(string)
	stmt = strings.TrimRight(stmt, "\n") + "\n"
	if params, ok := r.Args["params"].([]any); ok && len(params) > 0 {
		shown := make([]string, len(params))
		for i, p := range params {
			shown[i] = fmt.Sprintf("$%d = %s", i+1, literal(p))
		}
		stmt += "-- " + strings.Join(shown, ", ") + "\n"
	}
	out := surface.Rendering{Blocks: []surface.Block{{Lang: "sql", Text: stmt}}}
	res, ok := r.Result.(surface.Value)
	if !ok {
		return out
	}
	var body, meta string
	switch e, _ := res.Fields["error"].(map[string]any); {
	case e != nil:
		body = fmt.Sprintf("ERROR:  %v\n", e["message"])
		if e["code"] != "expect_rows" {
			body += fmt.Sprintf("SQLSTATE: %v\n", e["code"])
		}
		meta = fmt.Sprintf("ERROR %v", e["code"])
	case res.Object == ExecResult:
		meta, _ = res.Fields["command_tag"].(string)
		if meta == "" { // evidence from before command_tag was recorded
			n, _ := surface.IntOf(res.Fields["row_count"])
			meta = rows(n)
		}
		body = meta + "\n"
	default:
		columns, _ := res.Fields["columns"].([]any)
		list, _ := res.Fields["rows"].([]any)
		body, meta = table(columns, list), rows(int64(len(list)))
	}
	out.Blocks = append(out.Blocks, surface.Block{Text: body})
	out.Meta = []string{meta}
	return out
}

// rows gives psql's row count, e.g. "1 row" or "0 rows".
func rows(n int64) string {
	if n == 1 {
		return "1 row"
	}
	return fmt.Sprintf("%d rows", n)
}

// table gives rows as psql prints them: horizontally if that fits in
// TableWidth columns, otherwise vertically, then the row count.
func table(columns, list []any) string {
	names := make([]string, len(columns))
	widths := make([]int, len(columns))
	for i, c := range columns {
		names[i] = fmt.Sprint(c)
		widths[i] = utf8.RuneCountInString(names[i])
	}
	cells := make([][]string, len(list))
	numeric := make([][]bool, len(list))
	valueWidth := 0
	for r, row := range list {
		m, _ := row.(map[string]any)
		cells[r] = make([]string, len(names))
		numeric[r] = make([]bool, len(names))
		for i, name := range names {
			cells[r][i], numeric[r][i] = cell(m[name])
			w := utf8.RuneCountInString(cells[r][i])
			widths[i] = max(widths[i], w)
			valueWidth = max(valueWidth, w)
		}
	}
	total := 1 + 3*max(len(names)-1, 0)
	for _, w := range widths {
		total += w
	}

	var b strings.Builder
	line := func(s string) { b.WriteString(strings.TrimRight(s, " ") + "\n") }
	if total <= tableWidth || len(list) == 0 {
		head := make([]string, len(names))
		rule := make([]string, len(names))
		for i, n := range names {
			left := (widths[i] - utf8.RuneCountInString(n)) / 2
			head[i] = pad(strings.Repeat(" ", left)+n, widths[i], false)
			rule[i] = strings.Repeat("-", widths[i]+2)
		}
		line(" " + strings.Join(head, " | "))
		line(strings.Join(rule, "+"))
		for r := range cells {
			out := make([]string, len(names))
			for i := range names {
				out[i] = pad(cells[r][i], widths[i], numeric[r][i])
			}
			line(" " + strings.Join(out, " | "))
		}
	} else {
		nameWidth := 0
		for _, n := range names {
			nameWidth = max(nameWidth, utf8.RuneCountInString(n))
		}
		nameCol := max(nameWidth+1, len(recordLabel(len(list)))+1)
		for r := range cells {
			label := recordLabel(r + 1)
			line(label + strings.Repeat("-", nameCol-len(label)) + "+" + strings.Repeat("-", valueWidth+1))
			for i, n := range names {
				line(pad(n, nameCol, false) + "| " + cells[r][i])
			}
		}
	}
	b.WriteString("(" + rows(int64(len(list))) + ")\n")
	return b.String()
}

// recordLabel gives the line that opens the nth record of a vertical table.
func recordLabel(n int) string { return fmt.Sprintf("-[ RECORD %d ]", n) }

// pad pads s with spaces to width runes, on the left when right is set.
func pad(s string, width int, right bool) string {
	fill := strings.Repeat(" ", max(width-utf8.RuneCountInString(s), 0))
	if right {
		return fill + s
	}
	return s + fill
}

// cell gives a value as a table cell, and whether it is a number, which
// psql aligns right. NULL is shown as NULL, so that it cannot be taken
// for an empty string.
func cell(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "NULL", false
	case string:
		return strings.ReplaceAll(v, "\n", `\n`), false
	case bool:
		if v {
			return "t", false
		}
		return "f", false
	case int64, float64:
		if n, ok := surface.IntOf(v); ok {
			return strconv.FormatInt(n, 10), true
		}
		return strconv.FormatFloat(v.(float64), 'g', -1, 64), true
	case []byte:
		return `\x` + hex.EncodeToString(v), false
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v), false
	}
	return string(data), false
}

// literal gives a param as an SQL literal.
func literal(v any) string {
	if s, ok := v.(string); ok {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	s, _ := cell(v)
	return s
}
