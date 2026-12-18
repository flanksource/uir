package sql

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
)

// StatementResult is one statement of a script: the 1-based line of the
// definition it starts on, its text (comments blanked, trailing blanks
// trimmed), its structured analysis and the facts of that
// extraction — or, with neither, the *AccessError saying why it could not be
// read. A statement that touches no data — a label, a cursor move, a bare
// RETURN — has empty facts and a Analysis whose inline function is empty.
type StatementResult struct {
	Line     int
	Text     string
	Analysis *analysis.Statement
	Facts    SQLFacts
	Err      error
}

// scriptDialect is the one dialect ExtractScript splits: T-SQL needs no
// separator between statements, so the split reads its control flow.
const scriptDialect = "tsql"

// scriptDefaultSchema is scriptDialect's default schema, resolved once.
var scriptDefaultSchema = func() string {
	schema, err := DefaultSchema(scriptDialect)
	if err != nil {
		panic(fmt.Sprintf("sql: the script dialect %s has no default schema: %v", scriptDialect, err))
	}
	return schema
}()

// ExtractScript reads a script — a stored procedure's or function's
// definition, or a batch — statement by statement and leniently: the body
// after a CREATE/ALTER PROCEDURE or FUNCTION header is cut at its control flow
// (semicolons, GO, BEGIN/END, TRY/CATCH, ELSE, session SET options) and each
// block at the lines a statement may start on, so every statement keeps the
// line it starts on. A statement that does not parse is returned with its
// *AccessError and the others are still read; a blank body is one ClassEmpty
// statement. Each statement's facts carry the fields WithEAV names.
//
// The script is T-SQL as stored, so no placeholder is read into its
// brackets: WithPlaceholder is refused. That, an invalid option and any
// dialect but T-SQL are configuration errors, returned with no statement.
func ExtractScript(definition, dialect string, opts ...Option) ([]StatementResult, error) {
	if d := analysis.NormalizeDialect(dialect); d != scriptDialect {
		return nil, fmt.Errorf("ExtractScript: dialect %q (%s): only T-SQL scripts are split into statements", dialect, d)
	}
	o, err := newOptions(opts)
	if err != nil {
		return nil, err
	}
	if err := o.withoutPlaceholder("ExtractScript"); err != nil {
		return nil, err
	}
	text := blankNonBreakingSpaces(BlankComments(definition))
	start := procedureBodyStart(text)
	s := splitter{text: text}
	var results []StatementResult
	for _, block := range splitBlocks(text, start) {
		results = append(results, s.blockStatements(block)...)
	}
	if len(results) == 0 {
		return []StatementResult{{Line: statementLine(text, start), Err: &AccessError{Class: ClassEmpty}}}, nil
	}
	for i := range results {
		o.addFields(results[i].Facts.Tables)
	}
	return results, nil
}

// procedureHeader is a CREATE/ALTER PROCEDURE or FUNCTION header up to the AS
// its body follows. A parameter written `@p AS int` ends it early; the body is
// then cut short and reported unparsed, never guessed at.
var procedureHeader = regexp.MustCompile(`(?is)\A\s*(?:CREATE|ALTER)\s+(?:OR\s+ALTER\s+)?(?:PROC|PROCEDURE|FUNCTION)\b.*?\bAS\b`)

// executeAsOpen is the EXECUTE of a header's `WITH EXECUTE AS <principal>`,
// ending where its AS starts; executeAsPrincipal is the principal after that
// AS, and the AS the body follows.
var (
	executeAsOpen      = regexp.MustCompile(`(?is)\bEXEC(?:UTE)?\s+\z`)
	executeAsPrincipal = regexp.MustCompile(`(?is)\A\s*(?:N?'[^']*'|\w+)(?:\s*,\s*\w+)*\s+AS\b`)
)

// procedureBodyStart is the offset a definition's body starts at: after its
// header, an `EXECUTE AS` option not taken for the AS that ends it. A
// definition with no header is all body.
func procedureBodyStart(text string) int {
	header := procedureHeader.FindStringIndex(text)
	if header == nil {
		return 0
	}
	start := header[1]
	if executeAsOpen.MatchString(text[:start-len("AS")]) {
		if principal := executeAsPrincipal.FindStringIndex(text[start:]); principal != nil {
			start += principal[1]
		}
	}
	return start
}

// nonBreakingSpace is U+00A0 in UTF-8: two bytes T-SQL reads as whitespace,
// which scripts pasted from a document indent with.
const nonBreakingSpace = "\u00a0"

// blankNonBreakingSpaces replaces every non-breaking space outside a string
// literal with two spaces, so offsets and lines are kept and the split and the
// parser, which only know ASCII whitespace, read it as T-SQL does.
func blankNonBreakingSpaces(sql string) string {
	if !strings.Contains(sql, nonBreakingSpace) {
		return sql
	}
	out := []byte(sql)
	inString := false
	for i := 0; i < len(out); i++ {
		switch {
		case out[i] == '\'':
			inString = !inString
		case !inString && strings.HasPrefix(sql[i:], nonBreakingSpace):
			out[i], out[i+1] = ' ', ' '
			i++
		}
	}
	return string(out)
}

// BlankComments replaces every comment outside a string literal with spaces,
// keeping its newlines, so offsets and lines in the result are those of sql.
func BlankComments(sql string) string {
	out := []byte(sql)
	inString := false
	for i := 0; i < len(out); i++ {
		if out[i] == '\'' {
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		end := commentEnd(sql, i)
		for j := i; j < end; j++ {
			if out[j] != '\n' {
				out[j] = ' '
			}
		}
		if end > i {
			i = end - 1
		}
	}
	return string(out)
}

// statementLine is the 1-based line of the first non-blank character at or
// after offset.
func statementLine(text string, offset int) int {
	for offset < len(text) && isSpace(text[offset]) {
		offset++
	}
	return strings.Count(text[:offset], "\n") + 1
}

// splitter reads the blocks of one comment-blanked script.
type splitter struct {
	text string
}

// parsed is one statement's extraction and the facts it projects to.
type parsed struct {
	statement *analysis.Statement
	facts     SQLFacts
}

// statementEntry is one memoised statement parse: its extraction, or the
// *AccessError saying why there is none.
type statementEntry struct {
	parsed parsed
	err    error
}

// statementMemo memoises statement parses by the text handed to the parser,
// up to memoCapacity of them: routine bodies repeat statements, and the
// shortest-run search parses many texts more than once.
var statementMemo = newMemo[statementEntry](memoCapacity)

// statementAnalysis extracts one statement as rewritten for the parser, accepting
// it only when its facts project, and hands out a copy of the memoised parse.
// Every error is an *AccessError.
func (s splitter) statementAnalysis(statement string) (parsed, error) {
	if strings.TrimSpace(statement) == "" {
		return parsed{}, &AccessError{Class: ClassEmpty}
	}
	entry, ok := statementMemo.get(statement)
	if !ok {
		entry = parseStatement(statement)
		statementMemo.put(statement, entry)
	}
	if entry.err != nil {
		return parsed{}, copyError(entry.err)
	}
	return parsed{statement: entry.parsed.statement.Clone(), facts: entry.parsed.facts.clone(nil)}, nil
}

func parseStatement(statement string) statementEntry {
	u, err := analysis.Parse(statement, scriptDialect, nil)
	if err != nil {
		return statementEntry{err: classifyError(err)}
	}
	facts, err := project(u, scriptDefaultSchema)
	if err != nil {
		return statementEntry{err: err}
	}
	return statementEntry{parsed: parsed{statement: u, facts: facts}}
}

// dataFree is the extraction of a statement that touches no data: an empty analysis.
func dataFree() parsed {
	return parsed{statement: &analysis.Statement{}}
}
