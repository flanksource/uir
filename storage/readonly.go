package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	commonsdb "github.com/flanksource/commons-db/db"
	commonsmigrate "github.com/flanksource/commons-db/migrate"
	"github.com/flanksource/uir/storage/symbolhandle"
	"gorm.io/gorm"
)

// OpenReadOnly opens an initialized UIR index without running migrations or cutover.
func OpenReadOnly(ctx context.Context, options DBOptions) (*gorm.DB, error) {
	if strings.TrimSpace(options.DSN) == "" {
		return nil, errors.New("UIR database DSN is required")
	}
	database, err := openReadOnlyConnection(options)
	if err != nil {
		return nil, fmt.Errorf("open existing UIR database: %w", err)
	}
	schema := options.Schema
	if schema == "" {
		schema = defaultSchema
	}
	generation, err := detectGeneration(ctx, database, schema)
	if err != nil {
		return nil, errors.Join(err, closeDatabase(database))
	}
	switch generation {
	case generationPreHandle:
		return nil, errors.Join(errors.New("database predates compact symbol handles; open it read-write once or run uir reindex"), closeDatabase(database))
	case generationH64a:
		return nil, errors.Join(fmt.Errorf("database predates symbol handle layout %s; open it read-write once or run uir reindex", symbolhandle.Layout), closeDatabase(database))
	case generationTwoLayer:
		return nil, errors.Join(errors.New("database predates layered symbol fingerprints; open it read-write once or run uir reindex"), closeDatabase(database))
	}
	var count int
	if err := database.WithContext(ctx).Raw("SELECT COUNT(*) FROM symbols WHERE 1 = 0").Scan(&count).Error; err != nil {
		return nil, errors.Join(fmt.Errorf("UIR index schema is unavailable: %w", err), closeDatabase(database))
	}
	if err := requireDocumentMembership(ctx, database); err != nil {
		return nil, errors.Join(err, closeDatabase(database))
	}
	if err := requireSymbolGenerations(ctx, database); err != nil {
		return nil, errors.Join(err, closeDatabase(database))
	}
	return database, nil
}

func openReadOnlyConnection(options DBOptions) (*gorm.DB, error) {
	connection := options.DSN
	if strings.HasPrefix(strings.ToLower(connection), "sqlite://") || strings.EqualFold(filepath.Ext(strings.Split(connection, "?")[0]), ".db") {
		if options.Schema != "" && options.Schema != defaultSchema {
			return nil, fmt.Errorf("SQLite does not support schema %q", options.Schema)
		}
		return openReadOnlySQLite(connection)
	}
	if options.Schema != "" && options.Schema != defaultSchema {
		var err error
		connection, err = commonsmigrate.ConnectionForSchema(connection, options.Schema)
		if err != nil {
			return nil, fmt.Errorf("scope UIR PostgreSQL connection: %w", err)
		}
	}
	return commonsdb.NewGorm(connection, commonsdb.DefaultGormConfig())
}

func openReadOnlySQLite(connection string) (*gorm.DB, error) {
	dsn, err := sqliteReadOnlyDSN(connection)
	if err != nil {
		return nil, err
	}
	// The generic SQLite opener enables WAL, which writes to rollback-journal databases.
	pool, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	database, err := commonsdb.NewSQLiteGorm(pool)
	if err != nil {
		return nil, errors.Join(err, pool.Close())
	}
	for _, plugin := range []gorm.Plugin{commonsdb.NewServerTimingPlugin(), commonsdb.NewSQLStatementPlugin()} {
		if err := database.Use(plugin); err != nil {
			return nil, errors.Join(err, pool.Close())
		}
	}
	return database, nil
}

func sqliteReadOnlyDSN(connection string) (string, error) {
	pathAndQuery := strings.TrimPrefix(connection, "sqlite://")
	path, rawQuery, _ := strings.Cut(pathAndQuery, "?")
	if strings.HasPrefix(path, "file:") {
		parsed, err := url.Parse(path)
		if err != nil {
			return "", fmt.Errorf("parse SQLite file URI %q: %w", path, err)
		}
		path = parsed.Path
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve SQLite path %q: %w", path, err)
	}
	if _, err := os.Stat(absolute); err != nil {
		return "", fmt.Errorf("open existing UIR index %q: %w", absolute, err)
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", fmt.Errorf("parse SQLite DSN query: %w", err)
	}
	query.Set("mode", "ro")
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "busy_timeout(5000)")
	return (&url.URL{Scheme: "file", Path: absolute, RawQuery: query.Encode()}).String(), nil
}
