package storage_test

import (
	"strings"

	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("compact document storage", func() {
	DescribeTable("round trips occurrence positions and identifiers through both read paths", func(ctx SpecContext, options func() storage.DBOptions) {
		db := openDB(ctx, options())
		f := newModuleFixture(db, "/workspace/service")
		src := sourceRevision(f.root, "sample.go", "body")
		createAll(db, &src)
		doc := syntaxDocument(src, digest("input"))
		id := digest("symbol")
		occurrence := `{"symbol":"` + id + `","role":"reference","range":[13,4,14,8],"bytes":[4096,4130],"enclosing":"` + id + `","text":"π"}`
		doc.Content = storage.JSON(`{"version":12,"occurrences":[` + strings.Repeat(occurrence+",", 127) + occurrence + `],"extensions":{"count":9007199254740993}}`)
		sum, err := storage.DocumentDigest(doc)
		Expect(err).NotTo(HaveOccurred())
		doc.ContentDigest = &sum
		Expect(storage.CreateDocument(ctx, db, &doc)).To(BeTrue())
		var raw string
		Expect(db.Raw("SELECT CAST(content AS TEXT) FROM documents WHERE id = ?", doc.ID).Row().Scan(&raw)).To(Succeed())
		Expect(len(raw)).To(BeNumerically("<", len(doc.Content)/4))
		var read storage.Document
		Expect(db.First(&read, "id = ?", doc.ID).Error).To(Succeed())
		Expect(read.Content).To(Equal(doc.Content))
		Expect(storage.DocumentDigest(read)).To(Equal(sum))
		Expect(storage.DocumentContents(ctx, db, []uuid.UUID{doc.ID})).To(Equal(map[uuid.UUID]storage.JSON{doc.ID: doc.Content}))
		Expect(db.Exec("UPDATE documents SET content=? WHERE id=?", `"uir:z1:broken"`, doc.ID).Error).To(Succeed())
		_, err = storage.DocumentContents(ctx, db, []uuid.UUID{doc.ID})
		Expect(err).To(HaveOccurred())
	}, Entry("SQLite", sqliteOptions("document-codec.db")), Entry("PostgreSQL", postgresOptions("uir_doc_codec")))
})
