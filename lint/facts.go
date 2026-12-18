package lint

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	"github.com/flanksource/uir/storage"
	"gorm.io/gorm"
)

// Facts describes a generated document of named declarations for a rule pipeline.
type Facts struct {
	Root string
	Kind indexer.KindDeclaration
	Rows []Fact
}

type Fact struct {
	Name  string
	Props map[string]any
}

// PublishFacts uses the same declaration and source witnesses as SQL lint.
func PublishFacts(ctx context.Context, db *gorm.DB, facts Facts) (*query.Pipeline, error) {
	pub := sqlPublication{Publication: indexer.Publication{
		RootKey: facts.Root, Name: facts.Root, Location: indexer.ExternalLocation{URI: "facts://" + facts.Root},
		Options: indexer.PublishOptions{NonGit: true}, Kinds: []indexer.KindDeclaration{facts.Kind},
	}, symbols: map[string]indexer.PublishedSymbol{}}
	doc := storage.DocumentContent{Version: storage.DocumentFormatVersion, PackagePath: facts.Root,
		Symbols: []storage.DocumentSymbol{}, Occurrences: []storage.DocumentOccurrence{}, Diagnostics: []storage.DocumentDiagnostic{}}
	var source strings.Builder
	for i, row := range facts.Rows {
		if row.Name == "" || strings.ContainsAny(row.Name, "\r\n") {
			return nil, fmt.Errorf("invalid fact name %q", row.Name)
		}
		props, err := json.Marshal(row.Props)
		if err != nil {
			return nil, err
		}
		content := row.Name + " " + string(props)
		span := sqlSpan{Bytes: storage.ByteSpan{source.Len(), source.Len() + len(row.Name)}, Range: storage.Range{i + 1, 1, i + 1, 1 + len(row.Name)}}
		id := pub.declare(&doc, declarationFact{name: row.Name, kind: facts.Kind.Name, discriminator: row.Name, props: row.Props, span: span}, content)
		pub.Symbols = append(pub.Symbols, pub.symbols[id])
		source.WriteString(content + "\n")
	}
	pub.Documents = []indexer.PublishedDocument{{PathKey: "facts.txt", PackagePath: facts.Root, Source: source.String(), ContentHash: sqlDigest(source.String()), Content: doc}}
	result, err := indexer.Publish(ctx, db, pub.Publication)
	if err != nil {
		return nil, err
	}
	return query.NewSnapshotPipeline(ctx, db, []string{result.SnapshotID})
}

// VisitMatches runs lint selectors and templates without emitting violations.
func VisitMatches(ctx context.Context, pipeline *query.Pipeline, rules []Rule, visit func(string, string, query.QueryRow) error) error {
	rules = slices.Clone(rules)
	if err := compileRules(rules); err != nil {
		return err
	}
	for _, rule := range rules {
		_, err := rule.visit(ctx, pipeline, query.ModuleScopeOptions{}, func(row query.QueryRow) error {
			message, err := rule.renderMessage(row, row.Match.Path)
			if err != nil {
				return err
			}
			return visit(rule.ID, message, row)
		})
		if err != nil {
			return fmt.Errorf("rule %s: %w", rule.ID, err)
		}
	}
	return nil
}
