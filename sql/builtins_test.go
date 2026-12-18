package sql

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("state-dependent builtin references", func() {
	DescribeTable("uses sqlglot's builtin mapping for every selected group",
		func(query string, functions []string) {
			facts, err := ExtractFacts(query, "sqlserver")
			Expect(err).NotTo(HaveOccurred())
			Expect(facts).To(Equal(SQLFacts{Functions: functions}))
		},
		Entry("environment", "SELECT DB_NAME(), DB_ID(), SERVERPROPERTY('Edition'), DATABASEPROPERTYEX('example', 'Status'), @@SERVERNAME",
			[]string{"DB_NAME", "DB_ID", "SERVERPROPERTY", "DATABASEPROPERTYEX", "@@SERVERNAME"}),
		Entry("security", "SELECT CURRENT_USER, SESSION_USER, SYSTEM_USER, USER_NAME(), SUSER_SNAME(), ORIGINAL_LOGIN(), IS_MEMBER('public')",
			[]string{"CURRENT_USER", "SESSION_USER", "SYSTEM_USER", "USER_NAME", "SUSER_SNAME", "ORIGINAL_LOGIN", "IS_MEMBER"}),
		Entry("session", "SELECT APP_NAME(), HOST_NAME(), CONNECTIONPROPERTY('net_transport'), CONTEXT_INFO(), SESSION_CONTEXT(N'key')",
			[]string{"APP_NAME", "HOST_NAME", "CONNECTIONPROPERTY", "CONTEXT_INFO", "SESSION_CONTEXT"}),
		Entry("time", "SELECT GETDATE(), GETUTCDATE(), SYSDATETIME(), SYSUTCDATETIME(), SYSDATETIMEOFFSET(), CURRENT_TIMESTAMP",
			[]string{"GETDATE", "GETUTCDATE", "SYSDATETIME", "SYSUTCDATETIME", "SYSDATETIMEOFFSET", "CURRENT_TIMESTAMP"}),
		Entry("randomness", "SELECT NEWID(), NEWSEQUENTIALID(), RAND(), RAND(7)",
			[]string{"NEWID", "NEWSEQUENTIALID", "RAND"}),
		Entry("excluded execution state", "SELECT @@ROWCOUNT, @@ERROR, @@IDENTITY, @@TRANCOUNT, ERROR_NUMBER(), XACT_STATE()", nil),
		Entry("excluded metadata", "SELECT OBJECT_ID('example'), OBJECT_NAME(1), SCHEMA_NAME(), OBJECT_DEFINITION(1)", nil),
		Entry("excluded locale", "SELECT FORMAT(1, 'N'), DATENAME(month, '2026-01-01'), DATEPART(weekday, '2026-01-01')", nil),
		Entry("literals, comments and parameters", "SELECT 'GETDATE()', @SERVERNAME /* DB_NAME() */", nil),
		Entry("qualified user functions retain their schema", "SELECT dbo.DB_NAME(), dbo.GETDATE(), audit.NEWID()",
			[]string{"dbo.DB_NAME", "dbo.GETDATE", "audit.NEWID"}),
	)

	It("still walks arguments for columns and nested builtin calls", func() {
		facts, err := ExtractFacts("SELECT DB_NAME(database_id), COALESCE(SESSION_CONTEXT(DB_NAME()), GETDATE()) FROM sys.databases", "sqlserver")
		Expect(err).NotTo(HaveOccurred())
		Expect(facts).To(Equal(SQLFacts{
			Tables:    []TableAccess{readTable("sys.databases", readColumn("database_id"))},
			Functions: []string{"DB_NAME", "SESSION_CONTEXT", "GETDATE"},
		}))
	})
})
