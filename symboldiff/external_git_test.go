package symboldiff

import (
	"context"
	"strings"

	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("external snapshot bindings", func() {
	It("diffs explicit additions and removals without treating missing snapshots as absent", func(ctx SpecContext) {
		database := openDatabase(ctx, sqliteOptions())
		pub := schemaPublication("one", ordersV1, []schemaColumn{{"ID", "ID INT NOT NULL"}})
		pub.Options = indexer.PublishOptions{Historical: true, NonGit: true, Producer: "schema"}
		_, err := indexer.Publish(ctx, database, pub)
		Expect(err).NotTo(HaveOccurred())
		options := Options{RootKey: schemaRoot, Visibility: VisibilityAll, Revisions: []string{"missing", "one"}, Stat: true, Edits: true}
		_, err = Diff(ctx, database, options)
		Expect(err).To(HaveOccurred())
		options.AbsentFrom = true
		added, err := Diff(ctx, database, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(added.From.SnapshotID).To(BeEmpty())
		Expect(added.file(ordersPath).Rows[0].Class).To(Equal(ClassAdded))
		Expect(added.file(ordersPath).Rows[0].Edit).NotTo(BeNil())
		options.AbsentFrom, options.AbsentTo = false, true
		options.Revisions = []string{"one", "missing"}
		removed, err := Diff(ctx, database, options)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed.file(ordersPath).Rows[0].Class).To(Equal(ClassRemoved))
		options.AbsentFrom = true
		_, err = Diff(ctx, database, options)
		Expect(err).To(HaveOccurred())
	})

	It("reads verified edits from fixed and manifest-bound Git sides", func(ctx SpecContext) {
		database := openDatabase(ctx, sqliteOptions())
		id, note := schemaColumn{"ID", "ID INT NOT NULL"}, schemaColumn{"NOTE", "NOTE VARCHAR(100)"}
		for i, pub := range []indexer.Publication{schemaPublication("one", ordersV1, []schemaColumn{id}), schemaPublication("two", ordersV2, []schemaColumn{id, note})} {
			pub.Documents[0].GitPath = "schema/orders.sql"
			pub.Options = indexer.PublishOptions{GitCommit: strings.Repeat("a", 40), ManifestGit: i == 1}
			if i == 0 {
				pub.Location.URI = "fixture://fixed/orders"
				pub.Location.RepositoryURI = "fixture://source"
			}
			_, err := indexer.Publish(ctx, database, pub)
			Expect(err).NotTo(HaveOccurred())
		}
		reader := func(uri, content string) query.GitSourceReader {
			return func(_ context.Context, opts query.GitSourceOptions) ([][]byte, error) {
				Expect(opts).To(Equal(query.GitSourceOptions{RepositoryURI: uri, Commit: strings.Repeat("a", 40), Paths: []string{"schema/orders.sql"}}))
				return [][]byte{[]byte(content)}, nil
			}
		}
		opts := Options{RootKey: schemaRoot, Visibility: VisibilityAll, Stat: true, Edits: true, Revisions: []string{"one", "two"}, GitReaderFrom: reader("fixture://source", ordersV1), GitReaderTo: reader("", ordersV2)}
		result, err := Diff(ctx, database, opts)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.file(ordersPath).Rows[0].Edit.Sample).To(ContainSubstring("NOTE VARCHAR"))
		opts.GitReaderTo = reader("", ordersV1)
		_, err = Diff(ctx, database, opts)
		Expect(err).To(MatchError(ContainSubstring("does not match indexed content hash")))
		opts.GitReaderTo = nil
		_, err = Diff(ctx, database, opts)
		Expect(err).To(MatchError(ContainSubstring("requires a manifest Git source reader")))
	})
})
