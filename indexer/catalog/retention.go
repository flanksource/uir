package catalog

import (
	"context"
	"fmt"
	"slices"

	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type Retention[T any] struct {
	Keep              int
	LocationURI       string
	PinnedCommits     []string
	AdditionalMembers func(T) []string
}

// Retain limits eligible historical revisions and removes only the snapshots
// owned by discarded manifests and unreferenced by any surviving manifest.
func (c Store[T]) Retain(ctx context.Context, db *gorm.DB, options Retention[T]) error {
	if options.Keep < 1 || options.LocationURI == "" || options.AdditionalMembers == nil {
		return fmt.Errorf("invalid retention options for %q", c.Root)
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		candidates, err := c.retentionCandidates(tx, options)
		if err != nil || len(candidates) == 0 {
			return err
		}
		var snapshots []storage.ModuleSnapshot
		if err := tx.Table("snapshots AS s").Select("s.*").
			Joins("JOIN modules AS m ON m.id = s.root_id").Where("m.root_key = ?", c.Root).
			Order("s.ordinal DESC").Find(&snapshots).Error; err != nil {
			return err
		}
		members, err := c.retentionMembers(ctx, tx, snapshots, options)
		if err != nil {
			return err
		}
		if _, err := storage.PruneHistory(ctx, tx, c.Root, storage.HistoryPruneOptions{Candidates: candidates}); err != nil {
			return err
		}
		var surviving []uuid.UUID
		if err := tx.Table("snapshots AS s").Joins("JOIN modules AS m ON m.id = s.root_id").
			Where("m.root_key = ?", c.Root).Pluck("s.id", &surviving).Error; err != nil {
			return err
		}
		return pruneDiscardedMembers(ctx, tx, members, surviving)
	})
}

func (c Store[T]) retentionCandidates(tx *gorm.DB, options Retention[T]) (map[uuid.UUID]bool, error) {
	var snapshots []storage.ModuleSnapshot
	if err := tx.Table("snapshots AS s").Select("s.id, s.git_commit").
		Joins("JOIN locations AS l ON l.id = s.location_id").Joins("JOIN modules AS m ON m.id = s.root_id").
		Where("m.root_key = ? AND l.canonical_path = ? AND s.reason = ?", c.Root, options.LocationURI, storage.ReasonHistorical).
		Order("s.ordinal DESC").Find(&snapshots).Error; err != nil {
		return nil, err
	}
	candidates := map[uuid.UUID]bool{}
	kept := map[string]bool{}
	for _, snapshot := range snapshots {
		if len(kept) < options.Keep || kept[snapshot.GitCommit] {
			kept[snapshot.GitCommit] = true
		} else if !slices.Contains(options.PinnedCommits, snapshot.GitCommit) {
			candidates[snapshot.ID] = true
		}
	}
	return candidates, nil
}

func (c Store[T]) retentionMembers(ctx context.Context, tx *gorm.DB, snapshots []storage.ModuleSnapshot, options Retention[T]) (map[uuid.UUID][]string, error) {
	members := map[uuid.UUID][]string{}
	for _, snapshot := range snapshots {
		record, err := c.Read(ctx, tx, snapshot)
		if err != nil {
			return nil, err
		}
		manifest := c.Envelope(&record)
		ids := options.AdditionalMembers(record)
		for _, module := range manifest.Modules {
			ids = append(ids, module.SnapshotID)
		}
		members[snapshot.ID] = ids
	}
	return members, nil
}

func pruneDiscardedMembers(ctx context.Context, tx *gorm.DB, members map[uuid.UUID][]string, surviving []uuid.UUID) error {
	protected := map[string]bool{}
	for _, id := range surviving {
		for _, member := range members[id] {
			protected[member] = true
		}
		delete(members, id)
	}
	byRoot := map[string]map[uuid.UUID]bool{}
	for _, list := range members {
		for _, member := range list {
			if protected[member] {
				continue
			}
			protected[member] = true
			var row struct {
				ID      uuid.UUID
				RootKey string
			}
			if err := tx.Table("snapshots AS s").Select("s.id, m.root_key").
				Joins("JOIN modules AS m ON m.id = s.root_id").Where("s.id = ? AND s.reason = ?", member, storage.ReasonHistorical).
				Scan(&row).Error; err != nil {
				return err
			}
			if row.RootKey != "" {
				if byRoot[row.RootKey] == nil {
					byRoot[row.RootKey] = map[uuid.UUID]bool{}
				}
				byRoot[row.RootKey][row.ID] = true
			}
		}
	}
	for root, candidates := range byRoot {
		if _, err := storage.PruneHistory(ctx, tx, root, storage.HistoryPruneOptions{Candidates: candidates}); err != nil {
			return err
		}
	}
	return nil
}
