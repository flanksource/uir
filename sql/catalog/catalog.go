// Package catalog publishes inspected SQL objects into the UIR database.
package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"time"

	"github.com/flanksource/sqlglot-go/database/inspect/inspector"
	"github.com/flanksource/uir"
	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/indexer/catalog"
	"github.com/flanksource/uir/storage"
	"gorm.io/gorm"
)

type Snapshot struct {
	Document    uir.UIR
	InspectedAt time.Time
}

type manifest struct {
	Root              string
	InspectedAt       time.Time
	Document          uir.UIR
	Tables, Functions []string
}

func root(namespace string) string {
	return fmt.Sprintf("sql-catalog/%x", sha256.Sum256([]byte(namespace)))
}

func Publish(ctx context.Context, db *gorm.DB, namespace string, doc uir.UIR, stamp time.Time) error {
	if namespace == "" || stamp.IsZero() {
		return fmt.Errorf("SQL catalog requires namespace and inspection time")
	}
	header := manifest{Root: root(namespace), InspectedAt: stamp.UTC(), Document: doc}
	header.Document.Tables = nil
	header.Document.Functions = nil
	records := make(map[string]json.RawMessage)
	add := func(kind, pkg, name string, value any, order *[]string) error {
		key := kind + "\x00" + pkg + "\x00" + name
		if _, found := records[key]; found {
			return fmt.Errorf("duplicate SQL object %q", key)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		records[key] = raw
		*order = append(*order, key)
		return nil
	}
	for _, t := range doc.Tables {
		if err := add("table", t.Package, t.Type, t, &header.Tables); err != nil {
			return err
		}
	}
	for _, f := range doc.Functions {
		if err := add("routine", f.Package, f.Method, f, &header.Functions); err != nil {
			return err
		}
	}
	pub, err := catalog.BuildProjection(catalog.ProjectionInput[json.RawMessage]{Root: header.Root, Producer: "sql-catalog-v1", Header: header, Records: records, Cache: &catalog.Projection{}})
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := indexer.Publish(ctx, tx, pub); err != nil {
			return err
		}
		_, err := storage.PruneHistory(ctx, tx, header.Root, storage.HistoryPruneOptions{Keep: 2})
		return err
	})
}

func Read(ctx context.Context, db *gorm.DB, namespace string) (Snapshot, bool, error) {
	var id string
	result := db.WithContext(ctx).Table("location_heads AS h").Select("h.snapshot_id").Joins("JOIN modules AS m ON m.id=h.root_id").Where("m.root_key=?", root(namespace)).Scan(&id)
	if result.Error != nil || result.RowsAffected == 0 {
		return Snapshot{}, false, result.Error
	}
	var header manifest
	records, _, _, err := catalog.ReadProjection[json.RawMessage](ctx, db, id, &header)
	if err != nil {
		return Snapshot{}, false, err
	}
	if header.Root != root(namespace) || header.InspectedAt.IsZero() || len(records) != len(header.Tables)+len(header.Functions) {
		return Snapshot{}, false, fmt.Errorf("invalid SQL catalog %s", id)
	}
	doc := header.Document
	for _, key := range header.Tables {
		var t uir.RecordTable
		if err := json.Unmarshal(records[key], &t); err != nil {
			return Snapshot{}, false, err
		}
		doc.Tables = append(doc.Tables, t)
	}
	for _, key := range header.Functions {
		var f uir.MethodNode
		if err := json.Unmarshal(records[key], &f); err != nil {
			return Snapshot{}, false, err
		}
		doc.Functions = append(doc.Functions, f)
	}
	return Snapshot{Document: doc, InspectedAt: header.InspectedAt}, true, nil
}

// WithBaseline lets the database reader verify stored definitions before fetching new text.
func WithBaseline(ctx context.Context, doc uir.UIR) context.Context {
	bodies := map[[2]string]string{}
	for _, fn := range doc.Functions {
		if fn.Content != nil {
			bodies[[2]string{fn.Package, fn.Method}] = *fn.Content
		}
	}
	if len(bodies) == 0 {
		return ctx
	}
	return inspector.WithPriorDefinitions(ctx, func(schema, name string) string { return bodies[[2]string{schema, name}] })
}
