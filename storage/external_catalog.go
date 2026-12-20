package storage

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
)

type ExternalCatalogHead struct {
	ModuleLocationHead
	RootKey string
	URI     string
}

// ExternalCatalogHeads selects only locations named by the producer's exact
// base URI followed by the module key. A module can belong to many catalogs.
func ExternalCatalogHeads(ctx context.Context, db *gorm.DB, base string) ([]ExternalCatalogHead, error) {
	if base == "" {
		return nil, errors.New("external catalog requires a base URI")
	}
	var heads []ExternalCatalogHead
	err := db.WithContext(ctx).Table("location_heads AS head").
		Select("head.*, module.root_key, location.canonical_path AS uri").
		Joins("JOIN locations AS location ON location.id = head.location_id AND location.root_id = head.root_id").
		Joins("JOIN modules AS module ON module.id = head.root_id").
		Where("location.kind = ? AND location.canonical_path = (? || module.root_key)", LocationExternal, base).
		Order("module.root_key").Scan(&heads).Error
	if err != nil {
		return nil, fmt.Errorf("list external catalog heads at %q: %w", base, err)
	}
	return heads, nil
}
