package uir

import (
	"strconv"
	"strings"
)

type RecordReview struct {
	Calls    []string       `json:"calls,omitempty"`
	Function string         `json:"function,omitempty"`
	Lookup   *RecordLookup  `json:"lookup,omitempty"`
	Access   []SymbolAccess `json:"access,omitempty"`
}
type RecordLookup struct {
	Target   string   `json:"target"`
	Key      string   `json:"key,omitempty"`
	Inputs   []string `json:"inputs,omitempty"`
	NonBlank bool     `json:"nonBlank,omitempty"`
	Limit    int      `json:"limit,omitempty"`
}

func (s StatementReview) Lookup() *RecordLookup {
	if len(s.Records) != 1 {
		return nil
	}
	return s.Records[0].Lookup
}

func (r RecordReview) String() string {
	if r.Function != "" {
		return r.Function + "(" + strings.Join(r.Calls, ", ") + ")"
	}
	l := r.Lookup
	if l == nil {
		return "SQL()"
	}
	args := []string{}
	if l.Key != "" {
		inputs := strings.Join(l.Inputs, ", ")
		if len(l.Inputs) > 1 {
			inputs = "[" + inputs + "]"
		}
		args = append(args, "key: "+strconv.Quote(l.Key), "inputs: "+inputs)
	}
	if l.NonBlank {
		args = append(args, "nonBlank: true")
	}
	if l.Limit != 0 {
		args = append(args, "limit: "+strconv.Itoa(l.Limit))
	}
	if len(args) == 0 {
		return "read(" + l.Target + ")"
	}
	return "read(" + l.Target + ", { " + strings.Join(args, ", ") + " })"
}
