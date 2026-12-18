# SQL access facts

Use `github.com/flanksource/uir/sql` for semantic facts about a SQL statement or T-SQL batch. SQLGlot-Go resolves sources, aliases and expressions. UIR applies placeholder bindings, schema information and logical field mappings.

## Reading a query

```go
package main

import (
    "fmt"
    "log"
    "regexp"

    "github.com/flanksource/uir/sql"
)

func main() {
    facts, err := sql.ExtractFacts(
        "SELECT TOP 1 Amount FROM Orders WHERE CustomerID = [Customer]",
        "tsql",
        sql.WithPlaceholder(regexp.MustCompile(`\[([^\]]+)\]`)),
    )
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(facts.Review(nil).String())
}
```

The result is `read(Orders.Amount, { key: "CustomerID", inputs: Customer, limit: 1 })`. The table's columns include both `Amount` and `CustomerID`. Use the projection in `Result` to identify the returned column. A nil result means the query has no single recognized projection. Complex queries retain their dependencies even when they cannot be summarized as a lookup.

## Choosing an entry point

- `ExtractFacts` accepts SQL text and a dialect such as `tsql` or `postgres`. Use `WithColumns` for schema-assisted resolution. The schema key distinguishes cached analyses.
- `Facts` accepts a previously analyzed SQLGlot-Go statement and its dialect. Configure placeholder interpretation before parsing the original text.
- `ExtractScript` returns a result for each statement in a T-SQL batch. Check both the returned error and each result's `Err` before using its facts.
- `LowerFile` produces UIR routines and script nodes with source locations and control flow.

`WithEAV` maps a table and literal key column to an entity. Pass a value-column predicate to `Review` when summarizing logical field lookups. Use `WithQuotedPlaceholdersAsParameters` only when the host binder treats a whole quoted placeholder as a bound parameter.

Facts can contain SQL literals and procedure arguments. Use structured reviews for compact change reports and keep raw arguments out of displayed summaries.
