package storage_test

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/flanksource/uir/storage"
	"github.com/flanksource/uir/storage/storagetest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("UirDB", func() {
	DescribeTable("rejects invalid configuration",
		func(options storage.DBOptions, message string) {
			database, err := storage.UirDB(context.Background(), options)
			Expect(database).To(BeNil())
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("a missing DSN", storage.DBOptions{}, "DSN is required"),
		Entry("an unsupported DSN scheme", storage.DBOptions{DSN: "mysql://localhost/uir"}, `unsupported database scheme "mysql"`),
		Entry("a SQLite schema", storage.DBOptions{DSN: "sqlite://state/uir.db", Schema: "main"}, `schema "main": schema-scoped migrations require a PostgreSQL connection, got "sqlite"`),
	)

	It("initializes SQLite twice with enforced foreign keys", func(ctx SpecContext) {
		options := storage.DBOptions{DSN: "sqlite://" + filepath.Join(GinkgoT().TempDir(), "uir.db")}
		for range 2 {
			database := openDB(ctx, options)
			Expect(database.Dialector.Name()).To(Equal("sqlite"))
			assertModuleSchema(database)
			var foreignKeys, busyTimeout int
			var journalMode string
			Expect(database.Raw("PRAGMA foreign_keys").Scan(&foreignKeys).Error).To(Succeed())
			Expect(database.Raw("PRAGMA busy_timeout").Scan(&busyTimeout).Error).To(Succeed())
			Expect(database.Raw("PRAGMA journal_mode").Scan(&journalMode).Error).To(Succeed())
			Expect(foreignKeys).To(Equal(1))
			Expect(busyTimeout).To(Equal(5000))
			Expect(strings.ToLower(journalMode)).To(Equal("wal"))
		}
	})

	It("widens the posting role constraint in an existing SQLite index", func(ctx SpecContext) {
		options := storage.DBOptions{DSN: filepath.Join(GinkgoT().TempDir(), "uir.db")}
		database, err := storage.UirDB(ctx, options)
		Expect(err).To(Succeed())
		var tableSQL, indexSQL string
		Expect(database.Raw(`SELECT sql FROM sqlite_master WHERE name = 'symbol_postings'`).Scan(&tableSQL).Error).To(Succeed())
		Expect(database.Raw(`SELECT sql FROM sqlite_master WHERE name = 'symbol_postings_symbol_idx'`).Scan(&indexSQL).Error).To(Succeed())
		const current = "role IN (0, 1, 2, 3, 4, 5)"
		Expect(tableSQL).To(ContainSubstring(current))
		Expect(database.Exec("DROP TABLE symbol_postings").Error).To(Succeed())
		Expect(database.Exec(strings.Replace(tableSQL, current, "role IN (0, 1, 2)", 1)).Error).To(Succeed())
		Expect(database.Exec(indexSQL).Error).To(Succeed())
		Expect(storagetest.ForgetMigratedSchema(ctx, database, options)).To(Succeed())
		sqlDB, err := database.DB()
		Expect(err).To(Succeed())
		Expect(sqlDB.Close()).To(Succeed())

		database = openDB(ctx, options)
		var upgraded string
		Expect(database.Raw(`SELECT sql FROM sqlite_master WHERE name = 'symbol_postings'`).Scan(&upgraded).Error).To(Succeed())
		Expect(upgraded).To(ContainSubstring(current))
	})

	It("initializes PostgreSQL twice in the selected schema", func(ctx SpecContext) {
		options := storagetest.Empty("uir_storage")
		for range 2 {
			database := openDB(ctx, options)
			Expect(database.Dialector.Name()).To(Equal("postgres"))
			var currentSchema string
			Expect(database.Raw("SELECT current_schema()").Scan(&currentSchema).Error).To(Succeed())
			Expect(currentSchema).To(Equal(options.Schema))
			assertModuleSchema(database)
		}
	})
})

func openDB(ctx context.Context, options storage.DBOptions) *gorm.DB {
	GinkgoHelper()
	database, err := storage.UirDB(ctx, options)
	Expect(err).To(Succeed())
	DeferCleanup(func() {
		sqlDB, dbErr := database.DB()
		Expect(dbErr).To(Succeed())
		Expect(sqlDB.Close()).To(Succeed())
	})
	return database
}
