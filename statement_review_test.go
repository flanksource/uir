package uir_test

import (
	"github.com/flanksource/uir"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Statement review", func() {
	It("describes an input change without repeating all unchanged reads", func() {
		a := uir.StatementReview{Code: "File = SQL()", Access: []uir.SymbolAccess{{Mode: "write", Name: "File"}, {Mode: "read", Name: "Activity.ID"}}}
		b := a
		b.Access = append(b.Access, uir.SymbolAccess{Mode: "read", Name: "Billing.ID"})
		Expect((uir.StatementDelta{Before: &a, After: &b}).Summary()).To(Equal("File = SQL() · + read Billing.ID"))
	})
	It("keeps the correct projection on each side of a binary expression", func() {
		read := func(name string) uir.ExprStmt {
			return uir.ExprStmt{RecordRead: uir.NewRecordRead(uir.RecordTypeTable, nil).WithExpression(uir.ExpressionTypeSQL, name).Build()}
		}
		r := uir.ReviewStatements([]uir.Statement{uir.NewAssignment("Both", uir.BinaryExpr(read("First"), uir.BinaryOpEqual, read("Second"))).Build()}, uir.ReviewOptions{Record: func(s uir.RecordReadStmt) uir.RecordReview {
			return uir.RecordReview{Function: s.Expression.Expression}
		}})
		Expect(r[0].Code).To(ContainSubstring("Second"))
	})
	It("preserves nested accesses, hides values and leaves the source intact", func() {
		lookup := uir.NewMethodCall("Lookup", uir.Identifier{}).WithArgument("", uir.VarExpr("Region")).WithArgument("", uir.LitExpr("secret", "")).Build()
		outer := uir.NewMethodCall("Normalize", uir.Identifier{}).WithArgument("", uir.ExprStmt{MethodCall: &lookup}).Build()
		assign := uir.NewAssignment("Country", uir.ExprStmt{MethodCall: &outer}).Build()
		got := uir.ReviewStatements([]uir.Statement{assign}, uir.ReviewOptions{})
		Expect(got).To(HaveLen(1))
		Expect(got[0].Code).To(Equal("Country = Normalize(Lookup())"))
		Expect(got[0].Access).To(Equal([]uir.SymbolAccess{{Mode: "write", Name: "Country", Kind: "variable"}, {Mode: "call", Name: "Normalize", Kind: string(uir.NodeTypeMethod)}, {Mode: "call", Name: "Lookup", Kind: string(uir.NodeTypeMethod)}, {Mode: "read", Name: "Region", Kind: "variable"}}))
		Expect(assign.Pretty().String()).To(ContainSubstring("secret"))
	})
})
