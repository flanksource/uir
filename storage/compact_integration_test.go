package storage_test

import (
	"strings"

	"github.com/flanksource/uir/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("database compaction", func() {
	It("rolls back orphan cleanup and earlier rewrites when a later document is corrupt", func(ctx SpecContext) {
		db := openDB(ctx, sqliteOptions("rollback.db")())
		f := newModuleFixture(db, "/workspace/service")
		src := sourceRevision(f.root, "sample.go", "sample")
		createAll(db, &src)
		first := syntaxDocument(src, digest("input"))
		second := syntaxDocument(src, digest("other"))
		second.IndexerVersion = "other"
		sum, err := storage.DocumentDigest(second)
		Expect(err).NotTo(HaveOccurred())
		second.ContentDigest = &sum
		Expect(storage.CreateDocument(ctx, db, &first)).To(BeTrue())
		Expect(storage.CreateDocument(ctx, db, &second)).To(BeTrue())
		raw := `{"text":"` + strings.Repeat("value", 300) + `"}`
		Expect(db.Exec("UPDATE documents SET content=? WHERE id=?", raw, first.ID).Error).To(Succeed())
		Expect(db.Exec("UPDATE documents SET content=? WHERE id=?", `"uir:z1:broken"`, second.ID).Error).To(Succeed())
		createAll(db, &storage.SourceBlob{ContentHash: digest("unused"), Content: []byte("unused")})
		_, err = storage.Compact(ctx, db)
		Expect(err).To(MatchError(ContainSubstring("read document")))
		var stored string
		Expect(db.Raw("SELECT content FROM documents WHERE id=?", first.ID).Row().Scan(&stored)).To(Succeed())
		Expect(stored).To(Equal(raw))
		Expect(storage.ReadSourceBlob(ctx, db, digest("unused"))).To(Equal([]byte("unused")))
	})
	DescribeTable("repacks plain rows once and preserves reachable content", func(ctx SpecContext, options func() storage.DBOptions) {
		db := openDB(ctx, options())
		f := newModuleFixture(db, "/workspace/service")
		body := strings.Repeat("package service\n", 200)
		src := sourceRevision(f.root, "sample.go", body)
		createAll(db, &src)
		doc := syntaxDocument(src, digest("input"))
		Expect(storage.CreateDocument(ctx, db, &doc)).To(BeTrue())
		raw := `{"text":"` + strings.Repeat("value", 300) + `"}`
		Expect(db.Exec("UPDATE documents SET content=? WHERE id=?", raw, doc.ID).Error).To(Succeed())
		Expect(db.Exec("INSERT INTO source_blobs (content_hash,content) VALUES (?,?),(?,?)", src.ContentHash, []byte(body), digest("unused"), []byte("unused")).Error).To(Succeed())
		result, err := storage.Compact(ctx, db)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Documents).To(Equal(1))
		Expect(result.SourceBlobs).To(Equal(1))
		Expect(result.OrphanBlobs).To(Equal(int64(1)))
		Expect(result.BytesSaved).To(BeNumerically(">", len(body)))
		var read storage.Document
		Expect(db.First(&read, "id = ?", doc.ID).Error).To(Succeed())
		Expect(read.Content).To(MatchJSON(raw))
		Expect(storage.ReadSourceBlob(ctx, db, src.ContentHash)).To(Equal([]byte(body)))
		Expect(storage.Compact(ctx, db)).To(Equal(storage.CompactResult{}))
	}, Entry("SQLite", sqliteOptions("compact.db")), Entry("PostgreSQL", postgresOptions("uir_compact")))
})
