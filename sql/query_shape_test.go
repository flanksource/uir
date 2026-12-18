package sql

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Query results", func() {
	It("distinguishes the returned column from filters and carries lookup constraints", func() {
		f, err := ExtractFacts("SELECT TOP 1 ValueText FROM Example WHERE ISNULL(ValueText,'') <> '' AND ID IN (@a,@b)", "tsql")
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Result).To(Equal(&QueryResult{Column: "ValueText", Table: "Example", Limit: 1, NonBlank: true, Simple: true}))
		Expect(f.Tables[0].Parameters).To(HaveLen(2))
		Expect(f.Review(nil).Lookup.Inputs).To(Equal([]string{"@a", "@b"}))
	})
	It("keeps calls in predicates separate from returned calls", func() {
		f, err := ExtractFacts("SELECT dbo.amount(ID) FROM Example WHERE dbo.enabled(ID)=1", "tsql")
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Result.Function).To(Equal("dbo.amount"))
		Expect(f.Functions).To(ConsistOf("amount", "enabled"))
	})
	It("keeps nested projections without exposing literal arguments", func() {
		f, err := ExtractFacts("SELECT dbo.mask(dbo.amount(ID),'private') FROM Example", "tsql")
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Review(nil).String()).To(Equal("dbo.mask(dbo.amount())"))
	})
	It("rebinds cached calls independently", func() {
		for _, name := range []string{"Customer", "Policy", "Customer"} {
			f, err := ExtractFacts("EXEC dbo.applyValue ["+name+"]", "tsql", WithPlaceholder(bracketPlaceholder))
			Expect(err).NotTo(HaveOccurred())
			Expect(f.Calls[0].Arguments[0].Placeholder).To(Equal(name))
			f.Calls[0].Arguments[0].Placeholder = "changed"
		}
	})
	It("does not infer a simple lookup from a join", func() {
		f, err := ExtractFacts("SELECT a.Name FROM A a JOIN B b ON a.ID=b.ID", "tsql")
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Result.Simple).To(BeFalse())
	})
})
