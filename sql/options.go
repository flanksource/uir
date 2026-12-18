package sql

import (
	"fmt"
	"regexp"
	"strings"
)

// EAVTable is an entity–attribute–value table: one row per field of an
// entity, keyed by the field's name in KeyColumn. A read or write of Table
// filtered by a literal key is an access of the field Entity.<key>.
type EAVTable struct {
	Table     string
	KeyColumn string
	Entity    string
}

// Option configures ExtractFacts, Facts and ExtractScript. WithPlaceholder
// rewrites text before it is parsed, so only ExtractFacts takes it; Facts and
// ExtractScript refuse it.
type Option func(*options)

type options struct {
	placeholder        *regexp.Regexp
	quotedAsParameters bool
	eav                []EAVTable
	columns            Columns
}

// Columns describes the tables a statement may read, so an unqualified
// column of a query with several sources is attributed to the one that holds
// it, as the database binds it, instead of being left unresolved.
type Columns interface {
	// Key identifies the description in the facts memo: two Columns with one
	// key must answer alike.
	Key() string
	// Holds reports whether the table holds the column, both as written;
	// known is false for a table it does not describe.
	Holds(catalog, schema, table, column string) (holds, known bool)
}

// WithColumns resolves unqualified columns through columns (see Columns). A
// column several sources hold, or one a source columns does not describe
// might hold, stays unresolved. ExtractScript refuses it.
func WithColumns(columns Columns) Option {
	return func(o *options) { o.columns = columns }
}

// WithPlaceholder reads every match of placeholder as a template placeholder:
// a value bound at run time. Inside a string literal it becomes '?' (but see
// WithQuotedPlaceholdersAsParameters), elsewhere
// a bind variable @pN, so the text parses; one standing where an identifier
// belongs is refused with ClassPlaceholderIdentifier. Its name — the first
// group, or the whole match when the expression has none, trimmed — is
// reported in SQLFacts.Placeholders. A match inside a comment, or one whose
// name is blank, is not a placeholder. An expression that matches empty text
// is refused: it would name a placeholder between every two characters.
func WithPlaceholder(placeholder *regexp.Regexp) Option {
	return func(o *options) { o.placeholder = placeholder }
}

// WithQuotedPlaceholdersAsParameters reads a placeholder that is the whole of a
// string literal ('[X]') as its binder does: the quotes stripped and X bound
// as a parameter, so the literal, quotes included, becomes the bind variable
// the bare placeholder would, and is reported in TableAccess.Parameters. A
// placeholder inside a longer literal ('%[X]%') still becomes '?'. It needs
// WithPlaceholder to find the placeholders by.
func WithQuotedPlaceholdersAsParameters() Option {
	return func(o *options) { o.quotedAsParameters = true }
}

// WithEAV names the EAV tables whose literal key filters are reported as
// field accesses (TableAccess.Fields).
func WithEAV(tables ...EAVTable) Option {
	return func(o *options) { o.eav = append(o.eav, tables...) }
}

func newOptions(opts []Option) (options, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	for _, table := range o.eav {
		if strings.TrimSpace(table.Table) == "" || strings.TrimSpace(table.KeyColumn) == "" || strings.TrimSpace(table.Entity) == "" {
			return options{}, fmt.Errorf("EAV table %q: Table, KeyColumn and Entity are all required, got %+v", table.Table, table)
		}
	}
	if o.placeholder != nil && o.placeholder.MatchString("") {
		return options{}, fmt.Errorf("placeholder expression %q matches empty text", o.placeholder)
	}
	if o.quotedAsParameters && o.placeholder == nil {
		return options{}, fmt.Errorf("WithQuotedPlaceholdersAsParameters needs WithPlaceholder to find the placeholders by")
	}
	if o.columns != nil && o.columns.Key() == "" {
		return options{}, fmt.Errorf("WithColumns: the Columns key is empty, so its facts could not be told apart from another description's in the memo")
	}
	return o, nil
}

// withoutPlaceholder refuses a placeholder expression given to caller, which
// reads no template text. WithQuotedPlaceholdersAsParameters is refused with
// it, since newOptions refuses that option alone.
func (o options) withoutPlaceholder(caller string) error {
	if o.placeholder != nil {
		return fmt.Errorf("%s reads no template text: WithPlaceholder(%q) applies only to ExtractFacts", caller, o.placeholder)
	}
	if o.columns != nil {
		return fmt.Errorf("%s: WithColumns applies only to ExtractFacts", caller)
	}
	return nil
}

// eavTable is the configured EAV table name names, matched ignoring case.
func (o options) eavTable(name string) (EAVTable, bool) {
	for _, table := range o.eav {
		if strings.EqualFold(table.Table, name) {
			return table, true
		}
	}
	return EAVTable{}, false
}
