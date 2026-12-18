package uir_test

import (
	"github.com/flanksource/uir"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Statement shapes", func() {
	It("shares destinations only when access direction and guards agree", func() {
		delta := func(name string) uir.StatementDelta {
			return uir.StatementDelta{After: &uir.StatementReview{Code: name + " = Lookup()", Access: []uir.SymbolAccess{{Mode: "write", Name: name}, {Mode: "call", Name: "Lookup"}}}}
		}
		a, b := delta("Country"), delta("DBCountry")
		Expect(a.Shape()).To(Equal(b.Shape()))
		b.After.Guards = []string{"Active"}
		Expect(a.Shape()).NotTo(Equal(b.Shape()))
		b.After.Guards = nil
		b.After.Access[0].Mode = "read"
		Expect(a.Shape()).NotTo(Equal(b.Shape()))
	})
})
