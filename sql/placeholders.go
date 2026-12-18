package sql

import (
	"fmt"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// factsMemo memoises projections by dialect and normalised text, up to
// memoCapacity of them. Template SQL repeats heavily, and a parse costs far
// more than the lookup. Its entries carry no placeholders and no EAV fields:
// both depend on the call.
var factsMemo = newMemo[memoEntry](memoCapacity)

type memoEntry struct {
	facts SQLFacts
	err   error
}

// ExtractFacts parses one SQL statement of dialect and returns the data it
// accesses. With WithPlaceholder its template placeholders are rewritten for
// the parser only and listed, from the text rather than the parse, so they are
// listed even when the error says the access could not be extracted.
//
// An error the SQL causes is an *AccessError naming its class. A
// configuration error — an invalid option, or a dialect with no known default
// schema — is a plain error: it says nothing about the SQL.
func ExtractFacts(query, dialect string, opts ...Option) (SQLFacts, error) {
	o, err := newOptions(opts)
	if err != nil {
		return SQLFacts{}, err
	}
	def, err := DefaultSchema(dialect)
	if err != nil {
		return SQLFacts{}, err
	}
	n, err := normalizePlaceholders(query, o)
	if err != nil {
		return SQLFacts{Placeholders: n.names}, err
	}
	if strings.TrimSpace(n.text) == "" {
		return SQLFacts{}, &AccessError{Class: ClassEmpty}
	}
	key := analysis.NormalizeDialect(dialect) + "\x00" + n.text
	if o.columns != nil {
		key += "\x00" + o.columns.Key()
	}
	entry, ok := factsMemo.get(key)
	if !ok {
		entry = extractFacts(n.text, dialect, def, o.columns)
		factsMemo.put(key, entry)
	}
	if entry.err != nil {
		return SQLFacts{Placeholders: n.names}, copyError(entry.err)
	}
	facts := entry.facts.clone(n.variables)
	facts.Placeholders = n.names
	n.nameParameters(facts.Tables)
	o.addFields(facts.Tables)
	return facts, nil
}

// normalized is query text the parser accepts: the placeholders it was
// written with, in order, and the placeholder each bind variable stands for.
type normalized struct {
	text      string
	names     []string
	variables map[string]string
}

// nameParameters reports each parameter that is a placeholder's bind variable
// by the placeholder's name. It runs per call, after the memo: two queries
// whose placeholders are named apart can normalise to the same text.
func (n normalized) nameParameters(tables []TableAccess) {
	for _, table := range tables {
		for i, parameter := range table.Parameters {
			if name, ok := n.variables[parameter.Parameter]; ok {
				table.Parameters[i].Parameter = name
			}
		}
	}
}

func extractFacts(statement, dialect, defaultSchema string, columns Columns) memoEntry {
	u, err := analysis.Parse(statement, dialect, columns)
	if err != nil {
		return memoEntry{err: classifyError(err)}
	}
	facts, err := project(u, defaultSchema)
	return memoEntry{facts: facts, err: err}
}

// normalizePlaceholders rewrites the placeholders of query into text the
// parser accepts, and lists their names. String literals and comments are
// skipped over so a quote inside one is not mistaken for syntax, and a match
// inside a comment, or one whose name is blank, is no placeholder and is kept
// as written. A placeholder in an identifier position fails the text with an
// *AccessError, after every placeholder is listed. No placeholder expression
// leaves query as it is. With WithQuotedPlaceholdersAsParameters a placeholder
// that is a whole literal is bound with its quotes (wholeLiteral).
func normalizePlaceholders(query string, o options) (normalized, error) {
	if o.placeholder == nil {
		return normalized{text: query}, nil
	}
	matches, err := placeholderMatches(query, o.placeholder)
	if err != nil {
		return normalized{}, err
	}
	var out []byte
	n := normalized{variables: map[string]string{}}
	variables := map[string]string{}
	inString := false
	for i := 0; i < len(query); i++ {
		if end := commentEnd(query, i); !inString && end > i {
			out = append(out, query[i:end]...)
			i = end - 1
			continue
		}
		if query[i] == '\'' {
			// A doubled quote inside a literal toggles twice and stays inside.
			inString = !inString
		}
		for len(matches) > 0 && matches[0][0] < i {
			matches = matches[1:]
		}
		var name string
		if len(matches) > 0 && matches[0][0] == i {
			name = placeholderName(query, matches[0])
		}
		if name == "" {
			out = append(out, query[i])
			continue
		}
		next := matches[0][1]
		if !slices.Contains(n.names, name) {
			n.names = append(n.names, name)
		}
		switch {
		case inString && o.quotedAsParameters && wholeLiteral(query, i, next):
			// The opening quote is already written; the closing one is skipped.
			out = append(out[:len(out)-1], bindVariable(variables, name, query[:i-1], query[next+1:])...)
			inString = false
			next++
		case inString:
			out = append(out, '?')
		case placeholderIsIdentifier(query[:i], query[next:]):
			if err == nil {
				err = &AccessError{Class: ClassPlaceholderIdentifier, Detail: query[i:next]}
			}
		default:
			out = append(out, bindVariable(variables, name, query[:i], query[next:])...)
		}
		i = next - 1
	}
	if err != nil {
		return normalized{names: n.names}, err
	}
	for name, variable := range variables {
		n.variables[variable] = name
	}
	n.text = string(out)
	return n, nil
}

// wholeLiteral reports whether the placeholder at query[start:end], inside a
// string literal, is all the literal holds: a quote on each side that is not
// one of a doubled (escaped) pair, which would mean the literal holds more.
func wholeLiteral(query string, start, end int) bool {
	return start >= 1 && query[start-1] == '\'' && (start < 2 || query[start-2] != '\'') &&
		end < len(query) && query[end] == '\'' && (end+1 >= len(query) || query[end+1] != '\'')
}

// placeholderMatches are the matches of placeholder in query. A match of no
// text is refused: scanning would stand still on it, and it names nothing.
func placeholderMatches(query string, placeholder *regexp.Regexp) ([][]int, error) {
	matches := placeholder.FindAllStringSubmatchIndex(query, -1)
	for _, match := range matches {
		if match[0] == match[1] {
			return nil, fmt.Errorf("placeholder expression %q matches empty text at offset %d", placeholder, match[0])
		}
	}
	return matches, nil
}

// placeholderName is the first group of a match, or the whole match when the
// expression has no group, trimmed.
func placeholderName(query string, match []int) string {
	if len(match) >= 4 && match[2] >= 0 {
		return strings.TrimSpace(query[match[2]:match[3]])
	}
	return strings.TrimSpace(query[match[0]:match[1]])
}

// commentEnd returns the index just past the comment opening at i, or i when
// none opens there.
func commentEnd(query string, i int) int {
	switch {
	case strings.HasPrefix(query[i:], "--"):
		if end := strings.IndexByte(query[i:], '\n'); end >= 0 {
			return i + end
		}
		return len(query)
	case strings.HasPrefix(query[i:], "/*"):
		if end := strings.Index(query[i+2:], "*/"); end >= 0 {
			return i + 2 + end + 2
		}
		return len(query)
	}
	return i
}

// bindVariable returns the bind variable standing for the value placeholder
// name between before and after. A template splices the value in as text, so
// in `=[X]and` the value ends where the keyword starts: the variable is spaced
// off whatever word it was written against.
func bindVariable(variables map[string]string, name, before, after string) string {
	if variables[name] == "" {
		variables[name] = fmt.Sprintf("@p%d", len(variables)+1)
	}
	variable := variables[name]
	if before != "" && isWordByte(before[len(before)-1]) {
		variable = " " + variable
	}
	if after != "" && isWordByte(after[0]) {
		variable += " "
	}
	return variable
}

// isWordByte reports whether c continues an identifier or variable.
func isWordByte(c byte) bool {
	return c == '_' || c == '@' || c == '#' || c == '$' ||
		('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// identifierKeywords are the keywords an identifier follows.
var identifierKeywords = []string{"FROM", "JOIN", "INTO", "UPDATE", "EXEC", "EXECUTE"}

// placeholderIsIdentifier reports whether a placeholder between before and
// after stands where SQL wants an identifier: next to a '.', or after a
// keyword that an identifier follows.
func placeholderIsIdentifier(before, after string) bool {
	if strings.HasSuffix(before, ".") || strings.HasPrefix(after, ".") {
		return true
	}
	before = strings.TrimRightFunc(before, unicode.IsSpace)
	word := before[strings.LastIndexFunc(before, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})+1:]
	return slices.Contains(identifierKeywords, strings.ToUpper(word))
}
