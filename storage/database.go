// Package storage persists immutable UIR snapshots through GORM.
package storage

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	commonsdb "github.com/flanksource/commons-db/db"
	commonsmigrate "github.com/flanksource/commons-db/migrate"
	sqlglotmigrate "github.com/flanksource/sqlglot-go/database/migrate"
	"gorm.io/gorm"
)

const defaultSchema = "public"

type DBOptions struct {
	DSN    string
	Schema string
	// SkipDriftDetection trusts the schema the last migration recorded: an
	// unchanged schema is not inspected again, so a change made to the
	// database outside the migrations is not repaired. Only a database known
	// to match its record, such as a clone of a freshly migrated template,
	// should set it.
	SkipDriftDetection bool
}

//go:embed migrations/04_module_roots.hcl migrations/05_source_deltas.hcl migrations/06_symbol_index.hcl migrations/07_symbol_handles.hcl migrations/08_snapshot_dependencies.hcl migrations/09_task_runs.hcl migrations/10_symbol_kinds.hcl migrations/11_history_prunes.hcl migrations/12_domain_catalog.hcl migrations/13_layered_fingerprints.hcl migrations/14_connections.hcl migrations/15_snapshot_sibling_shapes.hcl migrations/16_properties.hcl migrations/17_implements.hcl migrations/18_document_membership.hcl migrations/19_metrics.hcl migrations/20_index_checkpoints.hcl
//go:embed migrations/21_analysis_heads.hcl migrations/22_producer_metrics.hcl migrations/23_symbol_generations.hcl migrations/24_tests.hcl migrations/25_import_graphs.hcl migrations/26_artifacts.hcl
var migrations embed.FS

// UirDB opens the database, discards a pre-handle, H64a, or two-layer index, applies the schema, seeds the builtin
// symbol kinds, records the handle layout, and then discards the uir_-prefixed legacy tables. The
// layout cutover must precede migration, which cannot reconcile the current schema onto those tables.
func UirDB(ctx context.Context, options DBOptions) (*gorm.DB, error) {
	if strings.TrimSpace(options.DSN) == "" {
		return nil, errors.New("UIR database DSN is required")
	}
	connection, schema := options.DSN, defaultSchema
	if options.Schema != "" && options.Schema != defaultSchema {
		var err error
		if connection, err = commonsmigrate.ConnectionForSchema(options.DSN, options.Schema); err != nil {
			return nil, fmt.Errorf("scope UIR connection to schema %q: %w", options.Schema, err)
		}
		schema = options.Schema
	}
	database, err := commonsdb.NewGorm(connection, commonsdb.DefaultGormConfig())
	if err != nil {
		return nil, fmt.Errorf("open UIR database: %w", err)
	}
	if err := ping(ctx, database); err != nil {
		return nil, err
	}
	if err := migrate(ctx, database, options, schema); err != nil {
		return nil, errors.Join(err, closeDatabase(database))
	}
	return database, nil
}

// MigrationsFingerprint identifies the embedded schema migrations by their
// names and content, so a database migrated from one set can be reused while
// the set is unchanged.
func MigrationsFingerprint() (string, error) {
	return migrationsFingerprint(migrations)
}

func migrationsFingerprint(fsys fs.FS) (string, error) {
	hash := sha256.New()
	err := fs.WalkDir(fsys, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(hash, "%s\x00%d\x00", path, len(body)); err != nil {
			return err
		}
		_, err = hash.Write(body)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("fingerprint UIR migrations: %w", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// Schema setup belongs to the index, even when the first opener is a user
// task. Keep its deadline and cancellation without inheriting task progress.
type migrationContext struct{ context.Context }

func (migrationContext) Value(any) any { return nil }

func migrate(ctx context.Context, database *gorm.DB, options DBOptions, schema string) error {
	if err := discardStaleGeneration(ctx, database, schema); err != nil {
		return err
	}
	if err := dropConnectionTypeCheck(ctx, database, schema); err != nil {
		return err
	}
	if err := dropInputHashDocumentKey(ctx, database); err != nil {
		return err
	}
	migrationOptions := []commonsmigrate.Option{
		commonsmigrate.WithDir("migrations"),
		commonsmigrate.WithName("uir"),
		commonsmigrate.WithSchema(schema),
		sqlglotmigrate.WithDetectDrift(!options.SkipDriftDetection),
	}
	if err := commonsmigrate.Apply(migrationContext{ctx}, options.DSN, migrations, migrationOptions...); err != nil {
		return fmt.Errorf("migrate UIR schema: %w", err)
	}
	if err := seedBuiltinKinds(ctx, database); err != nil {
		return err
	}
	if err := recordHandleLayout(ctx, database); err != nil {
		return err
	}
	if err := discardLegacyTables(ctx, database); err != nil {
		return err
	}
	if err := cutOverDocumentMembership(ctx, database); err != nil {
		return err
	}
	if err := cutOverSymbolGenerations(ctx, database); err != nil {
		return err
	}
	return backfillSnapshotStats(ctx, database)
}

func closeDatabase(database *gorm.DB) error {
	sqlDB, err := database.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

func ping(ctx context.Context, database *gorm.DB) error {
	sqlDB, err := database.DB()
	if err != nil {
		return fmt.Errorf("access UIR database: %w", err)
	}
	if err := sqlDB.PingContext(ctx); err != nil {
		return errors.Join(fmt.Errorf("ping UIR database: %w", err), sqlDB.Close())
	}
	return nil
}
