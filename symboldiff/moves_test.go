package symboldiff

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CrossMoves", func() {
	block := []string{"\ttotal := price * quantity", "\ttotal += shipping(total)", "\tlog.Printf(\"total %d\", total)"}
	body := func(lines ...string) string { return strings.Join(lines, "\n") }

	moves := func(ctx SpecContext, before, after string) []Move {
		locator := memoryLocator{blobs: map[string][]byte{calcBeforeBlob: []byte(before), calcAfterBlob: []byte(after)}}
		result, err := DiffPatch(ctx, PatchOptions{Patch: strings.NewReader(modifiedCalcPatch), Locator: locator, Visibility: VisibilityAll, Edits: true})
		Expect(err).To(Succeed())
		var rows []Row
		for _, pkg := range result.Packages {
			for _, file := range pkg.Files {
				rows = append(rows, file.Rows...)
			}
		}
		return CrossMoves(rows)
	}
	site := func(symbol string) MoveSite { return MoveSite{Path: "calc/calc.go", Symbol: symbol} }

	It("finds code extracted from a symbol that remains into a new helper", func(ctx SpecContext) {
		before := lines("package calc", "", "func Order() {", body(block...), "\tsave()", "}")
		after := lines("package calc", "", "func Order() {", "\tcheckout()", "\tsave()", "}", "", "func checkout() {", body(block...), "}")
		Expect(moves(ctx, before, after)).To(Equal([]Move{{Kind: MoveExtract, From: []MoveSite{site("Order")}, To: []MoveSite{site("checkout")}, Lines: 3}}))
	})

	It("finds code duplicated into several symbols", func(ctx SpecContext) {
		before := lines("package calc", "", "func Order() {", body(block...), "}")
		after := lines("package calc", "", "func Order() {", "}", "", "func A() {", body(block...), "}", "", "func B() {", body(block...), "}")
		Expect(moves(ctx, before, after)).To(Equal([]Move{{Kind: MoveDuplicate, From: []MoveSite{site("Order")}, To: []MoveSite{site("A"), site("B")}, Lines: 3}}))
	})

	It("finds code merged from several symbols into one", func(ctx SpecContext) {
		other := []string{"\tcount := len(items) * factor", "\tcount -= discount(count)", "\tlog.Printf(\"count %d\", count)"}
		before := lines("package calc", "", "func A() {", body(block...), "}", "", "func B() {", body(other...), "}")
		after := lines("package calc", "", "func A() {", "}", "", "func B() {", "}", "", "func Both() {", body(block...), body(other...), "}")
		Expect(moves(ctx, before, after)).To(Equal([]Move{{Kind: MoveMerge, From: []MoveSite{site("A"), site("B")}, To: []MoveSite{site("Both")}, Lines: 6}}))
	})

	It("calls code of a removed symbol that reappears elsewhere a move", func(ctx SpecContext) {
		before := lines("package calc", "", "func Old(n int) int {", body(block...), "\treturn n", "}", "", "func Host() {", "}")
		after := lines("package calc", "", "func Host() {", body(block...), "}")
		Expect(moves(ctx, before, after)).To(Equal([]Move{{Kind: MoveMove, From: []MoveSite{site("Old")}, To: []MoveSite{site("Host")}, Lines: 3}}))
	})

	It("ignores a run deleted from several symbols, which is boilerplate", func(ctx SpecContext) {
		before := lines("package calc", "", "func A() {", body(block...), "}", "", "func B() {", body(block...), "}")
		after := lines("package calc", "", "func A() {", "}", "", "func B() {", "}", "", "func C() {", body(block...), "}")
		Expect(moves(ctx, before, after)).To(BeEmpty())
	})

	It("ignores short runs and closing braces", func(ctx SpecContext) {
		before := lines("package calc", "", "func A() {", "\tif x {", "\t\treturn", "\t}", "}")
		after := lines("package calc", "", "func A() {", "}", "", "func B() {", "\tif x {", "\t\treturn", "\t}", "}")
		Expect(moves(ctx, before, after)).To(BeEmpty())
	})
})
