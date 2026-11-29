// Package storagetest hands Ginkgo specs isolated PostgreSQL databases cloned
// from commons-db dbtest templates, so a test run creates two templates and
// one short-lived clone per spec instead of migrating a fresh database each
// time.
//
// Migrating an empty database applies every independent table as its own
// checked unit, which costs seconds per database. Postgres clones a template
// migrated once per migration set, so a spec's own storage.UirDB call finds the
// schema in place and only reconciles it. Empty clones a template that holds
// nothing, for specs that build an older layout before migrating over it.
// Provisioned databases bypass dbtest's empty-database pool, which otherwise
// keeps spare databases warm in every test process.
package storagetest

import (
	"context"

	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/sqlglot-go/database/migrate"
	"github.com/flanksource/uir/storage"
	"gorm.io/gorm"
)

// Postgres returns an isolated database, named after name, that already holds
// the UIR schema in public. Every spec shares the one migrated template:
// isolation comes from the clone, not from a schema per spec.
func Postgres(name string) storage.DBOptions {
	return storage.DBOptions{DSN: dbtest.ForGinkgo(dbtest.Options{Name: name, Provisioner: migrated{}}).DSN()}
}

// Empty returns an isolated empty database, named after name, whose UIR
// schema is the one of the same name, for specs that set up a previous layout
// there before storage.UirDB migrates it, or that check a non-default schema.
func Empty(name string) storage.DBOptions {
	return storage.DBOptions{DSN: dbtest.ForGinkgo(dbtest.Options{Name: name, Provisioner: empty{}}).DSN(), Schema: name}
}

// ForgetMigratedSchema clears the desired-schema hash storage.UirDB recorded,
// so the next storage.UirDB inspects and plans the live tables as it does for
// a database an older UIR build wrote. An unchanged schema is otherwise
// skipped without inspection, so a spec that rewrites the tables by hand to an
// older layout calls this before reopening the database.
func ForgetMigratedSchema(ctx context.Context, database *gorm.DB, options storage.DBOptions) error {
	sqlDB, err := database.DB()
	if err != nil {
		return err
	}
	schema := options.Schema
	if schema == "" {
		schema = "public"
	}
	return migrate.ForgetRecordedSchemas(ctx, sqlDB, database.Dialector.Name(), []string{schema})
}

type migrated struct{}

func (migrated) Fingerprint(context.Context) (string, error) {
	migrations, err := storage.MigrationsFingerprint()
	if err != nil {
		return "", err
	}
	return "uir-migrated:" + migrations, nil
}

func (migrated) PrepareTemplate(ctx context.Context, connection string) error {
	database, err := storage.UirDB(ctx, storage.DBOptions{DSN: connection})
	if err != nil {
		return err
	}
	sqlDB, err := database.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// PrepareInstance leaves the clone to the spec, whose storage.UirDB call
// reconciles it.
func (migrated) PrepareInstance(context.Context, string) error { return nil }

type empty struct{}

func (empty) Fingerprint(context.Context) (string, error) { return "uir-empty", nil }

func (empty) PrepareTemplate(context.Context, string) error { return nil }

func (empty) PrepareInstance(context.Context, string) error { return nil }
