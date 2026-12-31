package sql

import (
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// stubColumns describes tables by name (any schema), each with its columns.
type stubColumns struct {
	key    string
	tables map[string][]string
}

func (s stubColumns) Key() string { return s.key }

func (s stubColumns) Holds(_, _, table, column string) (bool, bool) {
	for name, columns := range s.tables {
		if !strings.EqualFold(name, table) {
			continue
		}
		for _, c := range columns {
			if strings.EqualFold(c, column) {
				return true, true
			}
		}
		return false, true
	}
	return false, false
}

var relationshipColumns = stubColumns{key: "relationships", tables: map[string][]string{
	"ASCLIENTRELATIONSHIP": {"PRIMARYCLIENTGUID", "SECONDARYCLIENTGUID", "PRIMARYRELATIONSHIPTYPE", "RECORDSTATUSCODE"},
	"AsClient":             {"ClientGUID", "TypeCode", "RECORDSTATUSCODE"},
	"AsPolicy":             {"PolicyGUID", "StatusCode"},
}}

// parametersByTable is each table's parameters, by table name.
func parametersByTable(facts SQLFacts) map[string][]ParameterAccess {
	out := map[string][]ParameterAccess{}
	for _, table := range facts.Tables {
		if len(table.Parameters) > 0 {
			out[table.Name] = table.Parameters
		}
	}
	return out
}

func notIn(column, parameter string) ParameterAccess {
	return ParameterAccess{Column: column, Parameter: parameter, Op: ParameterOpNotIn}
}

var _ = Describe("WithColumns", func() {
	const joined = `SELECT CR.PRIMARYCLIENTGUID FROM ASCLIENTRELATIONSHIP CR
		JOIN AsClient C ON C.ClientGUID = CR.PRIMARYCLIENTGUID AND C.TypeCode = @p1
		WHERE SECONDARYCLIENTGUID = @p2 AND PRIMARYRELATIONSHIPTYPE = @p3`

	DescribeTable("attributes a parameter compared with an unqualified column",
		func(query string, columns Columns, expected map[string][]ParameterAccess) {
			opts := []Option{}
			if columns != nil {
				opts = append(opts, WithColumns(columns))
			}
			facts, err := ExtractFacts(query, "sqlserver", opts...)
			Expect(err).NotTo(HaveOccurred())
			Expect(parametersByTable(facts)).To(Equal(expected))
		},
		Entry("not at all without Columns when the query joins two sources", joined, nil,
			map[string][]ParameterAccess{"AsClient": {eq("TypeCode", "@p1")}}),
		Entry("to the one joined source that holds it", joined, relationshipColumns,
			map[string][]ParameterAccess{
				"AsClient":             {eq("TypeCode", "@p1")},
				"ASCLIENTRELATIONSHIP": {eq("SECONDARYCLIENTGUID", "@p2"), eq("PRIMARYRELATIONSHIPTYPE", "@p3")},
			}),
		Entry("not at all when two joined sources hold it",
			`SELECT 1 FROM ASCLIENTRELATIONSHIP CR JOIN AsClient C ON C.ClientGUID = CR.PRIMARYCLIENTGUID WHERE RECORDSTATUSCODE = @p1`,
			relationshipColumns, map[string][]ParameterAccess{}),
		Entry("not at all when a joined source Columns does not describe might hold it",
			`SELECT 1 FROM ASCLIENTRELATIONSHIP CR JOIN OMUnknown U ON U.ClientGUID = CR.PRIMARYCLIENTGUID WHERE Flag = @p1`,
			relationshipColumns, map[string][]ParameterAccess{}),
		Entry("to the one that holds it even beside a source Columns does not describe",
			`SELECT 1 FROM ASCLIENTRELATIONSHIP CR JOIN OMUnknown U ON U.ClientGUID = CR.PRIMARYCLIENTGUID WHERE PRIMARYRELATIONSHIPTYPE = @p1`,
			relationshipColumns, map[string][]ParameterAccess{"ASCLIENTRELATIONSHIP": {eq("PRIMARYRELATIONSHIPTYPE", "@p1")}}),
		Entry("to a sole source Columns does not describe, as without Columns",
			`SELECT 1 FROM OMUnknown WHERE Flag = @p1`,
			relationshipColumns, map[string][]ParameterAccess{"OMUnknown": {eq("Flag", "@p1")}}),
		Entry("to the enclosing query's source when no inner source holds it (a correlated column)",
			`SELECT 1 FROM AsPolicy P WHERE EXISTS (SELECT 1 FROM AsClient C WHERE C.ClientGUID = P.PolicyGUID AND StatusCode = @p1)`,
			relationshipColumns, map[string][]ParameterAccess{"AsPolicy": {eq("StatusCode", "@p1")}}),
	)

	It("memoises facts per Columns key, so a query read without Columns keeps its own facts", func() {
		with, err := ExtractFacts(joined, "sqlserver", WithColumns(relationshipColumns))
		Expect(err).NotTo(HaveOccurred())
		without, err := ExtractFacts(joined, "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		other, err := ExtractFacts(joined, "sqlserver", WithColumns(stubColumns{key: "clients only", tables: map[string][]string{"AsClient": {"ClientGUID", "TypeCode"}}}))
		Expect(err).NotTo(HaveOccurred())
		Expect([]int{len(parametersByTable(with)), len(parametersByTable(without)), len(parametersByTable(other))}).To(Equal([]int{2, 1, 1}))
	})

	It("names the columns no table holds and the tables looked in, by their canonical names", func() {
		const query = `SELECT Flag FROM dbo.AsClient C WHERE EXISTS (SELECT 1 FROM ASCLIENTRELATIONSHIP CR WHERE Kind = [X] AND PRIMARYCLIENTGUID = ClientGUID)`
		read := func() SQLFacts {
			facts, err := ExtractFacts(query, "sqlserver", WithColumns(relationshipColumns), WithPlaceholder(regexp.MustCompile(`\[(\w+)\]`)))
			Expect(err).NotTo(HaveOccurred())
			return facts
		}
		expected := []UnknownColumn{{Name: "Flag", Tables: []string{"AsClient"}}, {Name: "Kind", Tables: []string{"ASCLIENTRELATIONSHIP", "AsClient"}}}
		first := read()
		Expect(first.UnknownColumns).To(ConsistOf(expected))
		first.UnknownColumns[0].Tables[0] = "changed"
		Expect(read().UnknownColumns).To(ConsistOf(expected))

		without, err := ExtractFacts("SELECT Flag FROM AsClient", "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		Expect(without.UnknownColumns).To(BeNil())
	})

	It("refuses a Columns with an empty key", func() {
		_, err := ExtractFacts("SELECT 1", "sqlserver", WithColumns(stubColumns{}))
		configurationError(err, "WithColumns")
	})

	It("is refused by ExtractScript", func() {
		_, err := ExtractScript("SELECT 1", "sqlserver", WithColumns(relationshipColumns))
		Expect(err).To(MatchError(ContainSubstring("WithColumns applies only to ExtractFacts")))
	})
})

var _ = Describe("NOT IN parameter filters", func() {
	It("records each parameter of a NOT IN by notIn, and no literal filter for its literals", func() {
		facts, err := ExtractFacts(`SELECT 1 FROM AsPolicy P WHERE P.StatusCode NOT IN (@p1, @p2, '99') AND P.PolicyGUID = @p3`, "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{parametersByTable(facts), facts.Tables[0].Filters}).To(Equal([]any{
			map[string][]ParameterAccess{"AsPolicy": {notIn("StatusCode", "@p1"), notIn("StatusCode", "@p2"), eq("PolicyGUID", "@p3")}},
			map[string][]string(nil),
		}))
	})
})
