package catalog

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/uir/indexer"
)

// RevisionCache reads compatible immutable manifests. The producer may select
// a baseline explicitly, for example the left side of a comparison.
type RevisionCache[T any] interface {
	Lookup(context.Context, indexer.PublishOptions) (T, bool, error)
	Baseline(context.Context, indexer.PublishOptions) (Manifest, error)
	Carry(context.Context, indexer.PublishOptions, Manifest) ([]indexer.ModuleResult, error)
}

type Source interface {
	Changes(context.Context, string, string) ([]git.Change, bool, error)
}

type GitSource struct {
	Directory string
	Cache     *git.Cache
}

func (s GitSource) Changes(ctx context.Context, base, head string) ([]git.Change, bool, error) {
	if s.Cache == nil || s.Directory == "" {
		return nil, false, errors.New("a Git walk requires a directory and cache")
	}
	_, err := git.ResolveLocalRevision(ctx, git.LocalRevisionOptions{Directory: s.Directory, Revision: base})
	if errors.Is(err, git.ErrRevisionNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	changes, err := s.Cache.Changes(ctx, git.ChangesOptions{Directory: s.Directory, Base: base, Head: head})
	return changes, err == nil, err
}

type Delta struct {
	Baseline Manifest
	Changes  []git.Change
	Full     bool
}

// Affects receives every path, including supporting files whose suffix
// differs from the registered entry point. Renames appear as delete/add.
type Extractor interface {
	Affects(ctx context.Context, change git.Change, entry bool) (bool, error)
	Extract(context.Context, Delta) ([]indexer.ModuleResult, error)
}

type Walker[T any] struct {
	source    Source
	cache     RevisionCache[T]
	extension string
	extractor Extractor
}

func Walk[T any](source Source, cache RevisionCache[T]) Walker[T] {
	return Walker[T]{source: source, cache: cache}
}

func (w Walker[T]) Extractors(extension string, extractor Extractor) Walker[T] {
	w.extension, w.extractor = extension, extractor
	return w
}

type WalkResult[T any] struct {
	Catalog                     T
	Modules                     []indexer.ModuleResult
	Exact, Carried              bool
	ChangedPaths, RelevantPaths int
}

func (w Walker[T]) Index(ctx context.Context, id indexer.PublishOptions) (WalkResult[T], error) {
	var result WalkResult[T]
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if w.source == nil || w.cache == nil || w.extractor == nil || len(w.extension) < 2 || w.extension[0] != '.' || id.GitCommit == "" || id.Producer == "" {
		return result, errors.New("incomplete revision walk")
	}
	record, found, err := w.cache.Lookup(ctx, id)
	if err != nil {
		return result, err
	}
	if found {
		result.Catalog, result.Exact = record, true
		return result, nil
	}
	delta, count, err := w.plan(ctx, id)
	if err != nil {
		return result, err
	}
	result.ChangedPaths, result.RelevantPaths = count, len(delta.Changes)
	if !delta.Full && len(delta.Changes) == 0 {
		result.Modules, err = w.cache.Carry(ctx, id, delta.Baseline)
		result.Carried = err == nil
	} else {
		result.Modules, err = w.extractor.Extract(ctx, delta)
	}
	if err != nil {
		return result, err
	}
	result.Catalog, found, err = w.cache.Lookup(ctx, id)
	if err == nil && !found {
		err = fmt.Errorf("published catalog unavailable for commit %s", id.GitCommit)
	}
	return result, err
}

func (w Walker[T]) plan(ctx context.Context, id indexer.PublishOptions) (Delta, int, error) {
	base, err := w.cache.Baseline(ctx, id)
	if err != nil {
		return Delta{}, 0, err
	}
	if base.SnapshotID == "" || base.Producer != id.Producer {
		return Delta{Full: true}, 0, nil
	}
	changes, available, err := w.source.Changes(ctx, base.Commit, id.GitCommit)
	if err != nil {
		return Delta{}, 0, err
	}
	if !available {
		return Delta{Full: true}, 0, nil
	}
	delta := Delta{Baseline: base}
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return Delta{}, 0, err
		}
		relevant, err := w.extractor.Affects(ctx, change, strings.EqualFold(path.Ext(change.Path), w.extension))
		if err != nil {
			return Delta{}, 0, fmt.Errorf("classify %q: %w", change.Path, err)
		}
		if relevant {
			delta.Changes = append(delta.Changes, change)
		}
	}
	return delta, len(changes), nil
}
