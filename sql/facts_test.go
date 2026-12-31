package sql

import (
	"errors"
	"regexp"

	"github.com/flanksource/sqlglot-go/sqlglot"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// bracketPlaceholder is a template placeholder written [Name] or
// [Entity:Field], the name being what the brackets hold.
var bracketPlaceholder = regexp.MustCompile(`\[\s*([^\[\]\s][^\[\]]*?)\s*\]`)

func readTable(name string, columns ...ColumnAccess) TableAccess {
	return TableAccess{Name: name, Mode: ModeRead, Columns: columns}
}

func withFilters(table TableAccess, filters map[string][]string) TableAccess {
	table.Filters = filters
	return table
}

func withParameters(table TableAccess, parameters ...ParameterAccess) TableAccess {
	table.Parameters = parameters
	return table
}

func eq(column, parameter string) ParameterAccess {
	return ParameterAccess{Column: column, Parameter: parameter, Op: ParameterOpEq}
}

func in(column, parameter string) ParameterAccess {
	return ParameterAccess{Column: column, Parameter: parameter, Op: ParameterOpIn}
}

func readColumn(name string) ColumnAccess  { return ColumnAccess{Name: name, Mode: ModeRead} }
func writeColumn(name string) ColumnAccess { return ColumnAccess{Name: name, Mode: ModeWrite} }

func bracketFacts(query string, opts ...Option) (SQLFacts, error) {
	return ExtractFacts(query, "sqlserver", append([]Option{WithPlaceholder(bracketPlaceholder)}, opts...)...)
}

var _ = Describe("ExtractFacts", func() {
	DescribeTable("preserves DB_NAME function references for linting",
		func(query string, want SQLFacts) {
			facts, err := bracketFacts(query)
			Expect(err).NotTo(HaveOccurred())
			Expect(facts).To(Equal(want))
		},
		Entry("current database", "SELECT DB_NAME()", SQLFacts{Result: &QueryResult{Function: "DB_NAME"}, Functions: []string{"DB_NAME"}}),
		Entry("nested and repeated mixed-case calls", "SELECT SUBSTRING(db_name(), 5, 2), DB_NAME()", SQLFacts{Functions: []string{"DB_NAME"}}),
		Entry("database id argument", "SELECT DB_NAME(1)", SQLFacts{Result: &QueryResult{Function: "DB_NAME"}, Functions: []string{"DB_NAME"}}),
		Entry("text and comments are not calls", "SELECT 'DB_NAME()' /* DB_NAME() */", SQLFacts{}),
	)

	DescribeTable("projects the tables, columns, procedures, functions and placeholders a query touches",
		func(query string, want SQLFacts) {
			facts, err := bracketFacts(query)
			Expect(err).NotTo(HaveOccurred())
			Expect(facts).To(Equal(want))
		},
		Entry("a JOIN resolves aliases; quoted and bare placeholders are values",
			"SELECT p.PolicyNumber, s.Amount FROM AsPolicy p WITH (NOLOCK) JOIN AsSegment s ON s.PolicyGUID = p.PolicyGUID WHERE p.PolicyGUID = '[PolicyGUID]' AND s.Amount > [Policy:Amount]",
			SQLFacts{
				Tables: []TableAccess{
					readTable("AsPolicy", readColumn("PolicyNumber"), readColumn("PolicyGUID")),
					readTable("AsSegment", readColumn("Amount"), readColumn("PolicyGUID")),
				},
				Placeholders: []string{"PolicyGUID", "Policy:Amount"},
			}),
		Entry("a placeholder inside a longer string literal stays a value, and repeats are listed once",
			"SELECT ClientGUID FROM AsClient WHERE LastName LIKE '%[Name]%' OR FirstName = '[Name]'",
			SQLFacts{Result: &QueryResult{Column: "ClientGUID", Table: "AsClient"},
				Tables:       []TableAccess{readTable("AsClient", readColumn("ClientGUID"), readColumn("LastName"), readColumn("FirstName"))},
				Placeholders: []string{"Name"},
			}),
		Entry("a bare placeholder written against a keyword stays a separate value",
			"SELECT TextValue FROM AsRequirementResultField WHERE RequirementResultGUID=[GUID]and FieldName='NewOffer'",
			SQLFacts{Result: &QueryResult{Column: "TextValue", Table: "AsRequirementResultField", Simple: true},
				Tables: []TableAccess{withParameters(withFilters(readTable("AsRequirementResultField", readColumn("TextValue"), readColumn("RequirementResultGUID"), readColumn("FieldName")),
					map[string][]string{"FieldName": {"NewOffer"}}), eq("RequirementResultGUID", "GUID"))},
				Placeholders: []string{"GUID"},
			}),
		Entry("a quoted placeholder is no literal filter",
			"SELECT textValue FROM AsPolicyField WHERE FieldName='SignatureLocation' AND PolicyGUID = '[PolicyGUID]'",
			SQLFacts{Result: &QueryResult{Column: "textValue", Table: "AsPolicyField", Simple: true},
				Tables: []TableAccess{withFilters(readTable("AsPolicyField", readColumn("textValue"), readColumn("FieldName"), readColumn("PolicyGUID")),
					map[string][]string{"FieldName": {"SignatureLocation"}})},
				Placeholders: []string{"PolicyGUID"},
			}),
		Entry("IN over literals filters by each, and a JOIN ON literal filters the joined table",
			"SELECT f.TextValue FROM AsSegment s JOIN AsSegmentField f ON f.SegmentGUID = s.SegmentGUID AND f.FIELDNAME IN ('A','B') WHERE s.StatusCode = '01'",
			SQLFacts{Result: &QueryResult{Column: "TextValue", Table: "AsSegmentField"}, Tables: []TableAccess{
				withFilters(readTable("AsSegment", readColumn("SegmentGUID"), readColumn("StatusCode")), map[string][]string{"StatusCode": {"01"}}),
				withFilters(readTable("AsSegmentField", readColumn("TextValue"), readColumn("SegmentGUID"), readColumn("FIELDNAME")), map[string][]string{"FIELDNAME": {"A", "B"}}),
			}}),
		Entry("a scalar UDF and a table-valued function are functions, apart from procedures",
			"SELECT dbo.fncProductionMonthEnd(f.DateValue) FROM dbo.fncPolicySuspenses('[PolicyGUID]') f",
			SQLFacts{Result: &QueryResult{Function: "dbo.fncProductionMonthEnd"}, Functions: []string{"fncPolicySuspenses", "fncProductionMonthEnd"}, Placeholders: []string{"PolicyGUID"}}),
		Entry("dbo is the default schema and is dropped; any other schema is kept",
			"SELECT a.PlanName FROM dbo.AsPlan a JOIN audit.AsPlanLog l ON l.PlanGUID = a.PlanGUID",
			SQLFacts{Result: &QueryResult{Column: "PlanName", Table: "AsPlan"}, Tables: []TableAccess{
				readTable("AsPlan", readColumn("PlanName"), readColumn("PlanGUID")),
				readTable("audit.AsPlanLog", readColumn("PlanGUID")),
			}}),
		Entry("an UPDATE writes its target and reads its WHERE columns",
			"UPDATE dbo.AsPolicy SET StatusCode = '08' WHERE PolicyGUID = '[PolicyGUID]'",
			SQLFacts{
				Tables:       []TableAccess{{Name: "AsPolicy", Mode: ModeWrite, Columns: []ColumnAccess{writeColumn("StatusCode"), readColumn("PolicyGUID")}}},
				Placeholders: []string{"PolicyGUID"},
			}),
		Entry("an EXEC with an OUTPUT argument calls the procedure",
			"DECLARE @Error INT; EXEC dbo.Update_ClassGroup '[ClassGroupGUID]', @Error = @Error OUTPUT; SELECT @Error",
			SQLFacts{Calls: []ProcedureCall{{Name: "Update_ClassGroup", Arguments: []Argument{{Value: new("?")}, {Name: "Error", Value: new("@Error OUTPUT")}}}}, Procedures: []string{"Update_ClassGroup"}, Placeholders: []string{"ClassGroupGUID"}}),
		Entry("a CTE named like a table reads only its underlying tables",
			"WITH AsClient AS (SELECT r.ClientGUID FROM AsRole r WHERE r.PolicyGUID = '[PolicyGUID]') SELECT ClientGUID FROM AsClient",
			SQLFacts{Result: &QueryResult{Column: "ClientGUID", Table: "AsRole"},
				Tables:       []TableAccess{readTable("AsRole", readColumn("ClientGUID"), readColumn("PolicyGUID"))},
				Placeholders: []string{"PolicyGUID"},
			}),
		Entry("a placeholder in a comment is not one",
			"SELECT StatusCode FROM AsPolicy -- WHERE PolicyGUID = [PolicyGUID]",
			SQLFacts{Result: &QueryResult{Column: "StatusCode", Table: "AsPolicy", Simple: true}, Tables: []TableAccess{readTable("AsPolicy", readColumn("StatusCode"))}}),
	)

	DescribeTable("refuses what it cannot account for with a typed error naming the class, still listing the placeholders",
		func(query, class string, placeholders []string) {
			facts, err := bracketFacts(query)
			var accessErr *AccessError
			Expect(errors.As(err, &accessErr)).To(BeTrue(), "error %v", err)
			Expect(accessErr.Class).To(Equal(class))
			Expect(facts).To(Equal(SQLFacts{Placeholders: placeholders}))
		},
		Entry("a placeholder naming the table", "SELECT * FROM [TableName] WHERE x = [Policy:PolicyGUID]", ClassPlaceholderIdentifier, []string{"TableName", "Policy:PolicyGUID"}),
		Entry("a placeholder qualifying a column", "SELECT [Alias].Amount FROM AsPolicy", ClassPlaceholderIdentifier, []string{"Alias"}),
		Entry("a placeholder naming the procedure", "EXEC [ProcName] 1", ClassPlaceholderIdentifier, []string{"ProcName"}),
		Entry("an opaque command", "GRANT SELECT ON AsPolicy TO someone AS dbo", "unsupported: Command", nil),
		Entry("a blank body", "  \n\t ", ClassEmpty, nil),
		Entry("text that does not parse", "SELECT FROM WHERE ( '[Client:DateOfBirth]'", ClassParse, []string{"Client:DateOfBirth"}),
		Entry("a schema change, which accesses no data", "CREATE TABLE AsAudit (AuditGUID varchar(36))", ClassParse, nil),
	)

	DescribeTable("tells SQL the generator cannot write from SQL that does not parse",
		func(dialect, query, class, detail string) {
			_, err := ExtractFacts(query, dialect)
			var accessErr *AccessError
			Expect(errors.As(err, &accessErr)).To(BeTrue(), "error %v", err)
			Expect(accessErr.Class).To(Equal(class))
			Expect(accessErr.Detail).To(ContainSubstring(detail))
			Expect(errors.Is(err, sqlglot.ErrGenerate)).To(BeTrue())
		},
		Entry("a T-SQL function", "sqlserver", "SELECT JSON_ARRAYAGG(LastName) FROM AsClient", "unsupported: JSONArrayAgg", "cannot generate SQL"),
		Entry("a T-SQL function in a WHERE", "sqlserver", "SELECT LastName FROM AsClient WHERE JSON_ARRAYAGG(LastName) IS NULL", "unsupported: JSONArrayAgg", "render WHERE"),
		Entry("an Oracle function, which only the server can say it does not have", "sqlserver", "SELECT TO_CHAR(DateOfDeath) FROM AsClient", "unsupported: ToChar", "cannot generate SQL"),
		Entry("another dialect", "postgres", "SELECT DECODE(a, 1, 2) FROM example", "unsupported: DecodeCase", "cannot generate SQL"),
	)

	It("reads brackets as quoted identifiers when no placeholder is configured", func() {
		facts, err := ExtractFacts("SELECT [StatusCode] FROM [dbo].[AsPolicy]", "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		Expect(facts).To(Equal(SQLFacts{Result: &QueryResult{Column: "StatusCode", Table: "AsPolicy", Simple: true}, Tables: []TableAccess{readTable("AsPolicy", readColumn("StatusCode"))}}))
	})

	It("takes any placeholder syntax, naming each by its first group", func() {
		mustache := regexp.MustCompile(`\{\{\s*(\w+)\s*\}\}`)
		facts, err := ExtractFacts("SELECT StatusCode FROM AsPolicy WHERE PolicyGUID = {{policy}} AND PlanGUID = '{{ plan }}'", "sqlserver", WithPlaceholder(mustache))
		Expect(err).NotTo(HaveOccurred())
		Expect(facts).To(Equal(SQLFacts{Result: &QueryResult{Column: "StatusCode", Table: "AsPolicy", Simple: true},
			Tables:       []TableAccess{withParameters(readTable("AsPolicy", readColumn("StatusCode"), readColumn("PolicyGUID"), readColumn("PlanGUID")), eq("PolicyGUID", "policy"))},
			Placeholders: []string{"policy", "plan"},
		}))
	})

	It("places a column qualified in another case on the table the FROM names", func() {
		facts, err := bracketFacts("SELECT ASPOLICY.StatusCode FROM AsPolicy WHERE aspolicy.PolicyGUID = '[PolicyGUID]'")
		Expect(err).NotTo(HaveOccurred())
		Expect(facts.Tables).To(Equal([]TableAccess{readTable("AsPolicy", readColumn("StatusCode"), readColumn("PolicyGUID"))}))
	})

	It("hands every caller its own copy of a memoised result", func() {
		const query = "SELECT p.StatusCode, dbo.fnAge(p.IssueDate) FROM AsPolicy p WHERE p.PolicyGUID = '[PolicyGUID]' AND p.StatusCode = '08' AND p.PlanGUID = [PlanGUID]"
		first, err := bracketFacts(query)
		Expect(err).NotTo(HaveOccurred())
		first.Tables[0].Name = "Mutated"
		first.Tables[0].Columns[0].Name = "Mutated"
		first.Tables[0].Filters["StatusCode"][0] = "Mutated"
		first.Tables[0].Filters["Added"] = []string{"Mutated"}
		first.Tables[0].Parameters[0].Parameter = "Mutated"
		first.Functions[0] = "Mutated"
		first.Placeholders[0] = "Mutated"

		second, err := bracketFacts(query)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(Equal(SQLFacts{
			Tables: []TableAccess{withParameters(withFilters(readTable("AsPolicy", readColumn("StatusCode"), readColumn("IssueDate"), readColumn("PolicyGUID"), readColumn("PlanGUID")),
				map[string][]string{"StatusCode": {"08"}}), eq("PlanGUID", "PlanGUID"))},
			Functions:    []string{"fnAge"},
			Placeholders: []string{"PolicyGUID", "PlanGUID"},
		}))
	})

	It("keys the memo by the normalised text, so placeholders and the parameters they name still come from each query", func() {
		a, err := bracketFacts("SELECT StatusCode FROM AsPolicy WHERE PolicyGUID = [A]")
		Expect(err).NotTo(HaveOccurred())
		b, err := bracketFacts("SELECT StatusCode FROM AsPolicy WHERE PolicyGUID = [B]")
		Expect(err).NotTo(HaveOccurred())
		Expect([][]string{a.Placeholders, b.Placeholders}).To(Equal([][]string{{"A"}, {"B"}}))
		Expect([][]ParameterAccess{a.Tables[0].Parameters, b.Tables[0].Parameters}).To(Equal([][]ParameterAccess{
			{eq("PolicyGUID", "A")}, {eq("PolicyGUID", "B")}}))
	})

	It("reads a table's filter values by column, ignoring the column's case", func() {
		table := withFilters(readTable("AsPolicyField"), map[string][]string{"FieldName": {"B", "A"}, "FIELDNAME": {"C", "A"}})
		Expect(table.FilterValues("fieldname")).To(Equal([]string{"C", "A", "B"}), "spellings in sorted order, each value once")
		Expect(table.FilterValues("PolicyGUID")).To(BeEmpty())
	})
})

var _ = Describe("parameter facts", func() {
	DescribeTable("names the parameter each column is compared with, never as a literal filter",
		func(query string, opts []Option, want []TableAccess) {
			facts, err := ExtractFacts(query, "sqlserver", opts...)
			Expect(err).NotTo(HaveOccurred())
			Expect(facts.Tables).To(Equal(want))
		},
		Entry("an equality either way round, by the parameter as written",
			"SELECT TextValue FROM AsPolicyField WHERE PolicyGUID = @p1 AND @p2 = FieldName", nil,
			[]TableAccess{withParameters(readTable("AsPolicyField", readColumn("TextValue"), readColumn("PolicyGUID"), readColumn("FieldName")),
				eq("PolicyGUID", "@p1"), eq("FieldName", "@p2"))}),
		Entry("an IN gives one entry per parameter",
			"SELECT TextValue FROM AsPolicyField WHERE FieldName IN (@p1, @p2)", nil,
			[]TableAccess{withParameters(readTable("AsPolicyField", readColumn("TextValue"), readColumn("FieldName")),
				in("FieldName", "@p1"), in("FieldName", "@p2"))}),
		Entry("an aliased JOIN ON column names the joined table",
			"SELECT p.PolicyNumber FROM AsPolicy p JOIN AsPolicyField f ON f.PolicyGUID = p.PolicyGUID AND f.FieldName = @p1", nil,
			[]TableAccess{readTable("AsPolicy", readColumn("PolicyNumber"), readColumn("PolicyGUID")),
				withParameters(readTable("AsPolicyField", readColumn("PolicyGUID"), readColumn("FieldName")), eq("FieldName", "@p1"))}),
		Entry("a bare placeholder is named by the placeholder, not its bind variable",
			"SELECT TextValue FROM AsPolicyField WHERE FieldName = 'A' AND PolicyGUID = [Policy:PolicyGUID]", []Option{WithPlaceholder(bracketPlaceholder)},
			[]TableAccess{withParameters(withFilters(readTable("AsPolicyField", readColumn("TextValue"), readColumn("FieldName"), readColumn("PolicyGUID")),
				map[string][]string{"FieldName": {"A"}}), eq("PolicyGUID", "Policy:PolicyGUID"))}),
		Entry("a quoted placeholder is a literal holding a run-time value: no parameter, no literal filter",
			"SELECT TextValue FROM AsPolicyField WHERE FieldName = 'A' AND PolicyGUID = '[PolicyGUID]'", []Option{WithPlaceholder(bracketPlaceholder)},
			[]TableAccess{withFilters(readTable("AsPolicyField", readColumn("TextValue"), readColumn("FieldName"), readColumn("PolicyGUID")),
				map[string][]string{"FieldName": {"A"}})}),
		Entry("WithQuotedPlaceholdersAsParameters binds a quoted placeholder, quotes included, sharing the bare one's variable",
			"SELECT TextValue FROM AsPolicyField WHERE FieldName = 'A' AND PolicyGUID = '[PolicyGUID]' AND ClientGUID IN ([PolicyGUID], '[ClientGUID]')",
			[]Option{WithPlaceholder(bracketPlaceholder), WithQuotedPlaceholdersAsParameters()},
			[]TableAccess{withParameters(withFilters(readTable("AsPolicyField", readColumn("TextValue"), readColumn("FieldName"), readColumn("PolicyGUID"), readColumn("ClientGUID")),
				map[string][]string{"FieldName": {"A"}}), eq("PolicyGUID", "PolicyGUID"), in("ClientGUID", "PolicyGUID"), in("ClientGUID", "ClientGUID"))}),
		Entry("WithQuotedPlaceholdersAsParameters keeps a placeholder inside a longer literal a literal",
			"SELECT TextValue FROM AsPolicyField WHERE FieldName = 'A[Suffix]' AND OptionText = 'it''[X]' AND TextValue LIKE '%[Name]%'",
			[]Option{WithPlaceholder(bracketPlaceholder), WithQuotedPlaceholdersAsParameters()},
			[]TableAccess{readTable("AsPolicyField", readColumn("TextValue"), readColumn("FieldName"), readColumn("OptionText"))}),
	)
})

var _ = Describe("EAV field facts", func() {
	policyFields := WithEAV(EAVTable{Table: "AsPolicyField", KeyColumn: "FieldName", Entity: "Policy"})

	DescribeTable("names the fields an EAV table is looked up by, one per literal key",
		func(query string, want []TableAccess) {
			facts, err := bracketFacts(query, policyFields)
			Expect(err).NotTo(HaveOccurred())
			Expect(facts.Tables).To(Equal(want))
		},
		Entry("a read filtered by a literal key, the table matched ignoring case",
			"SELECT TextValue FROM ASPOLICYFIELD WHERE fieldname = 'SchemeNumber' AND PolicyGUID = '[PolicyGUID]'",
			[]TableAccess{{Name: "ASPOLICYFIELD", Mode: ModeRead,
				Columns: []ColumnAccess{readColumn("TextValue"), readColumn("fieldname"), readColumn("PolicyGUID")},
				Filters: map[string][]string{"fieldname": {"SchemeNumber"}},
				Fields:  []FieldAccess{{Entity: "Policy", Name: "SchemeNumber"}}}}),
		Entry("a write keyed by IN gives a field per value",
			"UPDATE AsPolicyField SET TextValue = 'x' WHERE FieldName IN ('A', 'B')",
			[]TableAccess{{Name: "AsPolicyField", Mode: ModeWrite,
				Columns: []ColumnAccess{writeColumn("TextValue"), readColumn("FieldName")},
				Filters: map[string][]string{"FieldName": {"A", "B"}},
				Fields:  []FieldAccess{{Entity: "Policy", Name: "A"}, {Entity: "Policy", Name: "B"}}}}),
		Entry("a key bound at run time names no field",
			"SELECT TextValue FROM AsPolicyField WHERE FieldName = '[Name]'",
			[]TableAccess{readTable("AsPolicyField", readColumn("TextValue"), readColumn("FieldName"))}),
		Entry("a table that is not configured names no field",
			"SELECT TextValue FROM AsRoleField WHERE FieldName = 'RoleNumber'",
			[]TableAccess{withFilters(readTable("AsRoleField", readColumn("TextValue"), readColumn("FieldName")), map[string][]string{"FieldName": {"RoleNumber"}})}),
	)

})

// configurationError asserts err is a plain error — a caller's configuration
// mistake — never an *AccessError naming something about the SQL.
func configurationError(err error, contains string) {
	Expect(err).To(MatchError(ContainSubstring(contains)))
	var accessErr *AccessError
	Expect(errors.As(err, &accessErr)).To(BeFalse(), "a configuration error is not an AccessError: %v", err)
}

var _ = Describe("configuration errors", func() {
	It("refuses an EAV table configured without a key column or entity", func() {
		_, err := bracketFacts("SELECT 1", WithEAV(EAVTable{Table: "AsPolicyField"}))
		configurationError(err, "AsPolicyField")
	})

	It("refuses a dialect with no known default schema", func() {
		_, err := ExtractFacts("SELECT 1", "mysql")
		configurationError(err, `"mysql"`)
	})

	It("refuses a placeholder expression that matches empty text", func() {
		_, err := ExtractFacts("SELECT 1", "sqlserver", WithPlaceholder(regexp.MustCompile(`x*`)))
		configurationError(err, "x*")
	})

	It("refuses a placeholder expression that matches empty text inside the query, before looping on it", func() {
		_, err := ExtractFacts("SELECT StatusCode FROM AsPolicy", "sqlserver", WithPlaceholder(regexp.MustCompile(`\b`)))
		configurationError(err, `\b`)
	})

	It("refuses a placeholder expression passed to Facts, which reads an extraction and no text", func() {
		u, err := analysis.Parse("SELECT StatusCode FROM AsPolicy", "sqlserver", nil)
		Expect(err).NotTo(HaveOccurred())

		_, err = Facts(u, "sqlserver", WithPlaceholder(bracketPlaceholder))
		configurationError(err, "WithPlaceholder")
	})

	It("refuses WithQuotedPlaceholdersAsParameters without a placeholder expression to find them by", func() {
		_, err := ExtractFacts("SELECT 1", "sqlserver", WithQuotedPlaceholdersAsParameters())
		configurationError(err, "WithQuotedPlaceholdersAsParameters")
	})

	It("keeps a match naming no placeholder, its name blank, as written", func() {
		blankName := regexp.MustCompile(`\[\s*([^\[\]]*?)\s*\]`)
		facts, err := ExtractFacts("SELECT StatusCode FROM AsPolicy WHERE Note = '[ ]'", "sqlserver", WithPlaceholder(blankName))

		Expect(err).NotTo(HaveOccurred())
		Expect(facts).To(Equal(SQLFacts{Result: &QueryResult{Column: "StatusCode", Table: "AsPolicy", Simple: true}, Tables: []TableAccess{withFilters(readTable("AsPolicy", readColumn("StatusCode"), readColumn("Note")),
			map[string][]string{"Note": {"[ ]"}})}}))
	})
})

var _ = Describe("ObjectName", func() {
	It("names an object as a body names it: the default schema dropped unless a catalog qualifies it, any other kept", func() {
		dbo, err := DefaultSchema("sqlserver")
		Expect(err).NotTo(HaveOccurred())
		public, err := DefaultSchema("postgres")
		Expect(err).NotTo(HaveOccurred())

		Expect([]string{
			ObjectName(dbo, "", "dbo", "Update_PlanStatus"), ObjectName(dbo, "", "DBO", "fn_Members"),
			ObjectName(dbo, "", "audit", "Log_PlanStatus"), ObjectName(dbo, "OIPA", "dbo", "AsPolicy"), ObjectName(public, "", "public", "members"),
		}).To(Equal([]string{"Update_PlanStatus", "fn_Members", "audit.Log_PlanStatus", "OIPA.dbo.AsPolicy", "members"}))
	})

	It("knows no default schema for a dialect it does not name one for", func() {
		_, err := DefaultSchema("mysql")
		configurationError(err, `"mysql"`)
	})
})
