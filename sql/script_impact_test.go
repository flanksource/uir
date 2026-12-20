package sql_test

import (
	"github.com/flanksource/uir/sql"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("script impact", func() {
	It("identifies a created procedure and excludes deferred mutations in its body", func() {
		const source = `CREATE PROCEDURE dbo.Review AS
BEGIN
	IF 1 = 1 SELECT 1;
	UPDATE dbo.ledger SET entry_type = 1;
END;`
		result, err := sql.AnalyzeScriptImpact(source, "tsql", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Issues).To(BeEmpty())
		Expect(result.Targets).To(ConsistOf(sql.ScriptTarget{
			Kind: sql.ScriptSchema, Operation: "create", Name: "Review", Schema: "dbo", ObjectKind: "procedure", Line: 1,
		}))
	})

	It("preserves schema, data and read evidence around opaque dynamic SQL", func() {
		const source = `ALTER TABLE dbo.ledger ADD entry_type int;
GO
EXEC(@sql);
GO
UPDATE dbo.ledger SET entry_type = (SELECT code FROM reference.entry_types);
GO
DROP TABLE dbo.retired_ledger;`
		result, err := sql.AnalyzeScriptImpact(source, "tsql", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Targets).To(ConsistOf(
			sql.ScriptTarget{Kind: sql.ScriptSchema, Operation: "alter", Name: "ledger", Schema: "dbo", ObjectKind: "table", Line: 1},
			sql.ScriptTarget{Kind: sql.ScriptWrite, Operation: "write", Name: "ledger", Schema: "dbo", ObjectKind: "table", Line: 5},
			sql.ScriptTarget{Kind: sql.ScriptRead, Operation: "read", Name: "entry_types", Schema: "reference", ObjectKind: "table", Line: 5},
			sql.ScriptTarget{Kind: sql.ScriptSchema, Operation: "drop", Name: "retired_ledger", Schema: "dbo", ObjectKind: "table", Line: 7},
		))
		Expect(result.Issues).To(ConsistOf(And(HaveField("Line", 3), HaveField("Rule", "sql-analysis-incomplete"))))
	})
})
