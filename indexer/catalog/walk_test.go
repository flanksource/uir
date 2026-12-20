package catalog_test

import (
	"context"
	"errors"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/indexer/catalog"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type walkFixture struct {
	catalog.Manifest
	paths                     []git.Change
	found, available, publish bool
	calls                     []string
	delta                     catalog.Delta
}

func (f *walkFixture) Lookup(context.Context, indexer.PublishOptions) (string, bool, error) {
	f.calls = append(f.calls, "lookup")
	return "head", f.found, nil
}
func (f *walkFixture) Baseline(context.Context, indexer.PublishOptions) (catalog.Manifest, error) {
	f.calls = append(f.calls, "baseline")
	return f.Manifest, nil
}
func (f *walkFixture) Changes(_ context.Context, from, to string) ([]git.Change, bool, error) {
	f.calls = append(f.calls, from+".."+to)
	return f.paths, f.available, nil
}
func (f *walkFixture) Carry(context.Context, indexer.PublishOptions, catalog.Manifest) ([]indexer.ModuleResult, error) {
	f.calls = append(f.calls, "carry")
	f.found = f.publish
	return nil, nil
}
func (f *walkFixture) Affects(_ context.Context, c git.Change, entry bool) (bool, error) {
	if c.Path == "broken" {
		return false, errors.New("bad input")
	}
	return entry || c.Path == "input.sql", nil
}
func (f *walkFixture) Extract(_ context.Context, d catalog.Delta) ([]indexer.ModuleResult, error) {
	f.calls = append(f.calls, "extract")
	f.delta = d
	f.found = f.publish
	return nil, nil
}

var _ = Describe("revision walk", func() {
	var f *walkFixture
	var run func() (catalog.WalkResult[string], error)
	BeforeEach(func() {
		f = &walkFixture{Manifest: catalog.Manifest{Commit: "base", Producer: "static", SnapshotID: "old"}, available: true, publish: true}
		run = func() (catalog.WalkResult[string], error) {
			return catalog.Walk(f, f).Extractors(".xml", f).Index(context.Background(), indexer.PublishOptions{Producer: "static", GitCommit: "head"})
		}
	})
	It("avoids the source on exact hits", func() {
		f.found = true
		r, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Exact).To(BeTrue())
		Expect(f.calls).To(Equal([]string{"lookup"}))
	})
	It("carries only when every changed path is irrelevant", func() {
		f.paths = []git.Change{{Path: "README"}}
		r, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(r.Carried).To(BeTrue())
		Expect(f.calls).To(Equal([]string{"lookup", "baseline", "base..head", "carry", "lookup"}))
	})
	It("passes changed entries and their supporting inputs to the extractor", func() {
		f.paths = []git.Change{{Path: "rule.XML"}, {Path: "input.sql"}, {Path: "README"}}
		r, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect([]int{r.ChangedPaths, r.RelevantPaths}).To(Equal([]int{3, 2}))
		Expect(f.delta).To(Equal(catalog.Delta{Baseline: f.Manifest, Changes: f.paths[:2]}))
	})
	It("discards an unavailable Git baseline", func() {
		f.available = false
		_, err := run()
		Expect(err).NotTo(HaveOccurred())
		Expect(f.delta).To(Equal(catalog.Delta{Full: true}))
	})
	It("does not carry an invalid classification", func() {
		f.paths = []git.Change{{Path: "broken"}}
		_, err := run()
		Expect(err).To(MatchError(ContainSubstring("bad input")))
		Expect(f.calls).To(Equal([]string{"lookup", "baseline", "base..head"}))
	})
	It("requires the published revision to be readable", func() {
		f.publish = false
		_, err := run()
		Expect(err).To(MatchError(ContainSubstring("unavailable for commit head")))
	})
})
