package indexer

import (
	"context"
	"fmt"

	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// HistoricalSnapshots resolves a manifest without consulting location heads.
// Snapshots carried forward from earlier revisions retain their original commit.
func HistoricalSnapshots(ctx context.Context, database *gorm.DB, modules []ModuleResult) (map[string]storage.ModuleSnapshot, error) {
	ids := make([]uuid.UUID, 0, len(modules))
	expected := make(map[string]uuid.UUID, len(modules))
	for _, module := range modules {
		if _, duplicate := expected[module.RootKey]; duplicate || module.RootKey == "" {
			return nil, fmt.Errorf("empty or duplicate manifest root %q", module.RootKey)
		}
		id, err := uuid.Parse(module.SnapshotID)
		if err != nil {
			return nil, fmt.Errorf("manifest root %q snapshot: %w", module.RootKey, err)
		}
		ids = append(ids, id)
		expected[module.RootKey] = id
	}
	var rows []struct {
		storage.ModuleSnapshot
		RootKey string
	}
	if err := database.WithContext(ctx).Table("snapshots AS s").Select("s.*, m.root_key").
		Joins("JOIN modules AS m ON m.id = s.root_id").
		Where("s.id IN ? AND s.reason = ?", ids, storage.ReasonHistorical).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("read historical manifest: %w", err)
	}
	result := make(map[string]storage.ModuleSnapshot, len(rows))
	for _, row := range rows {
		result[row.RootKey] = row.ModuleSnapshot
	}
	for root, id := range expected {
		if snapshot, ok := result[root]; !ok || snapshot.ID != id {
			return nil, fmt.Errorf("root %q is missing historical snapshot %s", root, id)
		}
	}
	return result, nil
}
