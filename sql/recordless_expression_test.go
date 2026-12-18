package sql

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ExpressionProperty", func() {
	// expressions is each statement's ExpressionProperty, "" when it has none.
	expressions := func(script string) []string {
		results, err := ExtractScript(script, "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		out := []string{}
		for _, result := range results {
			Expect(result.Err).NotTo(HaveOccurred(), "line %d", result.Line)
			out = append(out, result.Analysis.Properties["expression"])
		}
		return out
	}

	It("keeps the condition, assignments and declarations no record carries, and nothing for a statement a record carries", func() {
		Expect(expressions("DECLARE @Country varchar(5)\nSET @Country = 'ZIM'\nIF @Country = 'ZIM' OR @Country = 'DEV'\nBEGIN\n  DELETE FROM AsMapGroup WHERE MapGroupDescription = 'X'\nEND\n")).To(Equal([]string{
			"DECLARE @Country VARCHAR(5)",
			"SET @Country = 'ZIM'",
			"SELECT 1 WHERE @Country = 'ZIM' OR @Country = 'DEV'",
			"",
		}))
	})

	It("generates the same expression whatever the statement's formatting and comments", func() {
		Expect(expressions("if   @Country='ZIM'   /* zim only */\n  or @Country =  'DEV'\nBEGIN\nPRINT 'x'\nEND")[0]).
			To(Equal(expressions("IF @Country = 'ZIM' OR @Country = 'DEV' BEGIN PRINT 'x' END")[0]))
	})
})
