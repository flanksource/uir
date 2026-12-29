package indexer

import (
	"context"
	"fmt"

	"github.com/flanksource/uir/storage"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

var _ = Describe("historical snapshot retention", func() {
	It("protects historical imports during automatic pruning and permits explicit pruning", func(ctx SpecContext) {
		database := openIndexerSQLite(ctx)
		publish(ctx, database, prodPublication("initial", "100"))
		old := historicalFixture(ctx, database, prodPublication("old", "50"))
		publish(ctx, database, prodPublication("current", "200"))
		pruned, err := storage.PruneHistory(ctx, database, prodRoot, storage.HistoryPruneOptions{Keep: 1, PreserveHistorical: true})
		Expect(err).ToNot(HaveOccurred())
		Expect(pruned.Kept).To(Equal(2))
		var retained storage.ModuleSnapshot
		Expect(database.Where("id = ?", old.SnapshotID).First(&retained).Error).To(Succeed())
		pruned, err = storage.PruneHistory(ctx, database, prodRoot, storage.HistoryPruneOptions{Keep: 1})
		Expect(err).ToNot(HaveOccurred())
		Expect(pruned.Kept).To(Equal(1))
		Expect(rowCounts(database, "snapshots")).To(Equal([]int64{1}))
	})

	DescribeTable("resolves the documents of rebased snapshots only and deletes the ones nothing serves",
		func(ctx SpecContext, open func(context.Context) *gorm.DB) {
			database := open(ctx)
			var ids []string
			base := ""
			for i, commit := range []string{"a", "b", "c", "d", "e"} {
				base = publish(ctx, database, historicalProd(commit, fmt.Sprint(100+i), commit, base)).SnapshotID
				ids = append(ids, base)
			}
			var before []publishedState
			for _, id := range ids[1:] {
				before = append(before, readPublished(ctx, database, id))
			}
			var changed string
			for path, active := range before[0].Active {
				if active.Document.ID != before[1].Active[path].Document.ID {
					changed = path
				}
			}
			documents := rowCounts(database, "documents")[0]

			counter := countStatements(database, effectiveDocumentsFragment)
			pruned, err := storage.PruneHistory(ctx, database, prodRoot, storage.HistoryPruneOptions{Candidates: map[uuid.UUID]bool{uuid.MustParse(ids[0]): true}})
			Expect(err).NotTo(HaveOccurred())
			Expect([]int{pruned.Kept, pruned.Rebased}).To(Equal([]int{4, 1}))
			Expect(counter.counts()).To(Equal(map[string]int64{effectiveDocumentsFragment: 1}))

			Expect(changed).NotTo(BeEmpty())
			Expect(pruned.Documents).To(Equal(int64(1)), "only the first revision of %s is unused", changed)
			Expect(rowCounts(database, "documents")).To(Equal([]int64{documents - 1}))
			for i, id := range ids[1:] {
				after := readPublished(ctx, database, id)
				Expect([]any{after.Sources, after.Active}).To(Equal([]any{before[i].Sources, before[i].Active}))
			}
		},
		Entry("SQLite", openIndexerSQLite),
		Entry("PostgreSQL", openIndexerPostgres),
	)
})
