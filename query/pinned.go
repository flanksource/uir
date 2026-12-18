package query

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"gorm.io/gorm"
)

// NewSnapshotPipeline resolves the manifest once. Module queries, reference
// lookups and graph traversals can narrow this selection but cannot escape it.
func NewSnapshotPipeline(ctx context.Context, database *gorm.DB, ids []string, options ...PipelineOption) (*Pipeline, error) {
	if len(ids) == 0 {
		return nil, errors.New("cannot pin an empty snapshot set")
	}
	pipeline, err := NewPipeline(database, options...)
	if err != nil {
		return nil, err
	}
	selection, err := pipeline.moduleScopes(ctx, ModuleScopeOptions{SnapshotIDs: ids}, false)
	if err != nil {
		return nil, err
	}
	roots := make(map[string]bool, len(ids))
	for _, scope := range selection.scopes {
		key := scope.root.RootKey
		if roots[key] {
			return nil, fmt.Errorf("multiple snapshots for root %q", key)
		}
		roots[key] = true
	}
	pipeline.options.pinned = &selection
	return pipeline, nil
}

func (pinned moduleScopeSelection) subset(options ModuleScopeOptions) (moduleScopeSelection, error) {
	ids := options.SnapshotIDs
	if len(ids) > 0 && (options.SnapshotID != "" || options.Location != "" || options.RootKey != "") {
		return moduleScopeSelection{}, errors.New("snapshot set cannot be combined with another scope")
	}
	if options.SnapshotID != "" {
		ids = []string{options.SnapshotID}
	}
	if len(ids) == 0 && options.RootKey == "" && options.Location == "" {
		return moduleScopeSelection{scopes: slices.Clone(pinned.scopes)}, nil
	}
	var result moduleScopeSelection
	found := make(map[string]bool, len(ids))
	for _, scope := range pinned.scopes {
		id := scope.snapshot.ID.String()
		if len(ids) > 0 && !slices.Contains(ids, id) ||
			options.RootKey != "" && scope.root.RootKey != options.RootKey ||
			options.Location != "" && scope.location.CanonicalPath != options.Location {
			continue
		}
		result.scopes = append(result.scopes, scope)
		found[id] = true
	}
	for _, id := range ids {
		if !found[id] {
			return moduleScopeSelection{}, fmt.Errorf("snapshot %q is outside the pinned snapshot set", id)
		}
	}
	if len(result.scopes) == 0 {
		return moduleScopeSelection{}, errors.New("requested scope is outside the pinned snapshot set")
	}
	return result, nil
}
