package uir

import (
	"encoding/json"
	"slices"
	"strings"
)

// Destination is a local slot only if both sides bind it in the same way.
func (d StatementDelta) Destination() string {
	var name string
	for _, r := range []*StatementReview{d.Before, d.After} {
		if r == nil {
			continue
		}
		if len(r.Access) == 0 || r.Access[0].Mode != RelationshipTypeWrite {
			return ""
		}
		target := r.Access[0].Name
		if target == "" || (name != "" && target != name) || !strings.HasPrefix(r.Code, target+" = ") {
			return ""
		}
		for _, ref := range r.Access[1:] {
			if ref.Name == target {
				return ""
			}
		}
		name = target
	}
	return name
}

// Shape retains access order, scope and direction. Opaque expressions must
// agree on their source digest because their effects may be incomplete.
func (d StatementDelta) Shape() string {
	name := d.Destination()
	var sides [2]*StatementReview
	for i, r := range []*StatementReview{d.Before, d.After} {
		if r == nil {
			continue
		}
		s := *r
		s.Line, s.Order = 0, 0
		if !strings.Contains(s.Code, "SQL()") && !strings.Contains(s.Code, "…") && !strings.Contains(s.Code, "expression") {
			s.Digest = ""
		}
		if name != "" {
			s.Code = "$destination" + strings.TrimPrefix(s.Code, name)
			s.Access = slices.Clone(s.Access)
			s.Access[0].Name = "$destination"
		}
		sides[i] = &s
	}
	key, err := json.Marshal(sides)
	if err != nil {
		panic(err)
	}
	return string(key)
}

func (d StatementDelta) Summary() string {
	if d.Before == nil {
		return "+ " + d.After.Summary()
	}
	if d.After == nil {
		return "− " + d.Before.Summary()
	}
	left, right := d.Before.Summary(), d.After.Summary()
	if !slices.Equal(d.Before.Guards, d.After.Guards) {
		return left + " → " + right + " · scope or guard changed"
	}
	if left == right {
		return right + " · expression changed"
	}
	if d.Before.Code == d.After.Code {
		var changes []string
		for _, ref := range unmatchedAccess(d.Before.Access, d.After.Access) {
			changes = append(changes, "− "+string(ref.Mode)+" "+ref.Name)
		}
		for _, ref := range unmatchedAccess(d.After.Access, d.Before.Access) {
			changes = append(changes, "+ "+string(ref.Mode)+" "+ref.Name)
		}
		if len(changes) > 0 {
			return d.After.Code + " · " + strings.Join(changes, ", ")
		}
	}
	return left + " → " + right
}

func unmatchedAccess(from, other []SymbolAccess) []SymbolAccess {
	counts := map[SymbolAccess]int{}
	for _, ref := range other {
		counts[ref]++
	}
	var out []SymbolAccess
	for _, ref := range from {
		if counts[ref] > 0 {
			counts[ref]--
			continue
		}
		out = append(out, ref)
	}
	return out
}
