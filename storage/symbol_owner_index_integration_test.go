package storage_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("symbol owner index", func() {
	It("finds a type's members without reading every symbol or sorting them", func(ctx SpecContext) {
		var plan []struct{ Detail string }
		Expect(openDB(ctx, sqliteOptions("owners.db")()).Raw("EXPLAIN QUERY PLAN SELECT * FROM symbols WHERE owner_id = ? ORDER BY id", "a").Scan(&plan).Error).To(Succeed())
		Expect(plan).To(HaveExactElements(HaveField("Detail", ContainSubstring("SEARCH symbols USING INDEX symbols_owner_idx (owner_id=?)"))))
	})
})
