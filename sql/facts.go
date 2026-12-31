package sql

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
)

// Classes of SQL whose data access cannot be extracted, besides the
// "unsupported: <node>" class UnsupportedSQLError names.
const (
	// ClassPlaceholderIdentifier is a template placeholder standing for a
	// table, a procedure or a qualifier: what the body touches is decided at
	// run time.
	ClassPlaceholderIdentifier = "placeholder identifier"
	ClassEmpty                 = "empty query"
	ClassParse                 = "parse error"
)

// SQLFacts is the data access of one SQL body: the typed, flat view of the
// access events emitted by SQLGlot.
type SQLFacts struct {
	Calls  []ProcedureCall
	Result *QueryResult
	// Tables holds one entry per table and access mode, in the order the body
	// first touches them.
	Tables []TableAccess
	// Procedures are the stored procedures the body EXECs.
	Procedures []string
	// Functions are the user-defined functions the body calls: scalar ones in
	// an expression (dbo.fnX(…)) and table-valued ones it reads FROM, plus the
	// state-dependent builtins mapped by sqlglot.LookupBuiltin. Pure and
	// unmapped builtins are omitted. A qualified user function whose bare name
	// matches a mapped builtin keeps its schema to distinguish them.
	Functions []string
	// UnknownColumns are the unqualified columns no table in reach holds, by
	// WithColumns; without it there are none. A column several tables hold, or a
	// source WithColumns does not describe may hold, is not among them.
	UnknownColumns []UnknownColumn
	// Placeholders are the template placeholders (WithPlaceholder) the body is
	// written with, each once, in order of appearance.
	Placeholders []string
}

// UnknownColumn is one column read by a name no table holds, and the tables
// looked in, innermost query first, named as TableAccess names them.
type UnknownColumn struct {
	Name   string
	Tables []string
}

// TableAccess is one table a SQL body reads or writes. Name drops the
// dialect's default schema (dbo.AsPolicy is AsPolicy on SQL Server) and keeps
// any other (audit.AsPlanLog).
type TableAccess struct {
	Name    string
	Mode    string
	Columns []ColumnAccess
	// Filters are the literals the body compares a column of this table with
	// in a WHERE or JOIN ON (`=`, or each value of an `IN`), by the column as
	// written; nil when there are none. A literal holding a placeholder (a
	// quoted one is normalised to '?') is a run-time value and is left out.
	Filters map[string][]string
	// Parameters are the parameters the body compares a column of this table
	// with, under the conditions that give Filters, in the order found; nil
	// when there are none. A placeholder's bind variable (WithPlaceholder) is
	// named by the placeholder.
	Parameters []ParameterAccess
	// Fields are the entity fields an EAV table (WithEAV) is accessed by: one
	// per literal value of its key column, in FilterValues order.
	Fields []FieldAccess
}

// ParameterAccess is one column compared with a value bound at run time:
// Parameter is the parameter as written (@p3, or ? for a positional one) or
// the placeholder's name, Op ParameterOpEq for an `=`, ParameterOpIn for
// each parameter of an `IN` and ParameterOpNotIn for each of a `NOT IN`.
type ParameterAccess struct {
	Column    string
	Parameter string
	Op        string
}

// ColumnAccess is one column of a table, read or written. A read column of a
// written table (an UPDATE's WHERE) carries its own mode.
type ColumnAccess struct {
	Name string
	Mode string
}

// FieldAccess is one field of an entity an EAV table row holds: the
// configured Entity and the literal key the row is looked up by.
type FieldAccess struct {
	Entity string
	Name   string
}

// FilterValues are the literals column is filtered by, matched ignoring case
// (SQL names are case-insensitive): spellings in sorted order, each value once.
func (t TableAccess) FilterValues(column string) []string {
	var values []string
	for _, written := range slices.Sorted(maps.Keys(t.Filters)) {
		if !strings.EqualFold(written, column) {
			continue
		}
		for _, value := range t.Filters[written] {
			if !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
	}
	return values
}

// AccessError says why the data access of a SQL body could not be extracted.
// Class is short and stable enough to name a graph node; Detail is the
// underlying message, and Unwrap the underlying error when there is one.
type AccessError struct {
	UnsupportedNode string
	Class           string
	Detail          string
	cause           error
}

func (e *AccessError) Error() string {
	if e.Detail == "" {
		return "sql access: " + e.Class
	}
	return fmt.Sprintf("sql access: %s: %s", e.Class, e.Detail)
}

func (e *AccessError) Unwrap() error { return e.cause }

// classifyError is err as an *AccessError.
// An UnsupportedSQLError keeps its class. SQL that parsed and sqlglot cannot
// write back is unsupported too: it may call a function the server has, or one it
// does not, which only the server can say. Anything else is a parse error.
func classifyError(err error) error {
	if accessErr := (*AccessError)(nil); errors.As(err, &accessErr) {
		return err
	}
	var unsupported *analysis.UnsupportedSQLError
	if errors.As(err, &unsupported) && unsupported.Class != "Create" {
		return &AccessError{UnsupportedNode: unsupported.Class, Class: "unsupported: " + unsupported.Class, Detail: err.Error(), cause: err}
	}
	if unwritable := (*sqlglot.GenerateError)(nil); errors.As(err, &unwritable) {
		return &AccessError{Class: "unsupported: " + unwritable.What, Detail: err.Error(), cause: err}
	}
	return &AccessError{Class: ClassParse, Detail: err.Error(), cause: err}
}

// copyError is a memoised *AccessError as a copy a caller may change; err is
// always one, since only extraction errors are memoised.
func copyError(err error) error {
	accessErr, ok := err.(*AccessError)
	if !ok {
		panic(fmt.Sprintf("sql: memoised a %T, not an *AccessError: %v", err, err))
	}
	clone := *accessErr
	return &clone
}

// defaultSchemas are the schemas a name resolves in when it names none, by
// sqlglot dialect.
var defaultSchemas = map[string]string{"tsql": "dbo", "postgres": "public"}

// DefaultSchema is the schema a name of dialect resolves in when it names
// none: dbo on SQL Server, public on PostgreSQL. Any other dialect has none
// known, which is an error.
func DefaultSchema(dialect string) (string, error) {
	schema, ok := defaultSchemas[analysis.NormalizeDialect(dialect)]
	if !ok {
		return "", fmt.Errorf("dialect %q has no known default schema; known: %s",
			dialect, strings.Join(slices.Sorted(maps.Keys(defaultSchemas)), ", "))
	}
	return schema, nil
}

// ObjectName is the canonical name of a table, procedure or function, as
// SQLFacts names it: defaultSchema (DefaultSchema) is dropped when no catalog
// qualifies it, any other schema is kept.
func ObjectName(defaultSchema, catalog, schema, name string) string {
	if catalog == "" && strings.EqualFold(schema, defaultSchema) {
		schema = ""
	}
	parts := make([]string, 0, 3)
	for _, part := range []string{catalog, schema, name} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, ".")
}

// Facts interprets structured SQLGlot analysis without reparsing SQL.
func Facts(u *analysis.Statement, dialect string, opts ...Option) (SQLFacts, error) {
	o, err := newOptions(opts)
	if err != nil {
		return SQLFacts{}, err
	}
	if err := o.withoutPlaceholder("Facts"); err != nil {
		return SQLFacts{}, err
	}
	def, err := DefaultSchema(dialect)
	if err != nil {
		return SQLFacts{}, err
	}
	facts, err := project(u, def)
	if err != nil {
		return SQLFacts{}, err
	}
	o.addFields(facts.Tables)
	return facts, nil
}

// addFields fills the Fields of every configured EAV table.
func (o options) addFields(tables []TableAccess) {
	for i, table := range tables {
		eav, ok := o.eavTable(table.Name)
		if !ok {
			continue
		}
		for _, value := range table.FilterValues(eav.KeyColumn) {
			tables[i].Fields = append(tables[i].Fields, FieldAccess{Entity: eav.Entity, Name: value})
		}
	}
}

const (
	ModeRead         = analysis.ModeRead
	ModeWrite        = analysis.ModeWrite
	ParameterOpEq    = analysis.ParameterOpEq
	ParameterOpIn    = analysis.ParameterOpIn
	ParameterOpNotIn = analysis.ParameterOpNotIn
)

type QueryResult struct {
	Table    string
	Column   string
	Function string
	Calls    []string
	Simple   bool
	Limit    int
	NonBlank bool
}

func queryResult(r *analysis.Result) *QueryResult {
	if r == nil || len(r.Projections) != 1 {
		return nil
	}
	p := r.Projections[0]
	if p.Column == "" && p.Function == "" {
		return nil
	}
	result := &QueryResult{Table: p.Table, Column: p.Column, Function: p.Function, Calls: projectedCalls(p.Calls), Limit: r.Limit, Simple: !r.Complex && p.Table != "" && p.Column != "" && p.Column != "*"}
	for _, predicate := range r.Predicates {
		if predicate.NonBlank {
			if strings.EqualFold(predicate.Column, p.Column) {
				result.NonBlank = true
			} else {
				result.Simple = false
			}
		}
	}
	return result
}

func projectedCalls(calls []analysis.Projection) []string {
	var result []string
	for _, c := range calls {
		result = append(result, c.Function+"("+strings.Join(projectedCalls(c.Calls), ", ")+")")
	}
	return result
}

func project(u *analysis.Statement, defaultSchema string) (SQLFacts, error) {
	if u == nil {
		return SQLFacts{}, &AccessError{Class: ClassParse, Detail: "missing statement"}
	}
	facts := SQLFacts{Result: queryResult(u.Result)}
	for _, event := range u.Events {
		ref := event.Ref
		name := ObjectName(defaultSchema, ref.Module, ref.Package, ref.Type)
		switch event.Mode {
		case analysis.Procedure:
			call := ProcedureCall{Name: name}
			for _, arg := range event.Arguments {
				value, err := procedureArgument(arg)
				if err != nil {
					return SQLFacts{}, err
				}
				call.Arguments = append(call.Arguments, value)
			}
			facts.Calls = append(facts.Calls, call)
			facts.Procedures = appendOnce(facts.Procedures, name)
		case analysis.Function:
			if _, builtin := sqlglot.LookupBuiltin(name, "tsql"); builtin && defaultSchema == "dbo" && ref.Package != "" {
				name = ObjectName("", ref.Module, ref.Package, ref.Type)
			}
			facts.Functions = appendOnce(facts.Functions, name)
		case ModeRead, ModeWrite:
			if err := facts.record(event, name); err != nil {
				return SQLFacts{}, err
			}
		default:
			return SQLFacts{}, &AccessError{Class: ClassParse, Detail: "unknown access " + event.Mode}
		}
	}
	for _, column := range u.Unknown {
		unknown := UnknownColumn{Name: column.Column}
		for _, table := range column.Tables {
			unknown.Tables = append(unknown.Tables, ObjectName(defaultSchema, table.Module, table.Package, table.Type))
		}
		facts.UnknownColumns = append(facts.UnknownColumns, unknown)
	}
	return facts, nil
}
func appendOnce(names []string, name string) []string {
	if slices.Contains(names, name) {
		return names
	}
	return append(names, name)
}

func (f *SQLFacts) record(event *analysis.Event, table string) error {
	ref, mode := event.Ref, event.Mode
	switch ref.NodeType {
	case "table":
		t := TableAccess{Name: table, Mode: mode}
		for _, arg := range event.Filters {
			if arg.Name == nil || arg.Literal == nil || arg.Literal.Value == nil {
				return &AccessError{Class: ClassParse, Detail: "invalid filter on " + table}
			}
			if strings.Contains(*arg.Literal.Value, "?") {
				continue
			}
			if t.Filters == nil {
				t.Filters = map[string][]string{}
			}
			t.Filters[*arg.Name] = append(t.Filters[*arg.Name], *arg.Literal.Value)
		}
		for _, param := range event.Parameters {
			t.Parameters = append(t.Parameters, ParameterAccess(param))
		}
		f.Tables = append(f.Tables, t)
		return nil
	case "column":
		tables := f.Tables
		// SQL names are case-insensitive: a column qualified as ASPOLICY.X
		// belongs to the AsPolicy the FROM names.
		i := slices.IndexFunc(tables, func(t TableAccess) bool { return strings.EqualFold(t.Name, table) && t.Mode == mode })
		if i < 0 {
			i = slices.IndexFunc(tables, func(t TableAccess) bool { return strings.EqualFold(t.Name, table) })
		}
		if i < 0 {
			return &AccessError{Class: ClassParse, Detail: fmt.Sprintf("column %s.%s of a table the query does not access", table, ref.Field)}
		}
		tables[i].Columns = append(tables[i].Columns, ColumnAccess{Name: ref.Field, Mode: mode})
		return nil
	}
	return &AccessError{Class: ClassParse, Detail: fmt.Sprintf("record %s of node type %q", table, ref.NodeType)}
}

func (f SQLFacts) clone(variables map[string]string) SQLFacts {
	out := SQLFacts{Calls: cloneCalls(f.Calls, variables), Procedures: slices.Clone(f.Procedures), Functions: slices.Clone(f.Functions), Placeholders: slices.Clone(f.Placeholders)}
	if f.Result != nil {
		out.Result = new(*f.Result)
		out.Result.Calls = slices.Clone(f.Result.Calls)
	}
	for _, column := range f.UnknownColumns {
		column.Tables = slices.Clone(column.Tables)
		out.UnknownColumns = append(out.UnknownColumns, column)
	}
	for _, table := range f.Tables {
		table.Columns = slices.Clone(table.Columns)
		table.Parameters = slices.Clone(table.Parameters)
		table.Fields = slices.Clone(table.Fields)
		if table.Filters != nil {
			filters := make(map[string][]string, len(table.Filters))
			for column, values := range table.Filters {
				filters[column] = slices.Clone(values)
			}
			table.Filters = filters
		}
		out.Tables = append(out.Tables, table)
	}
	return out
}
