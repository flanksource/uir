// Package catalog publishes versioned sets of external UIR modules atomically.
package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	"github.com/flanksource/uir/storage"
	"gorm.io/gorm"
)

// Manifest is embedded in a producer's manifest alongside its own metadata.
type Manifest struct {
	SnapshotID string                 `json:"-"`
	Commit     string                 `json:"commit"`
	Producer   string                 `json:"producer"`
	Modules    []indexer.ModuleResult `json:"modules"`
}

// Store identifies a catalog and its wire format. Envelope locates the embedded manifest.
type Store[T any] struct {
	Root, Name, URI string
	Envelope        func(*T) *Manifest
	AllowEmpty      func(*T) bool
	RetainSnapshots func(*T) bool
	LocationURI     func(T) string
}

func (c Store[T]) membership(record *T, id indexer.PublishOptions) indexer.PublishOptions {
	if c.RetainSnapshots != nil && c.RetainSnapshots(record) {
		id.GitCommit = ""
	}
	return id
}

func (c Store[T]) Lookup(ctx context.Context, database *gorm.DB, identity indexer.PublishOptions) (T, bool, error) {
	reason := storage.ReasonImport
	if identity.Historical {
		reason = storage.ReasonHistorical
	}
	var zero T
	var snapshots []storage.ModuleSnapshot
	selection := database.WithContext(ctx).Table("snapshots AS snapshot").Select("snapshot.*").
		Joins("JOIN modules AS root ON root.id = snapshot.root_id").
		Where("root.root_key = ? AND snapshot.git_commit = ? AND snapshot.reason = ?", c.Root, identity.GitCommit, reason)
	if !identity.Historical {
		selection = selection.Joins("JOIN location_heads AS head ON head.snapshot_id = snapshot.id")
	}
	if err := selection.Order("snapshot.ordinal DESC").Find(&snapshots).Error; err != nil {
		return zero, false, err
	}
	for _, snapshot := range snapshots {
		record, err := c.Read(ctx, database, snapshot)
		if err != nil {
			return zero, false, err
		}
		manifest := c.Envelope(&record)
		if manifest.Producer != identity.Producer {
			continue
		}
		if manifest.Commit != identity.GitCommit || (len(manifest.Modules) == 0 && (c.AllowEmpty == nil || !c.AllowEmpty(&record))) {
			return zero, false, fmt.Errorf("incomplete catalog manifest %s", snapshot.ID)
		}
		modules, found, err := Validate(ctx, database, c.membership(&record, identity), manifest.Modules)
		manifest.Modules = modules
		return record, found, err
	}
	return zero, false, nil
}

func (c Store[T]) Read(ctx context.Context, database *gorm.DB, snapshot storage.ModuleSnapshot) (T, error) {
	var manifest T
	pipeline, err := query.NewPipeline(database)
	if err != nil {
		return manifest, err
	}
	source, err := pipeline.ReadModuleSource(ctx, snapshot.ID.String(), "manifest.json")
	if err != nil {
		return manifest, err
	}
	if err := json.Unmarshal([]byte(source.Content), &manifest); err != nil {
		return manifest, fmt.Errorf("decode catalog manifest %s: %w", snapshot.ID, err)
	}

	c.Envelope(&manifest).SnapshotID = snapshot.ID.String()
	return manifest, nil
}

// Validate checks membership in bulk. A retained module may predate its catalog.
func Validate(ctx context.Context, db *gorm.DB, id indexer.PublishOptions, modules []indexer.ModuleResult) ([]indexer.ModuleResult, bool, error) {
	if id.Historical {
		snapshots, err := indexer.HistoricalSnapshots(ctx, db, modules)
		if err != nil {
			return nil, false, err
		}
		for root, snap := range snapshots {
			if id.GitCommit != "" && snap.GitCommit != id.GitCommit {
				return nil, false, fmt.Errorf("catalog %s contains module %q at commit %s", id.GitCommit, root, snap.GitCommit)
			}
		}
	} else {
		ids := make([]string, len(modules))
		for i, m := range modules {
			ids[i] = m.SnapshotID
		}
		var rows []struct {
			SnapshotID, RootKey, GitCommit string
			Version                        int64
		}
		err := db.WithContext(ctx).Table("location_heads h").Select("h.snapshot_id, h.version, m.root_key,s.git_commit").Joins("JOIN snapshots s ON s.id=h.snapshot_id").Joins("JOIN modules m ON s.root_id=m.id").Where("h.snapshot_id IN ?", ids).Scan(&rows).Error
		if err != nil {
			return nil, false, err
		}
		if len(rows) != len(modules) {
			return nil, false, nil
		}
		heads := map[string]int64{}
		for _, row := range rows {
			if id.GitCommit != "" && row.GitCommit != id.GitCommit {
				return nil, false, fmt.Errorf("catalog %s contains module %q at commit %s", id.GitCommit, row.RootKey, row.GitCommit)
			}
			heads[row.RootKey+"\x00"+row.SnapshotID] = row.Version
		}
		for i, m := range modules {
			version, ok := heads[m.RootKey+"\x00"+m.SnapshotID]
			if !ok {
				return nil, false, fmt.Errorf("wrong snapshot for module %q", m.RootKey)
			}
			modules[i].HeadVersion = version
		}
	}
	for i := range modules {
		m := &modules[i]
		m.Unchanged, m.ParsedFiles, m.ReusedFiles = true, 0, m.Files
	}
	return modules, true, nil
}

func (c Store[T]) Current(ctx context.Context, database *gorm.DB) (T, error) {
	var zero T
	var snapshot storage.ModuleSnapshot
	err := database.WithContext(ctx).Table("snapshots AS snapshot").Select("snapshot.*").
		Joins("JOIN modules AS root ON root.id = snapshot.root_id").
		Joins("JOIN location_heads AS head ON head.snapshot_id = snapshot.id").
		Where("root.root_key = ?", c.Root).First(&snapshot).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	return c.Read(ctx, database, snapshot)
}

// Publish runs the producer's writes and the catalog head update in one transaction.
func (c Store[T]) Publish(ctx context.Context, database *gorm.DB, identity indexer.PublishOptions, build func(*gorm.DB) (T, error)) error {
	return database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		record, err := build(tx)
		if err != nil {
			return err
		}
		manifest := c.Envelope(&record)
		if manifest.Commit == "" || (!identity.NonGit && manifest.Commit != identity.GitCommit) || manifest.Producer != identity.Producer {
			return errors.New("catalog identity does not match publication")
		}
		if len(manifest.Modules) == 0 && (c.AllowEmpty == nil || !c.AllowEmpty(&record)) {
			return errors.New("empty catalog manifest")
		}
		if len(manifest.Modules) > 0 {
			if _, ok, err := Validate(ctx, tx, c.membership(&record, identity), append([]indexer.ModuleResult(nil), manifest.Modules...)); err != nil {
				return err
			} else if !ok {
				return indexer.ErrIndexInputsChanged
			}
		}
		return c.write(ctx, tx, identity, record)
	})
}

func (c Store[T]) write(ctx context.Context, database *gorm.DB, identity indexer.PublishOptions, record T) error {
	manifest := c.Envelope(&record)
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(body)
	uri := c.URI
	if c.LocationURI != nil {
		uri = c.LocationURI(record)
	}
	publication := indexer.Publication{
		RootKey: c.Root, Name: c.Name, Revision: manifest.Commit, Options: identity,
		Location: indexer.ExternalLocation{URI: uri},
		Documents: []indexer.PublishedDocument{{
			PathKey: "manifest.json", PackagePath: c.Root, Source: string(body), ContentHash: hex.EncodeToString(digest[:]),
			Content: storage.DocumentContent{Version: storage.DocumentFormatVersion, PackagePath: c.Root,
				Symbols: []storage.DocumentSymbol{}, Occurrences: []storage.DocumentOccurrence{}, Diagnostics: []storage.DocumentDiagnostic{}},
		}},
	}
	if _, err = indexer.Publish(ctx, database, publication); err != nil {
		return err
	}
	return indexer.Phase(ctx, "catalog-pruning", func(ctx context.Context) error {
		_, err := storage.PruneHistory(ctx, database, c.Root, storage.HistoryPruneOptions{Keep: 1, PreserveHistorical: true})
		return err
	})
}
