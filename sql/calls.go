package sql

import (
	"fmt"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
	"slices"
)

type ProcedureCall struct {
	Name      string
	Arguments []Argument
}
type Argument struct {
	Name        string
	Value       *string
	Placeholder string
	Rows        [][]Argument
}

func (a Argument) bind(variables map[string]string) Argument {
	if a.Value != nil {
		if name, ok := variables[*a.Value]; ok {
			a.Placeholder = name
			a.Value = nil
		} else {
			a.Value = new(*a.Value)
		}
	}
	a.Rows = slices.Clone(a.Rows)
	for i, row := range a.Rows {
		a.Rows[i] = slices.Clone(row)
		for j, cell := range row {
			a.Rows[i][j] = cell.bind(variables)
		}
	}
	return a
}
func cloneCalls(calls []ProcedureCall, variables map[string]string) []ProcedureCall {
	out := slices.Clone(calls)
	for i, c := range calls {
		out[i].Arguments = slices.Clone(c.Arguments)
		for j, a := range c.Arguments {
			out[i].Arguments[j] = a.bind(variables)
		}
	}
	return out
}
func procedureArgument(arg *analysis.Argument) (Argument, error) {
	a := Argument{}
	if arg.Name != nil {
		a.Name = *arg.Name
	}
	if arg.Literal != nil {
		a.Value = arg.Literal.Value
		return a, nil
	}
	a.Rows = make([][]Argument, len(arg.Rows))
	for i, row := range arg.Rows {
		for _, cell := range row {
			if cell.Name == nil || cell.Literal == nil {
				return Argument{}, fmt.Errorf("invalid column in table argument %s", a.Name)
			}
			a.Rows[i] = append(a.Rows[i], Argument{Name: *cell.Name, Value: cell.Literal.Value})
		}
	}
	return a, nil
}
