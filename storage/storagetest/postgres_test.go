package storagetest_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/uir/storage"
	"github.com/flanksource/uir/storage/storagetest"
)

const shadowEnv = "SQLGLOT_SHADOW_DATABASE_URL"

var _ = Describe("a PostgreSQL test database", func() {
	BeforeEach(func() { GinkgoT().Setenv(shadowEnv, "") })

	DescribeTable("migrates against a shadow on the test server, not one it starts",
		func(ctx SpecContext, open func(string) storage.DBOptions) {
			options := open("uir_storagetest")
			Expect(identity(ctx, os.Getenv(shadowEnv))).To(Equal(identity(ctx, options.DSN)), "the shadow is on the test server")
			Expect(os.Getenv(shadowEnv)).NotTo(Equal(options.DSN))

			// A migration that starts its own server needs a directory for it.
			GinkgoT().Setenv("TMPDIR", filepath.Join(GinkgoT().TempDir(), "missing"))
			options.SkipDriftDetection = false
			for range 2 {
				database, err := storage.UirDB(ctx, options)
				Expect(err).NotTo(HaveOccurred())
				handle, err := database.DB()
				Expect(err).NotTo(HaveOccurred())
				Expect(handle.Close()).To(Succeed())
			}
		},
		Entry("when migrated", storagetest.Postgres),
		Entry("when empty", storagetest.Empty),
	)

	It("keeps a shadow the environment already names", func() {
		GinkgoT().Setenv(shadowEnv, "postgres://shadow.example/shadow")
		storagetest.Empty("uir_storagetest")
		Expect(os.Getenv(shadowEnv)).To(Equal("postgres://shadow.example/shadow"))
	})
})

func identity(ctx context.Context, dsn string) string {
	GinkgoHelper()
	Expect(dsn).NotTo(BeEmpty())
	database, err := sql.Open("postgres", dsn)
	Expect(err).NotTo(HaveOccurred())
	defer database.Close() //nolint:errcheck
	var server string
	Expect(database.QueryRowContext(ctx, "SELECT pg_postmaster_start_time()::text").Scan(&server)).To(Succeed())
	return server
}
