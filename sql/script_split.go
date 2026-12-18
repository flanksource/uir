package sql

import (
	"regexp"
	"slices"
	"strings"
)

// sessionOption is a SET of session options (SET NOCOUNT ON, SET ANSI_WARNINGS,
// ARITHABORT OFF): a statement that touches no data.
var sessionOption = regexp.MustCompile(`(?is)\ASET\s+[A-Z_]+(?:\s*,\s*[A-Z_]+)*\s+(?:ON|OFF)\b`)

// statementKeywords are the words a T-SQL statement starts with.
var statementKeywords = []string{
	"SELECT", "INSERT", "UPDATE", "DELETE", "MERGE", "EXEC", "EXECUTE", "DECLARE", "SET", "IF", "WHILE",
	"RETURN", "PRINT", "RAISERROR", "THROW", "TRUNCATE", "WITH", "GOTO", "BREAK", "CONTINUE", "OPEN",
	"FETCH", "CLOSE", "DEALLOCATE", "WAITFOR", "REVERT", "CREATE", "ALTER", "DROP",
}

// sqlLabel is a GOTO target, `name:`; `::` is a scope qualifier, not a label.
const sqlLabel = `[A-Z_][A-Z0-9_]*:(?:[^:]|$)`

// statementLineStart is a line opening with a word a T-SQL statement starts
// with, or with a label: where a block holding statements with no semicolon
// between them may be cut.
var statementLineStart = regexp.MustCompile(`(?im)^[ \t]*(?:(?:` + strings.Join(statementKeywords, "|") + `)\b|` + sqlLabel + `)`)

// scanner cuts a script body into the blocks its control flow separates:
// semicolons, GO lines (each batch past its CREATE header), BEGIN/END (with
// TRY, CATCH or TRAN), COMMIT, ROLLBACK, ELSE and session SET options. Only
// words outside quotes and parentheses count, and an END closing a CASE stays
// in its statement.
type scanner struct {
	text   string
	from   int
	cases  int
	chunks [][2]int
}

func splitBlocks(text string, start int) [][2]int {
	s := &scanner{text: text, from: start}
	depth := 0
	var quote byte
	for i := start; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0:
			if (quote == '[' && c == ']') || (quote != '[' && c == quote) {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '[':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ';' && depth == 0:
			s.cut(i, i+1)
		case depth == 0 && wordStartsAt(text, i):
			i = s.word(i) - 1
		}
	}
	s.cut(len(text), len(text))
	return s.chunks
}

// word reads the word at i, cutting the block when it is a separator, and
// returns the offset scanning resumes at.
func (s *scanner) word(i int) int {
	end := wordEnd(s.text, i)
	switch strings.ToUpper(s.text[i:end]) {
	case "CASE":
		s.cases++
	case "END":
		if s.cases > 0 {
			s.cases--
			return end
		}
		return s.cut(i, s.optionalWord(end, "TRY", "CATCH"))
	case "BEGIN":
		return s.cut(i, s.transaction(end, "TRY", "CATCH", "TRAN", "TRANSACTION"))
	case "COMMIT", "ROLLBACK":
		return s.cut(i, s.transaction(end, "TRAN", "TRANSACTION", "WORK"))
	case "ELSE":
		if s.cases == 0 {
			return s.cut(i, end)
		}
	case "GO":
		// GO ends a batch, and the next batch may open with a CREATE header
		// of its own.
		if strings.TrimSpace(lineAround(s.text, i)) == "GO" {
			return s.cut(i, end+procedureBodyStart(s.text[end:]))
		}
	case "SET":
		if option := sessionOption.FindStringIndex(s.text[i:]); option != nil {
			return s.cut(i, i+option[1])
		}
	}
	return end
}

// cut closes the block before at, from its first non-blank byte and unless it
// is blank, and starts the next one at resume.
func (s *scanner) cut(at, resume int) int {
	from := s.from
	for from < at && isSpace(s.text[from]) {
		from++
	}
	if from < at {
		s.chunks = append(s.chunks, [2]int{from, at})
	}
	s.from = resume
	return resume
}

// optionalWord is the end of the word after offset when it is one of words,
// otherwise offset.
func (s *scanner) optionalWord(offset int, words ...string) int {
	next := offset
	for next < len(s.text) && isSpace(s.text[next]) {
		next++
	}
	if next == len(s.text) || !wordStartsAt(s.text, next) {
		return offset
	}
	end := wordEnd(s.text, next)
	for _, word := range words {
		if strings.EqualFold(s.text[next:end], word) {
			return end
		}
	}
	return offset
}

// transaction is the end of the optional word after offset (optionalWord) and,
// when that word is TRAN or TRANSACTION, of the transaction's name: a word or
// @variable on the same line that opens no statement.
func (s *scanner) transaction(offset int, words ...string) int {
	next := s.optionalWord(offset, words...)
	if word := strings.ToUpper(strings.TrimSpace(s.text[offset:next])); word != "TRAN" && word != "TRANSACTION" {
		return next
	}
	name := next
	for name < len(s.text) && (s.text[name] == ' ' || s.text[name] == '\t') {
		name++
	}
	end := wordEnd(s.text, name)
	if name == next || end == name || slices.Contains(statementKeywords, strings.ToUpper(s.text[name:end])) {
		return next
	}
	return end
}

// blockStatements reads one block as the statements it holds. T-SQL needs no
// semicolon between statements, so the block is cut at every line a statement
// may start with, and each statement is read as the shortest run of pieces that
// parses: an INSERT whose SELECT opens a line, or an UPDATE whose SET does,
// joins the piece after it. A piece that parses in no run is returned with its
// error, and reading resumes at the next piece.
func (s splitter) blockStatements(block [2]int) []StatementResult {
	starts := []int{block[0]}
	for _, line := range statementLineStart.FindAllStringIndex(s.text[block[0]:block[1]], -1) {
		if at := block[0] + line[0]; at > block[0] {
			starts = append(starts, at)
		}
	}
	ends := append(slices.Clone(starts[1:]), block[1])
	var results []StatementResult
	for k := 0; k < len(starts); {
		m, read, err := s.shortestParsingRun(starts[k], ends[k:])
		results = append(results, StatementResult{
			Line: statementLine(s.text, starts[k]), Text: strings.TrimRight(s.text[starts[k]:ends[k+m]], " \t\r\n"),
			Analysis: read.statement, Facts: read.facts, Err: err,
		})
		k += m + 1
	}
	return results
}

// shortestParsingRun reads the text from start to the nearest of ends it
// parses to, returning which end that was; when it parses to none, the first
// piece's error.
func (s splitter) shortestParsingRun(start int, ends []int) (int, parsed, error) {
	first, firstErr := s.statementAccess(s.text[start:ends[0]])
	if firstErr == nil {
		return 0, first, nil
	}
	for m := 1; m < len(ends); m++ {
		if read, err := s.statementAccess(s.text[start:ends[m]]); err == nil {
			return m, read, nil
		}
	}
	return 0, parsed{}, firstErr
}

// statementAccess reads one statement of a script. A data-free statement reads
// nothing; an IF or WHILE is read for its condition, a RETURN for what it
// returns, a PRINT, RAISERROR or THROW for its arguments, and a cursor's
// declaration for its query.
func (s splitter) statementAccess(statement string) (parsed, error) {
	if dataFreeStatement.MatchString(statement) {
		return dataFree(), nil
	}
	if keyword := conditionStatement.FindStringIndex(statement); keyword != nil {
		condition := statement[keyword[1]:]
		if jump := conditionJump.FindStringIndex(condition); jump != nil {
			condition = condition[:jump[0]]
		}
		return s.statementAnalysis("SELECT 1 WHERE " + condition)
	}
	if keyword := returnStatement.FindStringIndex(statement); keyword != nil {
		return s.returnedAccess(statement[keyword[1]:])
	}
	if m := messageStatement.FindStringSubmatch(statement); m != nil {
		return s.statementAnalysis("SELECT " + m[1] + m[2] + m[3])
	}
	if m := cursorDeclaration.FindStringSubmatch(statement); m != nil {
		return s.statementAnalysis(m[1])
	}
	return s.statementAnalysis(statement)
}

// conditionStatement is the IF or WHILE that opens a statement, and what
// follows it: the condition, read as the WHERE of a SELECT so a subquery in it
// is read like any other.
var conditionStatement = regexp.MustCompile(`(?is)\A\s*(?:IF|WHILE)\b`)

// sqlName is a T-SQL name, bare or bracketed, or a @variable.
const sqlName = `(?:@?[A-Z_#][A-Z0-9_#$@]*|\[[^\]]+\])`

// dataFreeStatement is a whole statement that touches no data: a label, a
// jump, a bare THROW (a CATCH's rethrow), statistics, a wait, a security
// context switch, or moving through a cursor whose query its declaration
// read. A data-touching statement written after one on the same line fails the
// match, so it is never hidden.
var dataFreeStatement = regexp.MustCompile(`(?is)\A\s*(?:` + strings.Join([]string{
	`[A-Z_][A-Z0-9_]*:`,
	`GOTO\s+[A-Z_][A-Z0-9_]*`,
	`BREAK|CONTINUE|REVERT|THROW`,
	`UPDATE\s+STATISTICS\s+` + sqlName + `(?:\.` + sqlName + `)*(?:\s+` + sqlName + `|\s*\([^()]*\))?(?:\s+WITH\s+(?:FULLSCAN|RESAMPLE|NORECOMPUTE|ALL|COLUMNS|INDEX)(?:\s*,\s*(?:FULLSCAN|RESAMPLE|NORECOMPUTE|ALL|COLUMNS|INDEX))*)?`,
	`(?:OPEN|CLOSE|DEALLOCATE)\s+(?:GLOBAL\s+)?` + sqlName,
	`FETCH\s+(?:(?:NEXT|PRIOR|FIRST|LAST|(?:ABSOLUTE|RELATIVE)\s+[-@\w]+)\s+)?(?:FROM\s+)?(?:GLOBAL\s+)?` + sqlName + `(?:\s+INTO\s+@\w+(?:\s*,\s*@\w+)*)?`,
	`WAITFOR\s+(?:DELAY|TIME)\s+(?:N?'[^']*'|@\w+)`,
	`EXEC(?:UTE)?\s+AS\s+(?:CALLER|SELF|OWNER|(?:LOGIN|USER)\s*=\s*N?'[^']*')`,
}, "|") + `)\s*;?\s*\z`)

// conditionJump is a jump written on its IF's line, after the condition.
var conditionJump = regexp.MustCompile(`(?is)\s(?:GOTO\s+[A-Z_][A-Z0-9_]*|BREAK|CONTINUE|RETURN)\s*;?\s*\z`)

// messageStatement is a PRINT, RAISERROR or THROW: what it reads is what its
// arguments read, captured as one of the three groups.
var messageStatement = regexp.MustCompile(`(?is)\A\s*(?:PRINT\s+(.+?)|RAISERROR\s*\((.+)\)(?:\s+WITH\s+(?:NOWAIT|LOG|SETERROR)(?:\s*,\s*(?:NOWAIT|LOG|SETERROR))*)?|THROW\s+(.+?))\s*;?\s*\z`)

// cursorDeclaration is a cursor's DECLARE, or a cursor variable SET to a
// CURSOR: the query it runs is the first group, without the FOR READ ONLY or
// FOR UPDATE that may close it.
var cursorDeclaration = regexp.MustCompile(`(?is)\A\s*(?:DECLARE\s+` + sqlName + `\s+(?:(?:INSENSITIVE|SCROLL)\s+)*CURSOR|SET\s+@\w+\s*=\s*CURSOR)\b(?:\s+[A-Z_]+)*?\s+FOR\s+((?:SELECT|WITH)\b.+?)(?:\s+FOR\s+(?:READ\s+ONLY|UPDATE(?:\s+OF\s+[\w\s,]+)?))?\s*;?\s*\z`)

// returnStatement is the RETURN that opens a statement.
var returnStatement = regexp.MustCompile(`(?is)\A\s*RETURN\b`)

// queryStart is a query: what an inline table-valued function returns.
var queryStart = regexp.MustCompile(`(?is)\A\s*(?:SELECT|WITH)\b`)

// returnedAccess reads what a RETURN returns: an inline table-valued
// function's query, parenthesised or not, or a scalar function's expression,
// read as the one column of a SELECT. A bare RETURN — a procedure's, or a
// multi-statement table-valued function's — touches no data.
func (s splitter) returnedAccess(returned string) (parsed, error) {
	returned = strings.TrimSpace(returned)
	if returned == "" {
		return dataFree(), nil
	}
	if inner, ok := parenthesised(returned); ok && queryStart.MatchString(inner) {
		returned = inner
	}
	if queryStart.MatchString(returned) {
		return s.statementAnalysis(returned)
	}
	return s.statementAnalysis("SELECT " + returned)
}

// parenthesised is what text holds between its parentheses when it is one
// parenthesised whole: its first byte opens the parenthesis its last closes.
func parenthesised(text string) (string, bool) {
	if !strings.HasPrefix(text, "(") || !strings.HasSuffix(text, ")") {
		return "", false
	}
	depth := 0
	var quote byte
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0:
			if (quote == '[' && c == ']') || (quote != '[' && c == quote) {
				quote = 0
			}
		case c == '\'' || c == '"' || c == '[':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 && i < len(text)-1 {
				return "", false
			}
		}
	}
	return text[1 : len(text)-1], depth == 0
}

func wordStartsAt(text string, i int) bool {
	c := text[i]
	if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && c != '_' {
		return false
	}
	return i == 0 || !isWordByte(text[i-1]) && text[i-1] != '.'
}

func wordEnd(text string, i int) int {
	for i < len(text) && isWordByte(text[i]) {
		i++
	}
	return i
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// lineAround is the line offset is on.
func lineAround(text string, offset int) string {
	start := strings.LastIndexByte(text[:offset], '\n') + 1
	end := strings.IndexByte(text[offset:], '\n')
	if end < 0 {
		return text[start:]
	}
	return text[start : offset+end]
}
