package sql

import (
	"github.com/flanksource/uir"
	"strings"
)

// Review returns the projected value only when the whole lookup is accounted for.
func (f SQLFacts) Review(valueColumn func(string) bool) uir.RecordReview {
	r := f.Result
	if r == nil {
		return uir.RecordReview{}
	}
	if r.Function != "" {
		return uir.RecordReview{Function: r.Function, Calls: r.Calls}
	}
	if !r.Simple || len(f.Tables) != 1 || r.Limit > 1 {
		return uir.RecordReview{}
	}
	t := f.Tables[0]
	if !strings.EqualFold(t.Name, r.Table) {
		return uir.RecordReview{}
	}
	l := &uir.RecordLookup{Target: t.Name + "." + r.Column, Limit: r.Limit, NonBlank: r.NonBlank}
	if len(t.Filters) > 0 {
		if len(t.Fields) != 1 || len(t.Filters) != 1 || valueColumn == nil || !valueColumn(r.Column) {
			return uir.RecordReview{}
		}
		l.Target = t.Fields[0].Entity + "." + t.Fields[0].Name
	}
	for _, p := range t.Parameters {
		if l.Key != "" && !strings.EqualFold(p.Column, l.Key) {
			return uir.RecordReview{}
		}
		l.Key = p.Column
		l.Inputs = append(l.Inputs, p.Parameter)
	}
	if len(f.Placeholders) > 0 && len(l.Inputs) != len(f.Placeholders) {
		return uir.RecordReview{}
	}
	return uir.RecordReview{Lookup: l}
}
