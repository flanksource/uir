package catalog_test

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/flanksource/uir/indexer/catalog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCatalog(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "External catalog")
}

var _ = Describe("Incremental extraction", func() {
	It("invalidates consumers transitively across cycles and removals", func() {
		old := map[string]catalog.Input{
			"a":    {Digest: "1", Dependencies: []string{"b"}},
			"b":    {Digest: "2", Dependencies: []string{"a", "leaf"}},
			"leaf": {Digest: "3"}, "stable": {Digest: "4"},
		}
		next := maps.Clone(old)
		delete(next, "leaf")
		next["new"] = catalog.Input{Digest: "5"}
		Expect(catalog.Invalidated(old, next)).To(Equal(map[string]bool{"a": true, "b": true, "leaf": true, "new": true}))
	})

	It("reencodes only invalidated shards and agrees with a full digest", func() {
		records := map[string]json.RawMessage{"a": json.RawMessage("1"), "b": json.RawMessage("2")}
		var cache catalog.Projection
		first, err := catalog.Prepare(&cache, "v1", records)
		Expect(err).NotTo(HaveOccurred())
		clone := cache
		records["a"] = json.RawMessage("3")
		clone.Invalidate("a")
		next, err := catalog.Prepare(&clone, "v1", records)
		Expect(err).NotTo(HaveOccurred())
		Expect(next).NotTo(Equal(first))
		Expect(catalog.Prepare(&catalog.Projection{}, "v1", records)).To(Equal(next))
		Expect(catalog.Prepare(&cache, "v1", map[string]json.RawMessage{"a": json.RawMessage("1"), "b": json.RawMessage("2")})).To(Equal(first))
		delete(records, "a")
		clone.Invalidate("a")
		Expect(catalog.Prepare(&clone, "v1", records)).To(Equal(mustPrepare(records)))
	})
})

func mustPrepare(records map[string]json.RawMessage) string {
	value, err := catalog.Prepare(&catalog.Projection{}, "v1", records)
	Expect(err).NotTo(HaveOccurred())
	return value
}
