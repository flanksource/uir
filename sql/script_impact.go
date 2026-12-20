package sql

import (
	"cmp"
	"fmt"
	"sort"

	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/flanksource/sqlglot-go/sqlglot/access"
)

type ScriptTargetKind string

const (
	ScriptSchema ScriptTargetKind = "schema"
	ScriptWrite  ScriptTargetKind = "write"
	ScriptRead   ScriptTargetKind = "read"
	ScriptCall   ScriptTargetKind = "call"
)

type ScriptTarget struct {
	Kind       ScriptTargetKind `json:"kind"`
	Operation  string           `json:"operation"`
	Name       string           `json:"name"`
	Schema     string           `json:"schema"`
	Database   string           `json:"database,omitempty"`
	ObjectKind string           `json:"objectKind,omitempty"`
	Line       int              `json:"line"`
}

type ScriptIssue struct {
	Line    int    `json:"line"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

type ScriptImpact struct {
	Targets []ScriptTarget `json:"targets,omitempty"`
	Issues  []ScriptIssue  `json:"issues,omitempty"`
}

func AnalyzeScriptImpact(source, language, schema string) (ScriptImpact, error) {
	if language != scriptDialect {
		return ScriptImpact{}, fmt.Errorf("script impact requires dialect %q, got %q", scriptDialect, language)
	}
	parsed, err := sqlglot.ParseMigrationScript(source, language)
	if err != nil {
		return ScriptImpact{}, err
	}
	return AnalyzeParsedScriptImpact(source, language, schema, parsed)
}

func AnalyzeParsedScriptImpact(source, language, schema string, parsed sqlglot.ScriptResult) (ScriptImpact, error) {
	if language != scriptDialect {
		return ScriptImpact{}, fmt.Errorf("script impact requires dialect %q, got %q", scriptDialect, language)
	}
	var analysis MigrationAnalysis
	options := access.StatementOptions{Dialect: language, DefaultSchema: cmp.Or(schema, scriptDefaultSchema), DirectScriptEffects: true}
	for _, diagnostic := range parsed.Diagnostics {
		analysis.Issues = append(analysis.Issues, MigrationIssue{
			Range: sqlglot.SourceRange{Start: diagnostic.Start, End: diagnostic.End + 1}, Rule: "sql-parse", Message: diagnostic.Label,
		})
	}
	for _, statement := range parsed.Statements {
		analysis.statement(statement, source, options, sqlglot.SourceRange{}, 0)
	}
	return scriptImpact(source, analysis), nil
}

func scriptImpact(source string, analysis MigrationAnalysis) ScriptImpact {
	var result ScriptImpact
	lines := []int{0}
	for i, ch := range []rune(source) {
		if ch == '\n' {
			lines = append(lines, i+1)
		}
	}
	for _, entry := range analysis.Accesses {
		kind, operation := ScriptTargetKind(entry.Kind), string(entry.Kind)
		if entry.DDL != "" {
			kind, operation = ScriptSchema, entry.DDL
		}
		line := entry.Line
		if entry.Range != nil {
			line = scriptImpactLine(lines, entry.Range.Start)
		}
		result.Targets = append(result.Targets, ScriptTarget{
			Kind: kind, Operation: operation, Name: entry.Object.Name, Schema: entry.Object.Schema,
			Database: entry.Object.Database, ObjectKind: entry.ObjectKind, Line: line,
		})
	}
	for _, issue := range analysis.Issues {
		result.Issues = append(result.Issues, ScriptIssue{
			Line: scriptImpactLine(lines, issue.Range.Start), Rule: issue.Rule, Message: issue.Message,
		})
	}
	return result
}

func scriptImpactLine(lines []int, offset int) int {
	return sort.Search(len(lines), func(i int) bool { return lines[i] > offset })
}
