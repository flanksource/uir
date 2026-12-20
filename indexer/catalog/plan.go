package catalog

import "slices"

// Input identifies the extraction inputs of a record. Producers may fold
// dependencies into Digest or supply edges for reverse invalidation.
type Input struct {
	Digest       string
	Path         string
	Dependencies []string
}

// Invalidated returns changed, added and removed keys and all their transitive
// consumers. Missing dependency records cannot certify reuse.
func Invalidated(previous, current map[string]Input) map[string]bool {
	affected := map[string]bool{}
	dependents := map[string][]string{}
	var pending []string
	invalidate := func(key string) {
		if !affected[key] {
			affected[key] = true
			pending = append(pending, key)
		}
	}
	for key := range previous {
		if _, ok := current[key]; !ok {
			invalidate(key)
		}
	}
	for key, record := range current {
		old, ok := previous[key]
		if !ok || record.Digest == "" || record.Digest != old.Digest || record.Path != old.Path || !slices.Equal(record.Dependencies, old.Dependencies) {
			invalidate(key)
		}
		for _, dep := range record.Dependencies {
			if _, ok := current[dep]; !ok {
				invalidate(key)
			}
			dependents[dep] = append(dependents[dep], key)
		}
	}
	for len(pending) > 0 {
		key := pending[0]
		pending = pending[1:]
		for _, consumer := range dependents[key] {
			invalidate(consumer)
		}
	}
	return affected
}
