//go:build darwin || linux

package storage

import (
	"database/sql"
	"os"
	"path/filepath"
	"syscall"

	"github.com/flanksource/commons-db/sqlite"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("managed SQLite clone safety", func() {
	It("rejects a busy checkpoint without creating a partial clone", func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		source, dest := filepath.Join(root, "src.db"), filepath.Join(root, "dest.db")
		db, err := sql.Open("sqlite", sqlite.FileURI(source)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10)")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.Exec("CREATE TABLE sample(i INTEGER)")
		Expect(err).NotTo(HaveOccurred())
		rows, err := db.Query("SELECT count(*) FROM sample")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(rows.Close)
		Expect(rows.Next()).To(BeTrue())
		_, err = db.Exec("INSERT INTO sample VALUES (1)")
		Expect(err).NotTo(HaveOccurred())
		_, err = copyDatabase(ctx, db, source, dest, reflinkDatabase)
		Expect(err).To(MatchError(ContainSubstring("checkpoint busy")))
		Expect(dest).NotTo(BeAnExistingFile())
	})
	It("excludes environment writers while cloning a checkpointed catalog", func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		source, dest := filepath.Join(root, "src.db"), filepath.Join(root, "dest.db")
		dsn := sqlite.FileURI(source) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(10)"
		db, err := sql.Open("sqlite", dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.Exec("CREATE TABLE sample(i INTEGER)")
		Expect(err).NotTo(HaveOccurred())
		writer, err := sql.Open("sqlite", dsn)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(writer.Close)
		Expect(writer.PingContext(ctx)).To(Succeed())
		_, err = copyDatabase(ctx, db, source, dest, func(string, string) (string, error) {
			_, writeErr := writer.ExecContext(ctx, "INSERT INTO sample VALUES (1)")
			Expect(writeErr).To(MatchError(ContainSubstring("SQLITE_BUSY")))
			return "", syscall.ENOTSUP
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = writer.ExecContext(ctx, "INSERT INTO sample VALUES (2)")
		Expect(err).NotTo(HaveOccurred())
	})
	It("uses vacuum into for unsupported clone filesystems and retains the exact committed value", func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		source, dest := filepath.Join(root, "src.db"), filepath.Join(root, "dest.db")
		db, err := sql.Open("sqlite", sqlite.FileURI(source)+"?_pragma=journal_mode(WAL)")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		_, err = db.Exec("CREATE TABLE sample AS SELECT 'committed' AS value")
		Expect(err).NotTo(HaveOccurred())
		strategy, err := copyDatabase(ctx, db, source, dest, func(string, string) (string, error) { return "", syscall.ENOTSUP })
		Expect(err).NotTo(HaveOccurred())
		Expect(strategy).To(Equal("vacuum-into"))
		clone, err := sql.Open("sqlite", sqlite.ReadOnlyDSN(dest))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(clone.Close)
		var value string
		Expect(clone.QueryRow("SELECT value FROM sample").Scan(&value)).To(Succeed())
		Expect(value).To(Equal("committed"))
	})
	It("reaps a dropped lease and leaves unrelated directories intact", func() {
		root := GinkgoT().TempDir()
		unknown := filepath.Join(root, "other")
		Expect(os.Mkdir(unknown, 0700)).To(Succeed())
		clone, err := reserveClone(root)
		Expect(err).NotTo(HaveOccurred())
		Expect(clone.lease.Close()).To(Succeed())
		Expect(reapClones(root)).To(Succeed())
		Expect(filepath.Dir(clone.Path)).NotTo(BeADirectory())
		Expect(unknown).To(BeADirectory())
	})
	It("refuses malformed clone data", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "corrupt.db")
		Expect(os.WriteFile(path, []byte("invalid database header, not sqlite"), 0600)).To(Succeed())
		Expect(validateClone(ctx, path)).To(HaveOccurred())
	})
})
