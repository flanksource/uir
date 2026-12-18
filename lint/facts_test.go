package lint

import (
	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	"github.com/flanksource/uir/storage"
	"github.com/flanksource/uir/storage/symbolhandle"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Published rule facts", func() {
	It("pins each query to its publication even when another root declares the same kind and name", func(ctx SpecContext) {
		db := lintDatabase(ctx, "sqlite")
		publish := func(root string) *query.Pipeline {
			pipeline, err := PublishFacts(ctx, db, Facts{Root: root,
				Kind: indexer.KindDeclaration{Name: "test.lookup", Category: symbolhandle.CategoryMember, Schema: storage.JSON(`{"type":"object","properties":{"field":{"type":"string"}}}`)},
				Rows: []Fact{{Name: "lookup", Props: map[string]any{"field": root}}}})
			Expect(err).NotTo(HaveOccurred())
			return pipeline
		}
		first := publish("first")
		publish("second")
		rules := []Rule{{ID: "lookup", Query: "SELECT symbol.props.field AS target FROM test.lookup:*", Message: "read({{.target}})"}}
		var matches []string
		Expect(VisitMatches(ctx, first, rules, func(id, message string, row query.QueryRow) error {
			matches = append(matches, message)
			return nil
		})).To(Succeed())
		Expect(matches).To(Equal([]string{"read(first)"}))
	})
})
