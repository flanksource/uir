package uir

import (
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/pkg/diff/myers"
)

// SymbolAccess is a direct occurrence, in evaluation-tree order. Duplicates matter.
type SymbolAccess struct {
	Mode RelationshipType `json:"mode"`
	Name string           `json:"name"`
	Kind string           `json:"kind,omitempty"`
}

type ReviewOptions struct {
	// Record interprets embedded languages whose expressions are opaque to UIR.
	Record func(RecordReadStmt) RecordReview
}

type StatementReview struct {
	Kind     string         `json:"kind,omitempty"`
	DataType string         `json:"dataType,omitempty"`
	Notes    []string       `json:"notes,omitempty"`
	Branches []int          `json:"branches,omitempty"`
	Records  []RecordReview `json:"records,omitempty"`
	Code     string         `json:"code"`
	Access   []SymbolAccess `json:"access"`
	Guards   []string       `json:"guards,omitempty"`
	Loops    int            `json:"loops,omitempty"`
	Order    int            `json:"order"`
	Line     int            `json:"line,omitempty"`
	Digest   string         `json:"digest"`
}

// ReviewStatements keeps the enclosing assignment and all nested accesses together.
func ReviewStatements(body []Statement, opts ReviewOptions) []StatementReview {
	var out []StatementReview
	WalkStatements(body, func(stmt Statement, scope StatementScope) bool {
		switch stmt.(type) {
		case AssignmentStmt, MethodCallStmt, DispatchCallStmt, EndpointCallStmt, RecordReadStmt, RecordWriteStmt:
		default:
			return true
		}
		r := StatementReview{Kind: string(stmt.GetStatementType()), Order: scope.Order, Loops: scope.Loops}
		for _, g := range scope.Guards {
			r.Guards = append(r.Guards, g.Pretty().String())
		}
		embedded := map[string]string{}
		WalkStatements([]Statement{stmt}, func(child Statement, _ StatementScope) bool {
			switch s := child.(type) {
			case AssignmentStmt:
				name := s.Target.Pretty().String()
				if s.Op != "" && string(s.Op) != "=" {
					r.Access = append(r.Access, SymbolAccess{Mode: RelationshipTypeRead, Name: name, Kind: "variable"})
				}
				r.Access = append(r.Access, SymbolAccess{Mode: RelationshipTypeWrite, Name: name, Kind: "variable"})
			case ScopedVariableRef:
				r.Access = append(r.Access, SymbolAccess{Mode: RelationshipTypeRead, Name: s.Pretty().String(), Kind: "variable"})
			case RecordReadStmt:
				if opts.Record != nil && s.Expression.Expression != "" {
					record := opts.Record(s)
					r.Records = append(r.Records, record)
					embedded[s.Expression.Expression] = record.String()
					r.Access = append(r.Access, record.Access...)
					return true
				}
			}
			_, targets := statementTargets(child)
			for _, target := range targets {
				r.Access = append(r.Access, SymbolAccess{Mode: target.relationship, Name: target.node.GetIdentifier().Pretty().String(), Kind: string(target.node.GetIdentifier().GetNodeType())})
			}
			return true
		})
		r.Code = compactCode(stmt, embedded)
		r.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(stmt.Pretty().String())))
		out = append(out, r)
		return false
	})
	return out
}

func compactCode(stmt Statement, embedded map[string]string) string {
	switch s := statementValue(stmt).(type) {
	case AssignmentStmt:
		op := string(s.Op)
		if op == "" {
			op = "="
		}
		return s.Target.Pretty().String() + " " + op + " " + compactCode(s.Value, embedded)
	case ExprStmt:
		if v := s.Value(); v != nil {
			return compactCode(v, embedded)
		}
		return "expression"
	case MethodCallStmt:
		s.Arguments = compactArgs(s.Arguments)
		return s.Pretty().String()
	case DispatchCallStmt:
		s.Arguments = compactArgs(s.Arguments)
		return s.Pretty().String()
	case EndpointCallStmt:
		s.Arguments = compactArgs(s.Arguments)
		return s.Pretty().String()
	case RecordReadStmt:
		if code, ok := embedded[s.Expression.Expression]; ok {
			return code
		}
		if s.Expression.Expression != "" {
			return "read()"
		}
		s.Arguments = nil
		return s.Pretty().String()
	case RecordWriteStmt:
		if s.Content != nil {
			return "write()"
		}
		s.Arguments = nil
		return s.Pretty().String()
	case BinaryStmt:
		return "(" + compactCode(s.Left, embedded) + " " + string(s.Operator) + " " + compactCode(s.Right, embedded) + ")"
	case UnaryStmt:
		return string(s.Operator) + compactCode(s.Operand, embedded)
	case CastStmt:
		return s.TargetType + "(" + compactCode(s.Expr, embedded) + ")"
	case ScopedVariableRef:
		return s.Pretty().String()
	}
	return "…"
}

func compactArgs(args Arguments) Arguments {
	var out Arguments
	for _, arg := range args {
		switch {
		case arg.Value.MethodCall != nil:
			call := *arg.Value.MethodCall
			call.Arguments = compactArgs(call.Arguments)
			arg.Value.MethodCall = &call
		case arg.Value.DispatchCall != nil:
			call := *arg.Value.DispatchCall
			call.Arguments = compactArgs(call.Arguments)
			arg.Value.DispatchCall = &call
		default:
			continue
		}
		arg.Name = nil
		out = append(out, arg)
	}
	return out
}

type StatementDelta struct {
	Before *StatementReview `json:"before,omitempty"`
	After  *StatementReview `json:"after,omitempty"`
}

type reviewPair struct {
	left, right   []StatementReview
	alignBranches bool
}

func branchCount(rows []StatementReview) int {
	count := 0
	for _, row := range rows {
		if row.Kind == "condition" {
			count++
		}
	}
	return count
}

// A condition edit is its own delta. Compare children by position only while
// the branch count is stable, preserving the original guards as evidence.
func (p reviewPair) sameScope(a, b StatementReview) bool {
	if a.Loops != b.Loops || len(a.Guards) != len(b.Guards) {
		return false
	}
	if !p.alignBranches || len(a.Branches) != len(a.Guards) || len(b.Branches) != len(b.Guards) {
		return slices.Equal(a.Guards, b.Guards)
	}
	for i, guard := range a.Guards {
		if a.Branches[i] != b.Branches[i] || a.Branches[i] == 0 && guard != b.Guards[i] {
			return false
		}
	}
	return true
}

func (p reviewPair) LenA() int { return len(p.left) }
func (p reviewPair) LenB() int { return len(p.right) }
func (p reviewPair) Equal(i, j int) bool {
	a, b := p.left[i], p.right[j]
	return a.Digest == b.Digest && a.Kind == b.Kind && a.DataType == b.DataType && slices.Equal(a.Notes, b.Notes) && reflect.DeepEqual(a.Records, b.Records) && a.Code == b.Code && p.sameScope(a, b) && slices.Equal(a.Access, b.Access)
}

// DiffStatements keeps repeated occurrences and pairs only unambiguous replacements.
func DiffStatements(before, after []StatementReview) []StatementDelta {
	pair := reviewPair{left: before, right: after, alignBranches: branchCount(before) == branchCount(after)}
	script := myers.Diff(context.Background(), pair)
	var out []StatementDelta
	for i := 0; i < len(script.Ranges); {
		r := script.Ranges[i]
		if r.IsEqual() {
			i++
			continue
		}
		var left, right []*StatementReview
		for i < len(script.Ranges) && !script.Ranges[i].IsEqual() {
			r = script.Ranges[i]
			for k := r.LowA; k < r.HighA; k++ {
				left = append(left, &before[k])
			}
			for k := r.LowB; k < r.HighB; k++ {
				right = append(right, &after[k])
			}
			i++
		}
		old, newer := uniqueWrites(left), uniqueWrites(right)
		paired := map[*StatementReview]bool{}
		for _, l := range left {
			d := StatementDelta{Before: l}
			if len(l.Access) > 0 && old[l.Access[0]] == l {
				if candidate := newer[l.Access[0]]; candidate != nil && pair.sameScope(*candidate, *l) {
					d.After = candidate
					paired[candidate] = true
				}
			}
			out = append(out, d)
		}
		for _, r := range right {
			if !paired[r] {
				out = append(out, StatementDelta{After: r})
			}
		}
	}
	return out
}

func uniqueWrites(rows []*StatementReview) map[SymbolAccess]*StatementReview {
	out := map[SymbolAccess]*StatementReview{}
	for _, r := range rows {
		if len(r.Access) == 0 || r.Access[0].Mode != RelationshipTypeWrite {
			continue
		}
		key := r.Access[0]
		if _, exists := out[key]; exists {
			out[key] = nil
		} else {
			out[key] = r
		}
	}
	return out
}

func (s StatementReview) Summary() string {
	code := s.Code
	var extra []string
	for _, ref := range s.Access {
		if ref.Mode == RelationshipTypeWrite && strings.HasPrefix(code, ref.Name+" = ") {
			continue
		}
		if ref.Mode == RelationshipTypeCall && (strings.Contains(code, " "+ref.Name+"(") || strings.Contains(code, "."+ref.Name+"(") || strings.Contains(code, "("+ref.Name+"(") || strings.HasPrefix(code, ref.Name+"(")) {
			continue
		}
		extra = append(extra, string(ref.Mode)+" "+ref.Name)
	}
	if len(extra) > 0 {
		code += " · " + strings.Join(extra, ", ")
	}
	return code
}
