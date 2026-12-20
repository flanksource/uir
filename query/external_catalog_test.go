package query_test

import (
	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("external catalog scopes", func() {
	It("selects a non-primary head and rejects selectors from another catalog", func(ctx SpecContext) {
		db := openQueryDatabase(ctx, "sqlite")
		pub := domainPublication()
		pub.Location.URI = "test://teamA/" + pub.RootKey
		primary, err := indexer.Publish(ctx, db, pub)
		Expect(err).NotTo(HaveOccurred())
		const base = "test://team_/"
		pub.Location.URI = base + pub.RootKey
		pub.Revision = "r2"
		other, err := indexer.Publish(ctx, db, pub)
		Expect(err).NotTo(HaveOccurred())
		pipeline, err := query.NewPipeline(db, query.WithExternalCatalog(base))
		Expect(err).NotTo(HaveOccurred())
		result, err := pipeline.RunModules(ctx, "func:Handle", query.ModuleScopeOptions{Limit: 10})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Matches).NotTo(BeEmpty())
		Expect(result.Matches).To(HaveEach(HaveField("SnapshotID", other.SnapshotID)))
		for _, scope := range []query.ModuleScopeOptions{
			{SnapshotID: primary.SnapshotID}, {SnapshotIDs: []string{other.SnapshotID, primary.SnapshotID}}, {Location: "test://teamA/" + pub.RootKey},
		} {
			_, err = pipeline.RunModules(ctx, "func:Handle", scope)
			Expect(err).To(MatchError(ContainSubstring("outside the pinned snapshot set")))
		}
	})
})
