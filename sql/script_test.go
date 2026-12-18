package sql

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// scriptView is a StatementResult as these specs compare it: the line it
// starts on, its facts, and the class of its error.
type scriptView struct {
	Line   int
	Tables []TableAccess
	Procs  []string
	Class  string
}

func scriptViews(results []StatementResult) []scriptView {
	views := []scriptView{}
	for _, result := range results {
		view := scriptView{Line: result.Line}
		if result.Err != nil {
			var accessErr *AccessError
			Expect(errors.As(result.Err, &accessErr)).To(BeTrue(), "%T: %v", result.Err, result.Err)
			Expect([]any{result.Analysis, result.Facts}).To(Equal([]any{(*analysis.Statement)(nil), SQLFacts{}}), "an unparsed statement carries no extraction")
			view.Class = accessErr.Class
		} else {
			projected, err := Facts(result.Analysis, "sqlserver")
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Facts).To(Equal(projected), "a statement's facts are those of its Analysis")
			view.Tables, view.Procs = result.Facts.Tables, result.Facts.Procedures
		}
		views = append(views, view)
	}
	return views
}

// tableModes is each statement as its line and the tables it touches with how.
func tableModes(results []StatementResult) []string {
	out := []string{}
	for _, view := range scriptViews(results) {
		line := fmt.Sprintf("%d:", view.Line)
		for _, table := range view.Tables {
			line += " " + table.Name + "/" + table.Mode
		}
		for _, proc := range view.Procs {
			line += " exec " + proc
		}
		if view.Class != "" {
			line += " unparsed " + view.Class
		}
		out = append(out, line)
	}
	return out
}

func script(definition string, opts ...Option) []StatementResult {
	results, err := ExtractScript(definition, "sqlserver", opts...)
	Expect(err).NotTo(HaveOccurred())
	return results
}

var _ = Describe("ExtractScript", func() {
	It("reads a body that parses as one block past its header and comments", func() {
		definition := `-- =============================================
-- Moves a policy to a new status; [dbo] brackets are identifiers here.
-- =============================================
CREATE PROCEDURE [dbo].[Update_PolicyStatus] @PolicyGUID varchar(36), @Status varchar(2)
AS
UPDATE [dbo].[AsPolicy] SET StatusCode = @Status WHERE PolicyGUID = @PolicyGUID`

		Expect(scriptViews(script(definition))).To(Equal([]scriptView{{
			Line: 6,
			Tables: []TableAccess{{Name: "AsPolicy", Mode: ModeWrite, Columns: []ColumnAccess{
				{Name: "StatusCode", Mode: ModeWrite}, {Name: "PolicyGUID", Mode: ModeRead},
			}, Parameters: []ParameterAccess{eq("PolicyGUID", "@PolicyGUID")}}},
		}}))
	})

	It("splits a body that does not parse whole at ; and GO, each statement on the line it starts", func() {
		definition := `CREATE PROCEDURE Close_Policy @PolicyGUID varchar(36) AS
UPDATE AsPolicy SET StatusCode = '09' WHERE PolicyGUID = @PolicyGUID;
MERGE INTO AsPolicyLog AS t USING AsPolicy AS s ON t.PolicyGUID = s.PolicyGUID WHEN MATCHED THEN UPDATE SET t.StatusCode = s.StatusCode;
GO
EXEC Notify_Closed @PolicyGUID`

		views := scriptViews(script(definition))

		Expect(views).To(HaveLen(3))
		Expect([]int{views[0].Line, views[1].Line, views[2].Line}).To(Equal([]int{2, 3, 5}))
		Expect(views[0].Tables).To(Equal([]TableAccess{{Name: "AsPolicy", Mode: ModeWrite, Columns: []ColumnAccess{
			{Name: "StatusCode", Mode: ModeWrite}, {Name: "PolicyGUID", Mode: ModeRead},
		}, Parameters: []ParameterAccess{eq("PolicyGUID", "@PolicyGUID")}}}))
		Expect(views[2].Procs).To(Equal([]string{"Notify_Closed"}))
	})

	It("reads the statements a BEGIN/END and TRY/CATCH block holds, passing over session SET options", func() {
		definition := `CREATE   PROCEDURE [dbo].[Update_PlanStatus]

@PLANSLICEGUID varchar(256), @BUSINESSSTATUSCODE varchar(36)
AS
BEGIN
    SET NOCOUNT ON;
    BEGIN TRY
UPDATE AsPlan
SET BUSINESSSTATUSCODE = @BUSINESSSTATUSCODE
WHERE PLANSLICEGUID = @PLANSLICEGUID;
SELECT 1
END TRY
BEGIN CATCH
        SELECT ERROR_NUMBER(), ERROR_MESSAGE();
    END CATCH
END`

		results := script(definition)

		Expect(tableModes(results)).To(Equal([]string{"8: AsPlan/write", "11:", "14:"}))
		Expect(scriptViews(results)[0].Tables[0].Columns).To(Equal([]ColumnAccess{
			{Name: "BUSINESSSTATUSCODE", Mode: ModeWrite}, {Name: "PLANSLICEGUID", Mode: ModeRead},
		}))
	})

	It("splits statements written one after another without semicolons, keeping an INSERT … SELECT whole", func() {
		definition := `CREATE PROCEDURE [dbo].[Manage_RateGroup]
@RateGroupGUID uniqueidentifier,
@Name nvarchar(100)
AS

SET NOCOUNT ON

BEGIN TRANSACTION
INSERT INTO AsRateGroup(RateGroupGUID, RateDescription)
VALUES(@RateGroupGUID, @Name)
INSERT INTO AsRate(RateGroupGUID, Rate)
SELECT RateGroupGUID, 0 FROM AsRateGroup WHERE RateGroupGUID = @RateGroupGUID
UPDATE AsRateGroup
SET RateDescription = @Name
WHERE RateGroupGUID = @RateGroupGUID
COMMIT

SELECT @Name`

		Expect(tableModes(script(definition))).To(Equal([]string{
			"9: AsRateGroup/write", "11: AsRate/write AsRateGroup/read", "13: AsRateGroup/write", "18:",
		}))
	})

	It("reads an IF condition's subquery, keeps a CASE's END inside its statement, and splits at ELSE", func() {
		definition := `CREATE PROCEDURE Settle_Policy @PolicyGUID varchar(36) AS
IF EXISTS (SELECT 1 FROM AsPolicy WHERE PolicyGUID = @PolicyGUID)
BEGIN
  UPDATE AsSegment SET Amount = CASE WHEN Amount > 0 THEN Amount ELSE 0 END WHERE PolicyGUID = @PolicyGUID
END
ELSE
  EXEC Notify_Missing @PolicyGUID`

		Expect(tableModes(script(definition))).To(Equal([]string{
			"2: AsPolicy/read", "4: AsSegment/write", "7: exec Notify_Missing",
		}))
	})

	It("reads a scalar function's body past its RETURNS clause, its RETURN read as the expression it returns", func() {
		definition := `CREATE FUNCTION [dbo].[fn_PlanStatus] (@PlanGUID varchar(36))
RETURNS varchar(2)
AS
BEGIN
    DECLARE @Status varchar(2)
    SELECT @Status = BUSINESSSTATUSCODE FROM AsPlan WHERE PLANGUID = @PlanGUID
    IF @Status IS NULL
        RETURN (SELECT TOP 1 StatusCode FROM AsPolicy WHERE PlanGUID = @PlanGUID)
    RETURN @Status
END`

		Expect(tableModes(script(definition))).To(Equal([]string{
			"5:", "6: AsPlan/read", "7:", "8: AsPolicy/read", "9:",
		}))
	})

	It("reads an inline table-valued function's RETURN query, parenthesised or not", func() {
		parenthesised := `CREATE FUNCTION dbo.fn_SchemeMembers (@SchemeGUID varchar(36))
RETURNS TABLE
AS
RETURN (
    SELECT p.PolicyGUID, s.Amount
    FROM AsPolicy p JOIN AsSegment s ON s.PolicyGUID = p.PolicyGUID
    WHERE p.GroupCustomerGUID = @SchemeGUID
)`
		bare := "CREATE FUNCTION dbo.fn_Plans() RETURNS TABLE WITH SCHEMABINDING AS RETURN SELECT PlanGUID FROM dbo.AsPlan"

		results := script(parenthesised)

		Expect(tableModes(results)).To(Equal([]string{"4: AsPolicy/read AsSegment/read"}))
		Expect(scriptViews(results)[0].Tables[0].Columns).To(ContainElement(ColumnAccess{Name: "GroupCustomerGUID", Mode: ModeRead}))
		Expect(tableModes(script(bare))).To(Equal([]string{"1: AsPlan/read"}))
	})

	It("reads a multi-statement table-valued function, its table variable local and its bare RETURN touching nothing", func() {
		definition := `CREATE FUNCTION dbo.fn_Premiums (@PolicyGUID varchar(36))
RETURNS @Premiums TABLE (SegmentGUID varchar(36), Amount decimal(18, 2))
AS
BEGIN
    INSERT INTO @Premiums (SegmentGUID, Amount)
    SELECT SegmentGUID, Amount FROM AsSegment WHERE PolicyGUID = @PolicyGUID
    RETURN
END`

		Expect(tableModes(script(definition))).To(Equal([]string{"5: AsSegment/read", "7:"}))
	})

	It("names a statement that does not parse by its class, and a blank body as one empty statement", func() {
		broken := scriptViews(script("CREATE PROCEDURE Broken AS\nSELECT FROM WHERE ("))
		empty := scriptViews(script("CREATE PROCEDURE Nothing AS\n"))

		Expect([]scriptView{broken[0], empty[0]}).To(Equal([]scriptView{
			{Line: 2, Class: ClassParse}, {Line: 2, Class: ClassEmpty},
		}))
	})

	It("keeps reading the statements after one that does not parse", func() {
		definition := "CREATE PROCEDURE dbo.Mixed AS\nUPDATE AsPlan SET StatusCode = '01';\nSELECT FROM WHERE (;\nEXEC audit.Log_PlanStatus"

		Expect(tableModes(script(definition))).To(Equal([]string{
			"2: AsPlan/write", "3: unparsed " + ClassParse, "4: exec audit.Log_PlanStatus",
		}))
	})

	It("keeps each statement's text as written, comments blanked", func() {
		results := script("CREATE PROCEDURE dbo.Under_Test AS\nUPDATE AsPolicy   -- close it\n   SET StatusCode = '09'\nSELECT PolicyGUID FROM AsPolicy")

		Expect([]string{results[0].Text, results[1].Text}).To(Equal([]string{
			"UPDATE AsPolicy" + strings.Repeat(" ", len("   -- close it")) + "\n   SET StatusCode = '09'", "SELECT PolicyGUID FROM AsPolicy",
		}))
	})

	It("reads every GO batch of a deployment script past the CREATE header it opens with", func() {
		definition := `/****** Object:  StoredProcedure [dbo].[Update_ClassGroup] ******/
SET ANSI_NULLS ON
GO
CREATE OR ALTER   PROCEDURE [dbo].[Update_ClassGroup]
@ClassGroupGUID uniqueidentifier
--@EffectiveTo datetime
AS
BEGIN
UPDATE [dbo].[ASCLASSGROUP] SET [BUSINESSSTATUSCODE] = 'Active' WHERE [CLASSGROUPGUID] = @ClassGroupGUID
END
GO
CREATE FUNCTION dbo.fn_Groups() RETURNS TABLE AS RETURN SELECT CLASSGROUPGUID FROM ASCLASSGROUP`

		Expect(tableModes(script(definition))).To(Equal([]string{"9: ASCLASSGROUP/write", "12: ASCLASSGROUP/read"}))
	})

	It("refuses a dialect it cannot split, reading no statement", func() {
		results, err := ExtractScript("CREATE FUNCTION f() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql", "postgres")

		Expect(results).To(BeNil())
		configurationError(err, `dialect "postgres"`)
	})

	It("refuses a placeholder expression, since a script is read as stored", func() {
		_, err := ExtractScript("SELECT 1", "sqlserver", WithPlaceholder(regexp.MustCompile(`\[(\w+)\]`)))

		configurationError(err, "WithPlaceholder")
	})

	It("names the fields each statement's EAV table is looked up by", func() {
		results := script("CREATE PROCEDURE dbo.Set_Number AS\nUPDATE AsPolicyField SET TextValue = '1' WHERE FieldName = 'SchemeNumber'",
			WithEAV(EAVTable{Table: "AsPolicyField", KeyColumn: "FieldName", Entity: "Policy"}))

		Expect(results[0].Facts.Tables[0].Fields).To(Equal([]FieldAccess{{Entity: "Policy", Name: "SchemeNumber"}}))
	})

	It("hands every caller its own copy of a memoised statement", func() {
		const definition = "CREATE PROCEDURE dbo.Close AS\nUPDATE AsPolicy SET StatusCode = '09' WHERE PolicyGUID = '1'"
		first := script(definition)
		first[0].Facts.Tables[0].Name = "Mutated"
		first[0].Facts.Tables[0].Filters["PolicyGUID"][0] = "Mutated"
		first[0].Analysis.Events = nil

		second := script(definition)

		Expect(tableModes(second)).To(Equal([]string{"2: AsPolicy/write"}))
		Expect(second[0].Facts.Tables[0].Filters).To(Equal(map[string][]string{"PolicyGUID": {"1"}}))
	})
})

// procedure wraps body lines in a procedure header, so the first body line is
// line 2 of the definition.
func procedure(body string) string {
	return "CREATE PROCEDURE dbo.Under_Test @PolicyGUID varchar(36) AS\n" + body
}

var _ = Describe("ExtractScript T-SQL statements", func() {
	DescribeTable("reads each statement for the data it touches, a data-free one as parsed with none",
		func(body string, want []string) {
			Expect(tableModes(script(procedure(body)))).To(Equal(want))
		},
		Entry("MERGE without INTO writes its target and reads its source",
			"MERGE AsPolicyLog AS t USING AsPolicy AS s ON t.PolicyGUID = s.PolicyGUID WHEN MATCHED THEN UPDATE SET t.StatusCode = s.StatusCode;",
			[]string{"2: AsPolicyLog/write AsPolicy/read"}),
		Entry("SELECT assigning system functions to variables reads nothing",
			"SELECT @Rows = @@ROWCOUNT, @Error = @@ERROR",
			[]string{"2:"}),
		Entry("a single-line IF … GOTO reads its condition",
			"IF @@ERROR <> 0 GOTO Failed\nIF NOT EXISTS (SELECT 1 FROM AsClient WHERE ClientGUID = @PolicyGUID) GOTO Failed",
			[]string{"2:", "3: AsClient/read"}),
		Entry("UPDATE STATISTICS touches no data, and the UPDATE after it is still read",
			"UPDATE STATISTICS AsCycle\nUPDATE AsCycle SET StatusCode = '01' WHERE CycleGUID = @PolicyGUID",
			[]string{"2:", "3: AsCycle/write"}),
		Entry("PRINT, RAISERROR and THROW read only what their arguments read",
			"PRINT 'closed ' + @PolicyGUID\nRAISERROR ('Close failed for %s', 16, 1, @PolicyGUID) WITH NOWAIT\nTHROW 50002, N'Close failed', 1;\nPRINT (SELECT COUNT(*) FROM AsPolicyLog)",
			[]string{"2:", "3:", "4:", "5: AsPolicyLog/read"}),
		Entry("a bare THROW rethrows and reads nothing",
			"BEGIN TRY\nDELETE FROM AsPolicyLog WHERE PolicyGUID = @PolicyGUID\nEND TRY\nBEGIN CATCH\nTHROW;\nEND CATCH",
			[]string{"3: AsPolicyLog/write", "6:"}),
		Entry("a cursor's DECLARE reads its query, and OPEN, FETCH, CLOSE and DEALLOCATE touch no data",
			"DECLARE policies CURSOR LOCAL FAST_FORWARD FOR SELECT PolicyGUID FROM AsPolicy WHERE StatusCode = '08' FOR READ ONLY\nOPEN policies\nFETCH NEXT FROM policies INTO\n  @PolicyGUID\nWHILE @@FETCH_STATUS = 0\nBEGIN\n  UPDATE AsPolicy SET StatusCode = '09' WHERE PolicyGUID = @PolicyGUID\n  FETCH NEXT FROM policies INTO @PolicyGUID\nEND\nCLOSE policies;\nDEALLOCATE policies;",
			[]string{"2: AsPolicy/read", "3:", "4:", "6:", "8: AsPolicy/write", "9:", "11:", "12:"}),
		Entry("a cursor variable SET to a CURSOR reads its query",
			"SET @Locks = CURSOR FORWARD_ONLY STATIC FOR\n  SELECT EntityGUID FROM AsEntityLock WHERE LockGUID = @PolicyGUID\nOPEN @Locks;\nFETCH NEXT FROM @Locks",
			[]string{"2: AsEntityLock/read", "4:", "5:"}),
		Entry("a label, GOTO, BREAK, CONTINUE and a bare RETURN touch no data",
			"WHILE 1 = 1\nBEGIN\n  BREAK\n  CONTINUE\nEND\nGOTO Done\nRETURN\nDone:\n  SELECT StatusCode FROM AsPolicy",
			[]string{"2:", "4:", "5:", "7:", "8:", "9:", "10: AsPolicy/read"}),
		Entry("a named transaction's BEGIN, COMMIT and ROLLBACK end no statement of their own",
			"BEGIN TRANSACTION CloseScheme\nUPDATE AsPolicy SET StatusCode = '09' WHERE PolicyGUID = @PolicyGUID\nCOMMIT TRAN CloseScheme\nROLLBACK TRANSACTION CloseScheme",
			[]string{"3: AsPolicy/write"}),
		Entry("a transaction name is never the statement on the next line",
			"BEGIN TRANSACTION\nDELETE FROM AsPolicyLog WHERE PolicyGUID = @PolicyGUID\nCOMMIT",
			[]string{"3: AsPolicyLog/write"}),
		Entry("WAITFOR and EXECUTE AS touch no data",
			"WAITFOR DELAY '00:00:01'\nEXECUTE AS CALLER;\nREVERT;",
			[]string{"2:", "3:", "4:"}),
	)

	It("reports a data-free opening followed by a statement on its line as unparsed, never as data-free", func() {
		results := script(procedure("CLOSE policies DELETE FROM AsPolicyLog"))

		Expect(results).To(HaveLen(1))
		Expect(results[0].Err).To(BeAssignableToTypeOf(&AccessError{}))
	})

	It("reads a function header's WITH EXECUTE AS as part of the header", func() {
		definition := "CREATE FUNCTION dbo.fn_Count()\nRETURNS int\nWITH EXECUTE AS N'dbo'\nAS\nBEGIN\n  RETURN (SELECT COUNT(*) FROM AsPolicy)\nEND"

		Expect(tableModes(script(definition))).To(Equal([]string{"6: AsPolicy/read"}))
	})
})

var _ = Describe("BlankComments", func() {
	It("blanks line and block comments outside strings, keeping newlines and offsets", func() {
		sql := "SELECT 1 -- note\n/* a\nb */ SELECT '--kept' FROM T"

		blanked := BlankComments(sql)

		Expect(blanked).To(Equal("SELECT 1 " + strings.Repeat(" ", len("-- note")) + "\n" + strings.Repeat(" ", len("/* a")) + "\n" +
			strings.Repeat(" ", len("b */")) + " SELECT '--kept' FROM T"))
		Expect(len(blanked)).To(Equal(len(sql)))
		Expect(strings.Count(blanked, "\n")).To(Equal(strings.Count(sql, "\n")))
	})
})
