package symboldiff

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Row edits", func() {
	before := lines(
		"package calc", "",
		"func A(msg string) {", "\tlog.Info(msg)", "}", "",
		"func B(msg string) {", "\tprintln(1)", "\tlog.Info(msg)", "}", "",
		"func C(text string) {", "\tlog.Info(text)", "}", "",
		"func D(msg string) {", "\tlog.Warn(msg)", "}", "",
		"func E() {}",
	)
	after := lines(
		"package calc", "",
		"func A(msg string) {", "\tlog.Info(ctx, msg)", "}", "",
		"func B(msg string) {", "\tprintln(1)", "\t\tlog.Info(ctx, msg)", "}", "",
		"func C(text string) {", "\tlog.Info(ctx, text)", "}", "",
		"func D(msg string) {", "\tlog.Warn(ctx, msg)", "}", "",
		"func E() {", "}",
	)

	rows := func(ctx SpecContext) map[string]Row {
		locator := memoryLocator{blobs: map[string][]byte{calcBeforeBlob: []byte(before), calcAfterBlob: []byte(after)}}
		result, err := DiffPatch(ctx, PatchOptions{Patch: strings.NewReader(modifiedCalcPatch), Locator: locator, Visibility: VisibilityAll, Edits: true})
		Expect(err).To(Succeed())
		byName := map[string]Row{}
		for _, pkg := range result.Packages {
			for _, file := range pkg.Files {
				for _, row := range file.Rows {
					byName[row.DisplayName()] = row
				}
			}
		}
		return byName
	}

	It("gives the same exact fingerprint to the same edit, whatever its indentation", func(ctx SpecContext) {
		byName := rows(ctx)
		Expect(byName["A"].Edit).To(Equal(&Edit{Exact: byName["B"].Edit.Exact, Loose: byName["B"].Edit.Loose, Sample: "-log.Info(msg)\n+log.Info(ctx, msg)"}))
	})

	It("matches an edit over another local name only loosely", func(ctx SpecContext) {
		byName := rows(ctx)
		Expect(byName["C"].Edit.Exact).NotTo(Equal(byName["A"].Edit.Exact))
		Expect(byName["C"].Edit.Loose).To(Equal(byName["A"].Edit.Loose))
	})

	It("keeps selectors, so an edit to another method never matches", func(ctx SpecContext) {
		byName := rows(ctx)
		Expect(byName["D"].Edit.Loose).NotTo(Equal(byName["A"].Edit.Loose))
	})

	It("has no edit for a formatting-only change", func(ctx SpecContext) {
		byName := rows(ctx)
		Expect(byName["E"].Class).To(Equal(ClassFormat))
		Expect(byName["E"].Edit).To(BeNil())
	})
})
