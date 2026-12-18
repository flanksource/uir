package sql

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ExtractScript with non-breaking spaces", func() {
	It("reads a statement indented with U+00A0 as T-SQL does, on its own line, keeping one inside a string", func() {
		indent := strings.Repeat(nonBreakingSpace, 4)
		results, err := ExtractScript("IF @Count = 0\r\n"+indent+"INSERT INTO AsCode (CodeName) VALUES ('A"+indent+"B')\r\nELSE\r\n"+indent+"PRINT @CodeName + ' exists'\r\n\r\n"+indent+"IF @Other = 0\r\n"+indent+"DELETE FROM AsCode WHERE CodeName = 'A'\r\n", "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		Expect(tableModes(results)).To(Equal([]string{"1:", "2: AsCode/write", "4:", "6:", "7: AsCode/write"}))
		Expect(*results[1].Analysis.Events[0].Arguments[0].Literal.Value).
			To(Equal("A"+indent+"B"), "a non-breaking space inside a string literal is data")
	})
})
