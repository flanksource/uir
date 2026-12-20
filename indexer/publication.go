package indexer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// This file is the publication core every producer shares: Go indexing (IndexModules, IndexRevision,
// dependency cycles and versions) and external producers (Publish) all hand it a moduleExtraction, and
// it registers the root and location, decides whether the root is unchanged, and otherwise writes the
// snapshot with its documents, postings, deltas, stats, and head.

// publicationReasons are every reason a snapshot is published for; unknown marks only older rows.
var publicationReasons = map[storage.SnapshotReason]bool{
	storage.ReasonAdd: true, storage.ReasonReindex: true, storage.ReasonRefactor: true, storage.ReasonLocalDependency: true,
	storage.ReasonVersionedDependency: true, storage.ReasonHistorical: true, storage.ReasonDependencyCycle: true, storage.ReasonImport: true,
}

// indexModule publishes one extracted root inside the caller's transaction, or reports it unchanged
// when its revision, content set, configuration, and context all equal the base snapshot's. A root
// that was not extracted because its head was reusable must still find that head in the transaction.
func indexModule(ctx context.Context, database *gorm.DB, extraction moduleExtraction, locations map[string]storage.ModuleLocation, options ModuleOptions) (ModuleResult, storage.ModuleLocation, error) {
	startedAt := time.Now().UTC()
	discovered := extraction.root
	root, location, err := ensureModuleLocation(ctx, database, discovered, locations)
	if err != nil {
		return ModuleResult{}, storage.ModuleLocation{}, err
	}
	result := ModuleResult{RootKey: root.RootKey, Location: location.CanonicalPath, Files: extraction.fileCount()}
	base, err := loadModuleBase(ctx, database, root, location)
	if err != nil {
		return ModuleResult{}, storage.ModuleLocation{}, err
	}
	if extraction.requestedBase != uuid.Nil && options.Reason != storage.ReasonHistorical {
		if options.Reason != storage.ReasonImport || base.snapshot.ID != extraction.requestedBase {
			return ModuleResult{}, storage.ModuleLocation{}, fmt.Errorf("location %s head differs from requested base %s: %w", location.ID, extraction.requestedBase, ErrIndexInputsChanged)
		}
	} else if extraction.requestedBase != uuid.Nil {
		var selected storage.ModuleSnapshot
		if err := database.WithContext(ctx).Where("id = ?", extraction.requestedBase).First(&selected).Error; err != nil {
			return ModuleResult{}, storage.ModuleLocation{}, fmt.Errorf("load explicit base snapshot %s: %w", extraction.requestedBase, err)
		}
		if selected.RootID != root.ID || selected.ConfigurationHash != discovered.ConfigurationHash {
			return ModuleResult{}, storage.ModuleLocation{}, fmt.Errorf("explicit base snapshot %s has root %s and configuration %s; expected root %s and configuration %s", selected.ID, selected.RootID, selected.ConfigurationHash, root.ID, discovered.ConfigurationHash)
		}
		base.snapshot = selected
	}
	if extraction.baseSnapshotID != uuid.Nil && extraction.baseSnapshotID != base.snapshot.ID {
		return ModuleResult{}, storage.ModuleLocation{}, fmt.Errorf("location %s head moved from extraction base %s: %w", location.ID, extraction.baseSnapshotID, ErrIndexInputsChanged)
	}
	if options.Reason == storage.ReasonHistorical && !options.Force {
		existing, found, err := matchingHistoricalSnapshot(ctx, database, location, extraction)
		if err != nil {
			return ModuleResult{}, storage.ModuleLocation{}, err
		}
		if found {
			result.SnapshotID, result.HeadVersion = existing.ID.String(), base.head.Version
			result.ReusedFiles, result.Unchanged = extraction.fileCount(), true
			return result, location, nil
		}
	}
	unchanged := options.Reason != storage.ReasonHistorical && base.hasHead && !options.Force && base.snapshot.Revision == discovered.Revision &&
		base.snapshot.GitCommit == discovered.GitCommit &&
		base.snapshot.ContentSetHash == discovered.ContentSetHash &&
		base.snapshot.ConfigurationHash == discovered.ConfigurationHash && base.snapshot.ContextHash == extraction.contextHash &&
		base.snapshot.DependencySetHash != nil && *base.snapshot.DependencySetHash == dependencyHash(discovered.Dependencies)
	if extraction.reusedHead != uuid.Nil {
		if !base.hasHead || base.snapshot.ID != extraction.reusedHead {
			return ModuleResult{}, storage.ModuleLocation{}, fmt.Errorf("location %s head moved from snapshot %s: %w", location.ID, extraction.reusedHead, ErrIndexInputsChanged)
		}
		unchanged = true
	}
	if unchanged {
		result.SnapshotID, result.HeadVersion, result.ReusedFiles, result.Unchanged = base.snapshot.ID.String(), base.head.Version, extraction.fileCount(), true
		if result.Warnings, err = snapshotWarnings(base.snapshot.Diagnostics); err != nil {
			return ModuleResult{}, storage.ModuleLocation{}, err
		}
		return result, location, errors.Join(
			createSiblingShapes(ctx, database, base.snapshot, extraction.siblingShapes),
			createImportGraph(ctx, database, base.snapshot, extraction.importGraph),
		)
	}
	snapshot, err := publishSnapshot(ctx, database, snapshotPublication{
		root: root, location: location, base: base, extraction: extraction, force: options.Force, startedAt: startedAt, reason: options.Reason,
		preserveHead: options.Reason == storage.ReasonHistorical,
	}, &result)
	if err != nil {
		return ModuleResult{}, storage.ModuleLocation{}, err
	}
	result.SnapshotID = snapshot.ID.String()
	return result, location, nil
}

type snapshotPublication struct {
	root         storage.ModuleRoot
	location     storage.ModuleLocation
	base         moduleBase
	extraction   moduleExtraction
	force        bool
	startedAt    time.Time
	reason       storage.SnapshotReason
	preserveHead bool
	snapshotID   uuid.UUID
	pendingEdges *[]storage.SnapshotDependency
}

// publishSnapshot writes source revisions, symbols, documents, and postings, then the snapshot row
// with its source deltas, package coverage, and symbol deltas, and finally advances the location head
// with a compare-and-swap; the caller's transaction makes the whole publication atomic. Extraction is
// already complete, so the transaction only writes rows.
func publishSnapshot(ctx context.Context, database *gorm.DB, publication snapshotPublication, result *ModuleResult) (storage.ModuleSnapshot, error) {
	if !publicationReasons[publication.reason] {
		return storage.ModuleSnapshot{}, fmt.Errorf("publish module %q: reason %q is not a publication reason", publication.root.RootKey, publication.reason)
	}
	if publication.extraction.indexStartedAt.IsZero() {
		return storage.ModuleSnapshot{}, fmt.Errorf("publish module %q: extraction has no start time", publication.root.RootKey)
	}
	if publication.extraction.carried != nil {
		return publishCarried(ctx, database, publication, result)
	}
	membership, err := baseMembership(ctx, database, publication.base.snapshot, publication.extraction)
	if err != nil {
		return storage.ModuleSnapshot{}, err
	}
	var handles map[string]int64
	if err := Phase(ctx, "documents", func(ctx context.Context) (err error) {
		if membership.current, err = sourceRevisions(ctx, database, publication.root.ID, publication.extraction.root.Files, membership.previous); err != nil {
			return err
		}
		handles, err = publishDocuments(ctx, database, &publication, &membership, result)
		PhaseCount(ctx, "parsed", int64(result.ParsedFiles))
		PhaseCount(ctx, "reused", int64(result.ReusedFiles))
		return err
	}); err != nil {
		return storage.ModuleSnapshot{}, err
	}
	snapshot := publication.snapshot()
	snapshot.TaskRunID = taskRunID(ctx)
	if err := storage.CreateSnapshot(ctx, database, &snapshot); err != nil {
		return storage.ModuleSnapshot{}, err
	}
	if result.Warnings, err = snapshotWarnings(snapshot.Diagnostics); err != nil {
		return storage.ModuleSnapshot{}, err
	}
	if err := publishBlobsAndEdges(ctx, database, publication, snapshot); err != nil {
		return storage.ModuleSnapshot{}, err
	}
	if err := publishSnapshotRows(ctx, database, publication, snapshot, membership, handles); err != nil {
		return storage.ModuleSnapshot{}, err
	}
	if err := publication.advance(ctx, database, snapshot, result); err != nil {
		return storage.ModuleSnapshot{}, err
	}
	return snapshot, nil
}

// advance moves the location head to the published snapshot, unless the publication preserves it.
func (publication snapshotPublication) advance(ctx context.Context, database *gorm.DB, snapshot storage.ModuleSnapshot, result *ModuleResult) error {
	if publication.preserveHead {
		result.HeadVersion = publication.base.head.Version
		return nil
	}
	return Phase(ctx, "advance-head", func(ctx context.Context) (err error) {
		result.HeadVersion, err = advanceHead(ctx, database, publication.base, snapshot)
		return err
	})
}

// snapshotMembership is what a publication binds against its base: the base's active documents and
// effective sources, empty without a base, the snapshot's effective sources, and its path → document
// ordinal bindings.
type snapshotMembership struct {
	base     map[string]storage.ActiveDocument
	previous map[string]storage.SourceRevision
	current  map[string]storage.SourceRevision
	bindings map[string]int64
}

// baseMembership loads the base snapshot's active documents, without content, and its effective
// sources, or takes the documents the extraction already read of that base.
func baseMembership(ctx context.Context, database *gorm.DB, base storage.ModuleSnapshot, extraction moduleExtraction) (snapshotMembership, error) {
	membership := snapshotMembership{base: map[string]storage.ActiveDocument{}, previous: map[string]storage.SourceRevision{}}
	if base.ID == uuid.Nil {
		return membership, nil
	}
	err := Phase(ctx, "base-documents", func(ctx context.Context) (err error) {
		membership.base = extraction.baseActive
		if extraction.baseActiveOf != base.ID {
			if membership.base, err = storage.ActiveDocuments(ctx, database, base.ID, storage.ActiveDocumentOptions{}); err != nil {
				return err
			}
		}
		for path, active := range membership.base {
			membership.previous[path] = active.Source
		}
		return nil
	})
	return membership, err
}

// baseOrdinals is the base's path → document ordinal membership.
func (membership snapshotMembership) baseOrdinals() map[string]int64 {
	ordinals := make(map[string]int64, len(membership.base))
	for path, active := range membership.base {
		ordinals[path] = active.Document.Ordinal
	}
	return ordinals
}

// publishSnapshotRows writes the rows a created snapshot derives from its sources, documents, and
// symbols: its source and document deltas, package coverage, symbol deltas, and stats.
func publishSnapshotRows(ctx context.Context, database *gorm.DB, publication snapshotPublication, snapshot storage.ModuleSnapshot, membership snapshotMembership, handles map[string]int64) error {
	previous, current := membership.previous, membership.current
	if err := Phase(ctx, "source-deltas", func(ctx context.Context) error {
		return createSourceDeltas(ctx, database, snapshot, previous, current)
	}); err != nil {
		return err
	}
	if err := Phase(ctx, "document-deltas", func(ctx context.Context) error {
		written, err := storage.CreateDocumentDeltas(ctx, database, storage.DocumentDeltaOptions{
			SnapshotOrdinal: snapshot.Ordinal, RootID: snapshot.RootID, Base: membership.baseOrdinals(), Current: membership.bindings,
		})
		PhaseCount(ctx, "rows", int64(written))
		return err
	}); err != nil {
		return err
	}
	if err := Phase(ctx, "package-coverage", func(ctx context.Context) error {
		if err := createPackageCoverage(ctx, database, snapshot, publication.extraction.packages); err != nil {
			return err
		}
		return createSiblingShapes(ctx, database, snapshot, publication.extraction.siblingShapes)
	}); err != nil {
		return err
	}
	if err := Phase(ctx, "import-graph", func(ctx context.Context) error {
		return createImportGraph(ctx, database, snapshot, publication.extraction.importGraph)
	}); err != nil {
		return err
	}
	if err := Phase(ctx, "symbol-deltas", func(ctx context.Context) error {
		return createSymbolDeltas(ctx, database, snapshot, publication, membership, handles)
	}); err != nil {
		return err
	}
	if err := Phase(ctx, "implements-deltas", func(ctx context.Context) error {
		return createImplementsDeltas(ctx, database, snapshot, publication, handles)
	}); err != nil {
		return err
	}
	return Phase(ctx, "snapshot-stats", func(ctx context.Context) error {
		files := make(map[string]storage.SnapshotFile, len(current))
		for path, revision := range current {
			extracted, found := publication.extraction.documents[path]
			if !found {
				return fmt.Errorf("stats of snapshot %s: no document was extracted for %q", snapshot.ID, path)
			}
			files[path] = storage.SnapshotFile{Source: revision, SymbolCount: extracted.symbolCount, OccurrenceCount: extracted.occurrenceCount}
		}
		_, err := storage.RecordSnapshotStats(ctx, database, snapshot.ID, storage.SnapshotStatsOptions{Base: previous, Files: files})
		return err
	})
}

// publishBlobsAndEdges stores the bytes of a snapshot that is not a clean commit, and its dependency
// edges, or queues the edges when the caller publishes them once every snapshot of a cycle exists.
func publishBlobsAndEdges(ctx context.Context, database *gorm.DB, publication snapshotPublication, snapshot storage.ModuleSnapshot) error {
	if snapshot.WorktreeState != storage.WorktreeClean || snapshot.AnalysisMode != "" {
		for _, file := range publication.extraction.root.Files {
			if file.GitPath != "" || file.retained {
				continue
			}
			blob := storage.SourceBlob{ContentHash: file.ContentHash, Content: file.Content}
			if err := database.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&blob).Error; err != nil {
				return fmt.Errorf("store source %q of snapshot %s: %w", file.PathKey, snapshot.ID, err)
			}
		}
	}
	for _, dependency := range publication.extraction.root.Dependencies {
		edge := dependency.Edge
		edge.SnapshotID = snapshot.ID
		if publication.pendingEdges != nil {
			*publication.pendingEdges = append(*publication.pendingEdges, edge)
			continue
		}
		if err := database.WithContext(ctx).Create(&edge).Error; err != nil {
			return fmt.Errorf("publish dependency %q of snapshot %s: %w", edge.ModulePath, snapshot.ID, err)
		}
	}
	return nil
}

func (publication snapshotPublication) snapshot() storage.ModuleSnapshot {
	discovered := publication.extraction.root
	snapshot := storage.ModuleSnapshot{
		AnalysisMode: discovered.AnalysisMode,
		ID:           publication.snapshotID, RootID: publication.root.ID, LocationID: publication.location.ID,
		Revision: discovered.Revision, GitCommit: discovered.GitCommit, ModuleVersion: discovered.ModuleVersion, WorktreeState: discovered.WorktreeState,
		ContentSetHash: discovered.ContentSetHash, ConfigurationHash: discovered.ConfigurationHash,
		ContextHash: publication.extraction.contextHash, Coverage: publication.extraction.coverage,
		PackageCount: len(publication.extraction.packages), Diagnostics: publication.extraction.diagnostics,
		StartedAt: publication.startedAt, CompletedAt: time.Now().UTC(), Reason: publication.reason,
		CoverageDeterministic: &publication.extraction.coverageDeterministic,
	}
	indexStartedAt := publication.extraction.indexStartedAt
	snapshot.IndexStartedAt = &indexStartedAt
	if snapshot.ID == uuid.Nil {
		snapshot.ID = uuid.New()
	}
	if discovered.WorktreeState != storage.WorktreeClean {
		modified := discovered.LastModifiedAt
		snapshot.LastModifiedAt = &modified
	}
	if discovered.AnalysisMode == "" {
		hash := dependencyHash(discovered.Dependencies)
		snapshot.DependencySetHash = &hash
	}
	if publication.base.snapshot.ID != uuid.Nil {
		baseID := publication.base.snapshot.ID
		snapshot.BaseSnapshotID = &baseID
	}
	return snapshot
}
