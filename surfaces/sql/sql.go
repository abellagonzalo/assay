// Package sql is the built-in SQL surface type: Postgres queries and guarded
// writes through query and execute, each its own transaction. It is
// implemented only through the public surface package.
package sql

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/abellagonzalo/assay/surface"
)

// RowCap is the most rows a query may return.
const RowCap = 10_000

// Config is an SQL binding.
type Config struct {
	DSN      string `assay:"dsn,required,endpoint" desc:"the Postgres connection string, e.g. postgres://user:pw@host:5432/db"`
	ReadOnly bool   `assay:"read_only" default:"true" desc:"run every statement in a READ ONLY transaction, so the server rejects writes (default: true)"`
}

// errorField is the error field every result carries: None on success.
var errorField = surface.Field{Name: "error", Kind: surface.Map, Desc: "None on success; under check=False, why the call failed as {code, message}: the SQLSTATE and the server's message, or code \"expect_rows\" for a row-count mismatch"}

// QueryResult is what query returns.
var QueryResult = &surface.Object{
	Name: "QueryResult",
	Fields: []surface.Field{
		{Name: "rows", Kind: surface.List, Desc: "the rows, each a dict of column name → value"},
		{Name: "columns", Kind: surface.List, Desc: "the column names, in order"},
		{Name: "row_count", Kind: surface.Int, Desc: "the number of rows"},
		errorField,
	},
}

// ExecResult is what execute returns.
var ExecResult = &surface.Object{
	Name: "ExecResult",
	Fields: []surface.Field{
		{Name: "row_count", Kind: surface.Int, Desc: "the number of rows the statement affected; on an expect_rows mismatch, the count before the rollback"},
		{Name: "command_tag", Kind: surface.String, Desc: "the command tag the server returned, as psql prints it, e.g. \"UPDATE 3\" or \"INSERT 0 1\"; on an expect_rows mismatch, the tag before the rollback; \"\" when the server rejected the statement"},
		errorField,
	},
}

var sqlParams = []surface.Param{
	{Name: "sql", Kind: surface.String, Required: true, Desc: "one statement, with Postgres-native $1, $2, … placeholders"},
	{Name: "params", Kind: surface.List, Desc: "the values of $1, $2, …"},
}

// Type is the SQL surface type.
var Type = surface.Type{
	Name:    "sql",
	Version: "0.1.0",
	Config:  Config{},
	Open:    open,
	Primitives: []surface.Primitive{
		{
			Name:    "query",
			Params:  sqlParams,
			Returns: QueryResult,
			Func:    query,
			Summary: summary,
			Render:  render,
		},
		{
			Name: "execute",
			Params: append(sqlParams[:len(sqlParams):len(sqlParams)], surface.Param{
				Name: "expect_rows", Kind: surface.Int,
				Desc: "how many rows the statement must affect; otherwise it is rolled back and the call fails",
			}),
			Returns: ExecResult,
			Func:    execute,
			Check:   checkWritable,
			Summary: summary,
			Render:  render,
		},
	},
}

type instance struct {
	pool     *pgxpool.Pool
	readOnly bool
}

func open(_ context.Context, b surface.Binding) (surface.Instance, error) {
	cfg := b.Config.(Config)
	pcfg, err := pgxpool.ParseConfig(cfg.DSN)
	if err != nil {
		// pgx's message may quote the DSN, password included.
		return nil, errors.New("dsn is not a valid Postgres connection string")
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), pcfg)
	if err != nil {
		return nil, errors.New("the Postgres connection pool could not be created")
	}
	return &instance{pool: pool, readOnly: cfg.ReadOnly}, nil
}

// Ping runs SELECT 1.
func (i *instance) Ping(ctx context.Context) error {
	var one int
	return i.pool.QueryRow(ctx, "SELECT 1").Scan(&one)
}

func (i *instance) Close() error {
	i.pool.Close()
	return nil
}

// inTx runs fn in a transaction of its own, read-only on a read-only
// binding, and commits it unless fn says to roll back.
func inTx(c *surface.Call, fn func(tx pgx.Tx) (commit bool, err error)) error {
	inst := c.Instance().(*instance)
	ctx := c.Context()
	conn, err := inst.pool.Acquire(ctx)
	if err != nil {
		return surface.Transport(err)
	}
	defer conn.Release()
	opts := pgx.TxOptions{}
	if inst.readOnly {
		opts.AccessMode = pgx.ReadOnly
	}
	c.Record("read_only", inst.readOnly)
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return classify(conn.Conn(), err)
	}
	commit, err := fn(tx)
	if err != nil || !commit {
		_ = tx.Rollback(ctx)
		c.Record("rolled_back", true)
		if err != nil {
			return classify(conn.Conn(), err)
		}
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return classify(conn.Conn(), err)
	}
	return nil
}

// serverError is a statement the server rejected.
type serverError struct{ pg *pgconn.PgError }

func (e *serverError) Error() string { return e.pg.Error() }

// classify sorts an error from a statement: the server rejecting it or a
// broken connection. Anything else is left unclassified.
func classify(conn *pgx.Conn, err error) error {
	var serr *surface.Error
	if errors.As(err, &serr) {
		return err
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return &serverError{pg: pgErr}
	}
	if conn.IsClosed() {
		return surface.Transport(err)
	}
	return err
}

// paramsError sorts an error from sending a described statement: one that
// is neither the server's nor a broken connection's is pgx failing to encode
// a param.
func paramsError(primitive string, conn *pgx.Conn, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) || conn.IsClosed() {
		return err
	}
	return surface.AuthorError("sql.params", fmt.Sprintf("%s: %v", primitive, err),
		"pass params whose types match the placeholders, e.g. a string for a uuid")
}

// describe has the server parse the statement, as the unnamed statement so
// that nothing stays prepared. The extended protocol accepts exactly one
// statement, so a call cannot end its own transaction early with
// "COMMIT; …".
func describe(ctx context.Context, tx pgx.Tx, sqlText string) (*pgconn.StatementDescription, error) {
	return tx.Conn().PgConn().Prepare(ctx, "", sqlText, nil)
}

// protocolResult turns a server error into the protocol failure check=False
// receives as result.error.
func protocolResult(err error, result func(errValue map[string]any) surface.Value) error {
	var se *serverError
	if !errors.As(err, &se) {
		return err
	}
	e := map[string]any{"code": se.pg.Code, "message": se.pg.Message}
	return surface.Protocol(result(e), fmt.Sprintf("server error %s: %s", se.pg.Code, se.pg.Message))
}

func args(c *surface.Call) []any {
	p, _ := c.Arg("params").([]any)
	return p
}

func query(c *surface.Call) (any, error) {
	sqlText := c.Arg("sql").(string)
	var res surface.Value
	err := inTx(c, func(tx pgx.Tx) (bool, error) {
		sd, err := describe(c.Context(), tx, sqlText)
		if err != nil {
			return false, err
		}
		rows, err := tx.Query(c.Context(), sqlText, append([]any{resultFormats(sd)}, args(c)...)...)
		if err != nil {
			return false, paramsError("query", tx.Conn(), err)
		}
		defer rows.Close()
		fields := rows.FieldDescriptions()
		columns := make([]any, len(fields))
		for i, f := range fields {
			columns[i] = f.Name
		}
		out := []any{}
		for rows.Next() {
			if len(out) == RowCap {
				return false, surface.CapExceeded(
					fmt.Sprintf("query: the result is over the %d-row cap", RowCap),
					"select fewer rows, e.g. with LIMIT, a narrower WHERE or an aggregate")
			}
			values, err := rows.Values()
			if err != nil {
				return false, err
			}
			row := make(map[string]any, len(values))
			for i, v := range values {
				row[fields[i].Name] = value(fields[i], v, rows.RawValues()[i])
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		res = QueryResult.New(map[string]any{
			"rows": out, "columns": columns, "row_count": int64(len(out)), "error": nil,
		})
		return true, nil
	})
	if err != nil {
		return nil, protocolResult(err, func(e map[string]any) surface.Value {
			return QueryResult.New(map[string]any{"rows": []any{}, "columns": []any{}, "row_count": int64(0), "error": e})
		})
	}
	return res, nil
}

// checkWritable reports that execute cannot be used on a read-only binding.
func checkWritable(cfg any) error {
	if cfg.(Config).ReadOnly {
		return errors.New("execute writes, but the binding is read_only (the default); set read_only: false on the binding to allow writes")
	}
	return nil
}

func execute(c *surface.Call) (any, error) {
	sqlText := c.Arg("sql").(string)
	want, guarded := c.Arg("expect_rows").(int64)
	var res surface.Value
	err := inTx(c, func(tx pgx.Tx) (bool, error) {
		if _, err := describe(c.Context(), tx, sqlText); err != nil {
			return false, err
		}
		tag, err := tx.Exec(c.Context(), sqlText, args(c)...)
		if err != nil {
			return false, paramsError("execute", tx.Conn(), err)
		}
		n := tag.RowsAffected()
		if guarded && n != want {
			msg := fmt.Sprintf("execute: expected %s, got %d; rolled back", plural(want, "row"), n)
			return false, surface.Protocol(ExecResult.New(map[string]any{
				"row_count":   n,
				"command_tag": tag.String(),
				"error":       map[string]any{"code": "expect_rows", "message": msg},
			}), msg)
		}
		res = ExecResult.New(map[string]any{"row_count": n, "command_tag": tag.String(), "error": nil})
		return true, nil
	})
	if err != nil {
		return nil, protocolResult(err, func(e map[string]any) surface.Value {
			return ExecResult.New(map[string]any{"row_count": int64(0), "command_tag": "", "error": e})
		})
	}
	return res, nil
}

// plural gives n and noun, e.g. "1 row" or "2 rows".
func plural(n int64, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// mapped are the types whose values pgx decodes into the documented
// mapping. Every other type is fetched in text format and given as the
// server's text form.
var mapped = map[uint32]bool{}

func init() {
	for _, oid := range []uint32{
		pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.OIDOID,
		pgtype.Float4OID, pgtype.Float8OID, pgtype.BoolOID,
		pgtype.TextOID, pgtype.VarcharOID, pgtype.BPCharOID, pgtype.NameOID,
		pgtype.NumericOID, pgtype.UUIDOID, pgtype.JSONOID, pgtype.JSONBOID,
		pgtype.TimestampOID, pgtype.TimestamptzOID, pgtype.DateOID, pgtype.ByteaOID,
		pgtype.Int2ArrayOID, pgtype.Int4ArrayOID, pgtype.Int8ArrayOID,
		pgtype.Float4ArrayOID, pgtype.Float8ArrayOID, pgtype.BoolArrayOID,
		pgtype.TextArrayOID, pgtype.VarcharArrayOID, pgtype.BPCharArrayOID, pgtype.NameArrayOID,
		pgtype.NumericArrayOID, pgtype.UUIDArrayOID, pgtype.JSONArrayOID, pgtype.JSONBArrayOID,
		pgtype.TimestampArrayOID, pgtype.TimestamptzArrayOID, pgtype.DateArrayOID, pgtype.ByteaArrayOID,
	} {
		mapped[oid] = true
	}
}

// resultFormats asks for binary results for mapped types and text for the
// rest.
func resultFormats(sd *pgconn.StatementDescription) pgx.QueryResultFormats {
	formats := make(pgx.QueryResultFormats, len(sd.Fields))
	for i, f := range sd.Fields {
		formats[i] = pgtype.BinaryFormatCode
		if !mapped[f.DataTypeOID] {
			formats[i] = pgtype.TextFormatCode
		}
	}
	return formats
}

// value maps a column value to a surface value: numeric and uuid as
// strings, json and jsonb parsed, timestamps and dates as time.Time, bytea
// as bytes, arrays as lists and anything unknown as its text form.
func value(field pgconn.FieldDescription, v any, raw []byte) any {
	if v == nil {
		return nil
	}
	if !mapped[field.DataTypeOID] {
		return string(raw)
	}
	switch field.DataTypeOID {
	case pgtype.JSONOID, pgtype.JSONBOID:
		if field.Format == pgtype.BinaryFormatCode && field.DataTypeOID == pgtype.JSONBOID && len(raw) > 0 && raw[0] == 1 {
			raw = raw[1:] // the jsonb version byte
		}
		return parseJSON(raw, v)
	}
	return normalize(v)
}

func normalize(v any) any {
	switch v := v.(type) {
	case nil, string, bool, int64, float64, []byte, time.Time:
		return v
	case int16:
		return int64(v)
	case int32:
		return int64(v)
	case uint32:
		return int64(v)
	case float32:
		return float64(v)
	case [16]byte:
		return pgtype.UUID{Bytes: v, Valid: true}.String()
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = normalize(x)
		}
		return out
	case map[string]any: // an element of a json[] or jsonb[] array
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = normalize(x)
		}
		return out
	case driver.Valuer: // pgtype.Numeric gives its text
		if dv, err := v.Value(); err == nil {
			if s, ok := dv.(string); ok {
				return s
			}
			if dv != nil {
				return normalize(dv)
			}
		}
	}
	return fmt.Sprint(v)
}

// parseJSON decodes a json or jsonb column so that integral numbers become
// ints. If raw cannot be decoded it falls back to pgx's decoded value.
func parseJSON(raw []byte, decoded any) any {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return normalize(decoded)
	}
	return fromJSON(v)
}

func fromJSON(v any) any {
	switch v := v.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	case []any:
		for i := range v {
			v[i] = fromJSON(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = fromJSON(v[k])
		}
	}
	return v
}

// summary gives the report line of a call: the statement's first line and
// how many rows it returned or affected.
func summary(args map[string]any, result any) string {
	s, _ := args["sql"].(string)
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	if v, ok := result.(surface.Value); ok {
		s += fmt.Sprintf(" → %v rows", v.Fields["row_count"])
	}
	return s
}
