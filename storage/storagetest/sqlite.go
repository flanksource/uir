package storagetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"

	"github.com/flanksource/commons/xdg"

	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"

	"github.com/flanksource/uir/storage"
)

// migrationEngines are the modules whose version decides the schema a
// migration writes for the same migrations, so a template migrated by another
// version is never reused.
var migrationEngines = []string{"github.com/flanksource/sqlglot-go", "github.com/flanksource/commons-db"}

// templateKey identifies the migrated templates: the embedded migrations and
// the version of every migration engine module in this test binary.
func templateKey() (string, error) {
	migrations, err := storage.MigrationsFingerprint()
	if err != nil {
		return "", err
	}
	build, ok := debug.ReadBuildInfo()
	if !ok {
		return "", errors.New("read the test binary's build info for the template key")
	}
	key := "uir-migrated:" + migrations
	for _, engine := range migrationEngines {
		version := ""
		for _, dependency := range build.Deps {
			if dependency.Path == engine {
				version = dependency.Version
				if dependency.Replace != nil {
					version = dependency.Replace.Path + "@" + dependency.Replace.Version
				}
			}
		}
		if version == "" {
			return "", fmt.Errorf("the test binary does not depend on %s, which the template key names", engine)
		}
		key += ":" + engine + "@" + version
	}
	return key, nil
}

var sqliteTemplate = sync.OnceValues(loadSQLiteTemplate)

// SQLite returns options for a database file, named file in the spec's
// temporary directory, that already holds the UIR schema. The file is a copy
// of a template migrated once and kept in the user cache directory under the
// template key, so a spec pays for a file copy instead of a migration. Like
// Postgres, the options skip drift detection.
func SQLite(file string) storage.DBOptions {
	ginkgo.GinkgoHelper()
	template, err := sqliteTemplate()
	gomega.Expect(err).ToNot(gomega.HaveOccurred())
	path := filepath.Join(ginkgo.GinkgoT().TempDir(), file)
	gomega.Expect(os.WriteFile(path, template, 0o600)).To(gomega.Succeed())
	return storage.DBOptions{DSN: path, SkipDriftDetection: true}
}

// loadSQLiteTemplate reads the migrated template for the template key,
// migrating it first when the cache holds none.
func loadSQLiteTemplate() ([]byte, error) {
	key, err := templateKey()
	if err != nil {
		return nil, err
	}
	cache, err := xdg.CacheDir()
	if err != nil {
		return nil, fmt.Errorf("locate the cache directory for the SQLite template: %w", err)
	}
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(cache, "uir", "storagetest", "sqlite-"+hex.EncodeToString(sum[:16])+".db")
	if template, err := os.ReadFile(path); err == nil {
		return template, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read SQLite template %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create the SQLite template directory: %w", err)
	}
	return migrateSQLiteTemplate(path)
}

// migrateSQLiteTemplate migrates a template beside path and renames it into
// place, so a concurrent test process reads either no template or a complete
// one.
func migrateSQLiteTemplate(path string) ([]byte, error) {
	scratch, err := os.MkdirTemp(filepath.Dir(path), "migrating-")
	if err != nil {
		return nil, fmt.Errorf("create the SQLite template scratch directory: %w", err)
	}
	defer os.RemoveAll(scratch) //nolint:errcheck // the template is already in place or the error is returned
	migrating := filepath.Join(scratch, "template.db")
	database, err := storage.UirDB(context.Background(), storage.DBOptions{DSN: migrating})
	if err != nil {
		return nil, fmt.Errorf("migrate the SQLite template: %w", err)
	}
	if err := database.Exec("PRAGMA wal_checkpoint(TRUNCATE)").Error; err != nil {
		return nil, fmt.Errorf("checkpoint the SQLite template: %w", err)
	}
	sqlDB, err := database.DB()
	if err != nil {
		return nil, err
	}
	if err := sqlDB.Close(); err != nil {
		return nil, fmt.Errorf("close the SQLite template: %w", err)
	}
	if _, err := os.Stat(migrating + "-wal"); err == nil {
		return nil, fmt.Errorf("SQLite template %s kept a write-ahead log after its last connection closed", migrating)
	}
	if err := os.Rename(migrating, path); err != nil {
		return nil, fmt.Errorf("move the SQLite template into %s: %w", path, err)
	}
	return os.ReadFile(path)
}
