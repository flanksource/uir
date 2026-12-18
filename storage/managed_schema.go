//go:build linux || darwin

package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	commonsdb "github.com/flanksource/commons-db/db"
	"github.com/flanksource/uir/storage/symbolhandle"
	"gorm.io/gorm"
)

// OpenClone opens a private writable copy of an initialized managed index.
// An unexpected schema is a failed clone, never an invitation to migrate.
func OpenClone(ctx context.Context, path string) (*gorm.DB, error) {
	if !filepath.IsAbs(path) || !validCloneID(filepath.Base(filepath.Dir(path))) || filepath.Base(path) != "uir.db" {
		return nil, fmt.Errorf("invalid managed clone path %q", path)
	}
	if info, err := os.Lstat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular clone at %s", path)
	}
	fingerprint, err := MigrationsFingerprint()
	if err != nil {
		return nil, err
	}
	db, err := commonsdb.NewGorm("sqlite://"+path, commonsdb.DefaultGormConfig())
	if err != nil {
		return nil, err
	}
	current, err := managedSchemaCurrent(ctx, db, fingerprint)
	if err == nil && !current {
		err = errors.New("managed clone schema fingerprint does not match")
	}
	if err != nil {
		return nil, errors.Join(err, closeDatabase(db))
	}
	return db, nil
}

func initializeManaged(ctx context.Context, db *gorm.DB, path, fingerprint string) error {
	current, err := managedSchemaCurrent(ctx, db, fingerprint)
	if err != nil || current {
		return err
	}
	if err := migrate(ctx, db, DBOptions{DSN: "sqlite://" + path}, defaultSchema); err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("CREATE TABLE IF NOT EXISTS uir_managed_schema (id INTEGER PRIMARY KEY CHECK (id=1), migration TEXT NOT NULL, digest TEXT NOT NULL)").Error; err != nil {
			return err
		}
		digest, err := managedSchemaDigest(tx)
		if err != nil {
			return err
		}
		return tx.Exec("INSERT OR REPLACE INTO uir_managed_schema(id,migration,digest) VALUES(1,?,?)", fingerprint, digest).Error
	})
}

func managedSchemaCurrent(ctx context.Context, db *gorm.DB, fingerprint string) (bool, error) {
	tx := db.WithContext(ctx)
	var exists bool
	if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='uir_managed_schema' AND type='table')").Scan(&exists).Error; err != nil || !exists {
		return false, err
	}
	var stamp struct{ Migration, Digest string }
	if err := tx.Raw("SELECT migration,digest FROM uir_managed_schema WHERE id=1").Scan(&stamp).Error; err != nil || stamp.Migration != fingerprint {
		return false, err
	}
	digest, err := managedSchemaDigest(tx)
	if err != nil || digest != stamp.Digest {
		return false, err
	}
	var stored []SymbolKind
	if err := tx.Where("code <= ?", int16(symbolhandle.MaxBuiltinKind)).Order("code").Find(&stored).Error; err != nil {
		return false, err
	}
	kinds := symbolhandle.BuiltinKinds()
	if len(stored) != len(kinds) {
		return false, nil
	}
	for i, spec := range kinds {
		if stored[i] != (SymbolKind{Code: int16(spec.Code), Name: spec.Name, Category: string(spec.Category)}) {
			return false, nil
		}
	}
	generation, err := detectGeneration(ctx, db, defaultSchema)
	if err != nil || generation != generationCurrent {
		return false, err
	}
	if err := requireDocumentMembership(ctx, db); err != nil {
		return false, err
	}
	if err := requireSymbolGenerations(ctx, db); err != nil {
		return false, err
	}
	return true, nil
}

// Include the producer-independent Go layout and builtins in addition to the
// embedded HCL fingerprint. VACUUM may change root pages but preserves DDL.
func managedSchemaDigest(db *gorm.DB) (string, error) {
	var ddl []string
	if err := db.Raw("SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT GLOB 'sqlite_*' ORDER BY type,name").Scan(&ddl).Error; err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := fmt.Fprintf(h, "v1\x00%s\x00%v\x00", symbolhandle.Layout, symbolhandle.BuiltinKinds()); err != nil {
		return "", err
	}
	for _, statement := range ddl {
		if _, err := fmt.Fprintf(h, "%s\x00", statement); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
