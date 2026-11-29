package storagetest_test

import (
	"github.com/flanksource/uir/storage"
	"github.com/flanksource/uir/storage/storagetest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("SQLite template copies", func() {
	open := func(ctx SpecContext, options storage.DBOptions) *gorm.DB {
		GinkgoHelper()
		database, err := storage.UirDB(ctx, options)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			sqlDB, err := database.DB()
			Expect(err).ToNot(HaveOccurred())
			Expect(sqlDB.Close()).To(Succeed())
		})
		return database
	}

	It("hands each call its own migrated database, so a write to one copy leaves the next untouched", func(ctx SpecContext) {
		first, second := storagetest.SQLite("index.db"), storagetest.SQLite("index.db")
		Expect(first.DSN).ToNot(Equal(second.DSN))
		Expect(first.SkipDriftDetection).To(BeTrue(), "a copy matches the schema its template recorded")

		written := open(ctx, first)
		Expect(written.Migrator().HasTable("modules")).To(BeTrue())
		Expect(written.Exec("DROP TABLE task_runs").Error).To(Succeed())

		Expect(open(ctx, second).Migrator().HasTable("task_runs")).To(BeTrue())
	})
})
