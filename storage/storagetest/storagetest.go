// Package storagetest hands Ginkgo specs isolated PostgreSQL databases cloned
// from commons-db dbtest templates, and SQLite files copied from a migrated
// template file, so a test run migrates each template once and a spec gets a
// clone or a copy instead of migrating a fresh database each time.
//
// Migrating an empty database applies every independent table as its own
// checked unit, which costs seconds per database. Postgres clones a template
// migrated once per migration set, so a spec's own storage.UirDB call finds the
// schema in place and only reconciles it. Empty clones a template that holds
// nothing, for specs that build an older layout before migrating over it.
// Provisioned databases bypass dbtest's empty-database pool, which otherwise
// keeps spare databases warm in every test process.
//
// sqlglot-go compares checks, defaults and index expressions in a shadow
// database, and starts a PostgreSQL server of its own for each migration that
// is not given one. Both functions give the spec a shadow on the test server.
package storagetest

import (
	"context"
	"os"

	"github.com/flanksource/commons-db/dbtest"
	"github.com/onsi/ginkgo/v2"

	"github.com/flanksource/uir/storage"
)

// Postgres returns an isolated database, named after name, that already holds
// the UIR schema in public. Every spec shares the one migrated template:
// isolation comes from the clone, not from a schema per spec. The clone
// matches the schema its template recorded, so the options skip drift
// detection; a spec that changes the schema by hand and expects
// storage.UirDB to repair it clears SkipDriftDetection.
func Postgres(name string) storage.DBOptions {
	ginkgo.GinkgoHelper()
	shadow()
	database := dbtest.ForGinkgo(dbtest.Options{Name: name, Provisioner: migrated{}})
	return storage.DBOptions{DSN: database.DSN(), SkipDriftDetection: true}
}

// Empty returns an isolated empty database, named after name, whose UIR
// schema is the one of the same name, for specs that set up a previous layout
// there before storage.UirDB migrates it, or that check a non-default schema.
func Empty(name string) storage.DBOptions {
	ginkgo.GinkgoHelper()
	shadow()
	return storage.DBOptions{DSN: dbtest.ForGinkgo(dbtest.Options{Name: name, Provisioner: empty{}}).DSN(), Schema: name}
}

const shadowEnv = "SQLGLOT_SHADOW_DATABASE_URL"

// shadow points the spec's migrations at an empty database on the test server.
// The database is the spec's own: migrations sharing a shadow create the same
// tables in it and time out on each other's locks.
func shadow() {
	ginkgo.GinkgoHelper()
	if os.Getenv(shadowEnv) == "" {
		ginkgo.GinkgoT().Setenv(shadowEnv, dbtest.ForGinkgo(dbtest.Options{Name: "uir_shadow", Provisioner: empty{}}).DSN())
	}
}

type migrated struct{}

func (migrated) Fingerprint(context.Context) (string, error) { return templateKey() }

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
