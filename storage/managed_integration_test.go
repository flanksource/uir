//go:build linux || darwin

package storage_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/flanksource/uir/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("managed SQLite clone", func() {
	It("opens a migrated clone for writing and refuses a changed schema", func(ctx SpecContext) {
		opts := storage.ManagedOptions{Path: filepath.Join(GinkgoT().TempDir(), "primary.db"), Version: "test"}
		primary, err := storage.OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(primary.Close()).To(Succeed())
		primary, err = storage.OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(primary.Close)
		clone, err := primary.Clone(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(clone.Close)
		db, err := storage.OpenClone(ctx, clone.Path)
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Exec("DROP TABLE snapshots").Error).To(Succeed())
		pool, err := db.DB()
		Expect(err).NotTo(HaveOccurred())
		Expect(pool.Close()).To(Succeed())
		_, err = storage.OpenClone(ctx, clone.Path)
		Expect(err).To(MatchError(ContainSubstring("schema fingerprint")))
	})
	It("rejects a clone whose builtin symbol registry was damaged", func(ctx SpecContext) {
		primary, err := storage.OpenManaged(ctx, storage.ManagedOptions{Path: filepath.Join(GinkgoT().TempDir(), "primary.db"), Version: "test"})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(primary.Close)
		clone, err := primary.Clone(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(clone.Close)
		db, err := storage.OpenClone(ctx, clone.Path)
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Exec("DELETE FROM symbol_kinds WHERE code=1").Error).To(Succeed())
		pool, err := db.DB()
		Expect(err).NotTo(HaveOccurred())
		Expect(pool.Close()).To(Succeed())
		_, err = storage.OpenClone(ctx, clone.Path)
		Expect(err).To(MatchError(ContainSubstring("schema fingerprint")))
	})
	It("isolates committed writes, rolls back errors and keeps a leased clone across owner restart", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "primary.db")
		options := storage.ManagedOptions{Path: path, Version: "test", Handlers: map[string]storage.ManagedHandler{
			"publish": func(_ context.Context, tx *gorm.DB, data []byte) ([]byte, error) {
				var fk int
				if err := tx.Raw("PRAGMA foreign_keys").Scan(&fk).Error; err != nil {
					return nil, err
				}
				if fk != 1 {
					return nil, errors.New("foreign keys disabled")
				}
				if err := tx.Exec("CREATE TABLE IF NOT EXISTS evidence(value TEXT)").Error; err != nil {
					return nil, err
				}
				if err := tx.Exec("INSERT INTO evidence VALUES (?)", string(data)).Error; err != nil {
					return nil, err
				}
				if string(data) == "abort" {
					return nil, errors.New("aborted")
				}
				return data, nil
			},
		}}
		primary, err := storage.OpenManaged(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(primary.Call(ctx, "publish", []byte("first"))).To(Equal([]byte("first")))
		_, err = primary.Call(ctx, "publish", []byte("abort"))
		Expect(err).To(HaveOccurred())
		reader, err := storage.OpenManaged(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reader.Close)
		clone, err := reader.Clone(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(primary.Call(ctx, "publish", []byte("second"))).To(Equal([]byte("second")))
		Expect(primary.Close()).To(Succeed())
		next, err := storage.OpenManaged(ctx, options)
		Expect(err).NotTo(HaveOccurred())
		defer func() { Expect(next.Close()).To(Succeed()) }()
		var values []string
		Expect(next.Reader().Raw("SELECT value FROM evidence ORDER BY rowid").Scan(&values).Error).To(Succeed())
		Expect(values).To(Equal([]string{"first", "second"}))
		db, err := storage.OpenReadOnly(ctx, storage.DBOptions{DSN: clone.Path})
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Raw("SELECT value FROM evidence").Scan(&values).Error).To(Succeed())
		Expect(values).To(Equal([]string{"first"}))
		pool, err := db.DB()
		Expect(err).NotTo(HaveOccurred())
		Expect(pool.Close()).To(Succeed())
		Expect(clone.Close()).To(Succeed())
		_, err = os.Stat(filepath.Dir(clone.Path))
		Expect(os.IsNotExist(err)).To(BeTrue())
	})
})
