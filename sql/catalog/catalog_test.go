package catalog_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/flanksource/uir"
	projection "github.com/flanksource/uir/indexer/catalog"
	"github.com/flanksource/uir/sql/catalog"
	"github.com/flanksource/uir/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCatalog(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "SQL catalog")
}

var _ = Describe("SQL catalog storage", func() {
	It("commits to all definitions without duplicating each content digest in the manifest", func() {
		records := map[string]json.RawMessage{}
		for i := range 100 {
			records[fmt.Sprintf("table-%03d", i)] = json.RawMessage(fmt.Sprintf(`{"number":%d}`, i))
		}
		publish := func() string {
			pub, err := projection.BuildObjects("catalog", "test", nil, records)
			Expect(err).NotTo(HaveOccurred())
			manifest := pub.Documents[len(pub.Documents)-1]
			Expect(manifest.PathKey).To(Equal("manifest.json"))
			Expect(manifest.Source).NotTo(ContainSubstring(pub.Documents[0].ContentHash))
			return pub.Revision
		}
		before := publish()
		Expect(publish()).To(Equal(before))
		records["table-007"] = json.RawMessage(`{"number":100}`)
		Expect(publish()).NotTo(Equal(before))
	})

	It("shares an unchanged object between independently published catalogs", func(ctx SpecContext) {
		db, err := storage.UirDB(ctx, storage.DBOptions{DSN: filepath.Join(GinkgoT().TempDir(), "catalog.db")})
		Expect(err).NotTo(HaveOccurred())
		pool, err := db.DB()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		stamp := time.Now().UTC()
		shared := uir.NewTable("accounts", uir.Identifier{Package: "dbo"}).
			WithColumns(uir.NewColumn("id", "bigint", uir.RecordFieldTypeInt)).Build()
		first := uir.UIR{Tables: []uir.RecordTable{shared, uir.NewTable("billing", uir.Identifier{Package: "dbo"}).Build()}}
		second := uir.UIR{Tables: []uir.RecordTable{shared, uir.NewTable("payments", uir.Identifier{Package: "dbo"}).Build()}}
		firstCount, secondCount := int64(40), int64(75)
		first.Tables[0].RowCount = &firstCount
		second.Tables[0].RowCount = &secondCount
		first.Tables[0].Location = uir.Location{Path: "primary/dbo/accounts", LastModified: &stamp}
		replicaStamp := stamp.Add(time.Hour)
		second.Tables[0].Location = uir.Location{Path: "replica/dbo/accounts", LastModified: &replicaStamp}
		first.Tables[0].Columns = append([]uir.RecordColumn(nil), shared.Columns...)
		second.Tables[0].Columns = append([]uir.RecordColumn(nil), shared.Columns...)
		first.Tables[0].Columns[0].Location.Path = first.Tables[0].Location.Path
		second.Tables[0].Columns[0].Location.Path = second.Tables[0].Location.Path
		Expect(catalog.Publish(ctx, db, "primary", first, stamp)).To(Succeed())
		Expect(catalog.Publish(ctx, db, "replica", second, stamp)).To(Succeed())
		var hashes []string
		Expect(db.Table("source_blobs").Pluck("content_hash", &hashes).Error).To(Succeed())
		Expect(hashes).To(HaveLen(5))
		definition, err := json.Marshal(shared)
		Expect(err).NotTo(HaveOccurred())
		Expect(hashes).To(ContainElement(fmt.Sprintf("%x", sha256.Sum256(definition))))
		for namespace, doc := range map[string]uir.UIR{"primary": first, "replica": second} {
			snapshot, found, err := catalog.Read(ctx, db, namespace)
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(BeTrue())
			Expect(snapshot.Document.Tables).To(Equal(doc.Tables))
		}
	})

	It("writes only a new index definition and manifest after an index changes", func(ctx SpecContext) {
		db, err := storage.UirDB(ctx, storage.DBOptions{DSN: filepath.Join(GinkgoT().TempDir(), "catalog.db")})
		Expect(err).NotTo(HaveOccurred())
		pool, err := db.DB()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(pool.Close)
		table := uir.NewTable("payments", uir.Identifier{Package: "dbo"}).
			WithIndexes(uir.NewIndex("by_vendor", "vendor_id", "state"), uir.NewIndex("by_amount", "amount")).
			WithForeignKeys(uir.NewForeignKey("vendor_fk", []string{"vendor_id", "state"}, "vendors", []string{"id", "state"})).
			Build()
		table.Checks = []uir.SQLCheck{{Name: "positive_amount", Expression: "amount > 0"}, {Name: "valid_state", Expression: "state > 0"}}
		table.Triggers = []uir.MethodNode{uir.NewMethod("audit_payment", uir.Identifier{Package: "dbo", Type: "payments"}).Build()}
		view := uir.NewTable("payment_summary", uir.Identifier{Package: "dbo"}).Build()
		view.RecordType = uir.RecordTypeView
		doc := uir.UIR{Tables: []uir.RecordTable{table, view}, SQLCatalog: &uir.SQLCatalog{
			Dialect:    "sqlserver",
			Sequences:  []uir.SQLSequence{{Schema: "dbo", Name: "payment_seq", Type: "bigint", Start: "1", Increment: "1"}},
			TableTypes: []uir.SQLTableType{{Schema: "dbo", Name: "payment_rows", Columns: []uir.RecordColumn{uir.NewColumn("amount", "money", uir.RecordFieldTypeFloat)}}},
		}}
		stamp := time.Now().UTC()
		Expect(catalog.Publish(ctx, db, "primary", doc, stamp)).To(Succeed())
		var before int64
		Expect(db.Model(&storage.SourceBlob{}).Count(&before).Error).To(Succeed())
		Expect(before).To(Equal(int64(11)))

		doc.Tables[0].Indexes[0].Columns = []string{"state", "vendor_id"}
		Expect(catalog.Publish(ctx, db, "primary", doc, stamp.Add(time.Second))).To(Succeed())
		var after int64
		Expect(db.Model(&storage.SourceBlob{}).Count(&after).Error).To(Succeed())
		Expect(after - before).To(Equal(int64(2)))
		snapshot, found, err := catalog.Read(ctx, db, "primary")
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())
		Expect(snapshot.Document.Tables).To(Equal(doc.Tables))
		Expect(snapshot.Document.SQLCatalog).To(Equal(doc.SQLCatalog))
	})
})
