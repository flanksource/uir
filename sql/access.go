package sql

import (
	"fmt"
	"github.com/flanksource/sqlglot-go/sqlglot/access/analysis"
	"strings"

	"github.com/flanksource/sqlglot-go/sqlglot/access"

	"github.com/flanksource/uir"
)

// site is where a statement is written: its file, the line it starts on and
// its text as written.
type site struct {
	analysis *analysis.Statement
	path     string
	line     int
	text     string
}

// lowerStatement reads text, one statement, with sqlglot's access reader and
// returns the calls, reads and writes it makes, each located at at.
func lowerStatement(text string, at site, opts access.StatementOptions) ([]uir.Statement, error) {
	opts.Line = at.line
	opts.OnAnalysis = func(stmt *analysis.Statement) { at.analysis = stmt }
	accesses, err := access.ReadStatement(text, opts)
	if err != nil {
		return nil, err
	}
	return accessStatements(accesses, at), nil
}

// accessStatements lowers accesses, in order, each located at at.
func accessStatements(accesses []access.Access, at site) []uir.Statement {
	out := make([]uir.Statement, 0, len(accesses))
	for _, a := range accesses {
		stmt := accessStatement(a, at)
		if at.analysis != nil {
			stmt = withSQLDetails(stmt, a, at.analysis)
		}
		out = append(out, stmt)
	}
	return out
}

// accessStatement is a table read or write as a record statement on a table
// identifier, and a call as a method call on a function identifier.
func accessStatement(a access.Access, at site) uir.Statement {
	table := uir.NewRef(uir.Identifier{Module: a.Object.Database, Package: a.Object.Schema, Type: a.Object.Name, NodeType: uir.NodeTypeTable})
	switch a.Kind {
	case access.Write:
		return uir.NewRecordWrite(uir.RecordTypeTable, table).WithSource(at.path, at.line, at.line).WithSourceCode(at.text).Build()
	case access.Read:
		return *uir.NewRecordRead(uir.RecordTypeTable, table).WithSource(at.path, at.line, at.line).WithSourceCode(at.text).Build()
	case access.Call:
		id := uir.Identifier{Module: a.Object.Database, Package: a.Object.Schema, NodeType: uir.NodeTypeFunction}
		return uir.NewMethodCall(a.Object.Name, id).WithSource(at.path, at.line, at.line).WithSourceCode(at.text).MethodCallStmt
	}
	panic(fmt.Sprintf("sql: access kind %q of %s is not lowered", a.Kind, a.Object))
}

func withSQLDetails(stmt uir.Statement, a access.Access, detail *analysis.Statement) uir.Statement {
	for _, event := range detail.Events {
		ref := event.Ref
		if ref.NodeType != "table" || event.Mode != string(a.Kind) || !strings.EqualFold(a.Object.Name, ref.Type) || a.Object.Database != ref.Module || ref.Package != "" && !strings.EqualFold(a.Object.Schema, ref.Package) {
			continue
		}
		props := map[string]any{}
		if len(event.Parameters) > 0 {
			props["sql.parameters"] = event.Parameters
		}
		if detail.Result != nil {
			props["sql.result"] = queryResult(detail.Result)
		}
		if len(props) == 0 {
			return stmt
		}
		switch v := stmt.(type) {
		case uir.RecordReadStmt:
			v.Properties = props
			return v
		case uir.RecordWriteStmt:
			v.Properties = props
			return v
		}
	}
	return stmt
}
