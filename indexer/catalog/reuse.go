package catalog

import (
	"fmt"
	"github.com/flanksource/uir/indexer"
)

// ResolveReused fills a producer's unchanged module slots from the selected base.
func ResolveReused(modules, base []indexer.ModuleResult) error {
	byRoot := make(map[string]indexer.ModuleResult, len(base))
	for _, m := range base {
		byRoot[m.RootKey] = m
	}
	for i, m := range modules {
		if m.SnapshotID != "" {
			continue
		}
		prior, ok := byRoot[m.RootKey]
		if !m.Unchanged || !ok || prior.SnapshotID == "" {
			return fmt.Errorf("missing reuse base for module %q", m.RootKey)
		}
		prior.Unchanged, prior.ParsedFiles, prior.ReusedFiles = true, 0, prior.Files
		modules[i] = prior
	}
	return nil
}

// Reuse carries the pinned snapshots into a new catalog without changing their origin.
func Reuse(base []indexer.ModuleResult) ([]indexer.ModuleResult, error) {
	modules := make([]indexer.ModuleResult, len(base))
	for i, m := range base {
		modules[i] = indexer.ModuleResult{RootKey: m.RootKey, Unchanged: true}
	}
	return modules, ResolveReused(modules, base)
}
