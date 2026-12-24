// Package catalog publishes inspected SQL objects into the UIR database.
package catalog

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	mssqlcatalog "github.com/flanksource/sqlglot-go/database/inspect/catalog/sqlserver"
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
	Root                  string
	InspectedAt           time.Time
	Document              uir.UIR
	Tables, Functions     []string
	Sequences, TableTypes []string
	RowCounts             map[string]int64        `json:"rowCounts,omitempty"`
	Members               map[string]tableMembers `json:"members,omitempty"`
	Locations             objectLocations         `json:"locations,omitempty"`
}

func root(namespace string) string {
	return fmt.Sprintf("sql-catalog/%x", sha256.Sum256([]byte(namespace)))
}

func Publish(ctx context.Context, db *gorm.DB, namespace string, doc uir.UIR, stamp time.Time) error {
	pub, err := Publication(namespace, doc, stamp)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := indexer.Publish(ctx, tx, pub); err != nil {
			return err
		}
		_, err := storage.PruneHistory(ctx, tx, pub.RootKey, storage.HistoryPruneOptions{Keep: 2})
		return err
	})
}

// Publication is what Publish writes, for a caller whose writer is another process.
func Publication(namespace string, doc uir.UIR, stamp time.Time) (indexer.Publication, error) {
	if namespace == "" || stamp.IsZero() {
		return indexer.Publication{}, fmt.Errorf("SQL catalog requires namespace and inspection time")
	}
	header := manifest{Root: root(namespace), InspectedAt: stamp.UTC(), Document: doc,
		RowCounts: map[string]int64{}, Members: map[string]tableMembers{}, Locations: objectLocations{}}
	header.Document.Tables = nil
	header.Document.Functions = nil
	records := make(objectRecords)
	for _, t := range doc.Tables {
		if err := records.addTable(t, &header); err != nil {
			return indexer.Publication{}, err
		}
	}
	for _, f := range doc.Functions {
		key := "routine\x00" + f.Package + "\x00" + f.Method
		header.Locations.detach(key, &f.SourceCode)
		if err := records.add(key, f, &header.Functions); err != nil {
			return indexer.Publication{}, err
		}
	}
	if err := records.addCatalogObjects(&header); err != nil {
		return indexer.Publication{}, err
	}
	return catalog.BuildObjects(header.Root, "sql-catalog-v2", header, records)
}

func Read(ctx context.Context, db *gorm.DB, namespace string) (Snapshot, bool, error) {
	var snapshot Snapshot
	var found bool
	var options []*sql.TxOptions
	if db.Name() == "postgres" {
		options = append(options, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		snapshot, found, err = read(ctx, tx, namespace)
		return err
	}, options...)
	if err != nil {
		return Snapshot{}, false, err
	}
	return snapshot, found, nil
}

func read(ctx context.Context, db *gorm.DB, namespace string) (Snapshot, bool, error) {
	var id string
	result := db.WithContext(ctx).Table("location_heads AS h").Select("h.snapshot_id").Joins("JOIN modules AS m ON m.id=h.root_id").Where("m.root_key=?", root(namespace)).Scan(&id)
	if result.Error != nil || result.RowsAffected == 0 {
		return Snapshot{}, false, result.Error
	}
	var header manifest
	records, err := catalog.ReadObjects(ctx, db, id, &header)
	if err != nil {
		return Snapshot{}, false, err
	}
	if header.Root != root(namespace) || header.InspectedAt.IsZero() {
		return Snapshot{}, false, fmt.Errorf("invalid SQL catalog %s", id)
	}
	expectedObjects := len(header.Tables) + len(header.Functions) + len(header.Sequences) + len(header.TableTypes)
	doc := header.Document
	for _, key := range header.Tables {
		var t uir.RecordTable
		if err := json.Unmarshal(records[key], &t); err != nil {
			return Snapshot{}, false, err
		}
		header.Locations.restore(key, &t.SourceCode)
		for i := range t.Columns {
			header.Locations.restore(columnKey(key, i), &t.Columns[i].SourceCode)
		}
		if count, found := header.RowCounts[key]; found {
			t.RowCount = &count
		}
		members := header.Members[key]
		if err := members.restore(&t, records); err != nil {
			return Snapshot{}, false, err
		}
		for i, trigger := range members.Triggers {
			header.Locations.restore(trigger, &t.Triggers[i].SourceCode)
		}
		expectedObjects += members.count()
		doc.Tables = append(doc.Tables, t)
	}
	for _, key := range header.Functions {
		var f uir.MethodNode
		if err := json.Unmarshal(records[key], &f); err != nil {
			return Snapshot{}, false, err
		}
		header.Locations.restore(key, &f.SourceCode)
		doc.Functions = append(doc.Functions, f)
	}
	if len(records) != expectedObjects {
		return Snapshot{}, false, fmt.Errorf("invalid object count in SQL catalog %s", id)
	}
	if err := objectRecords(records).restoreCatalogObjects(&doc, header); err != nil {
		return Snapshot{}, false, err
	}
	return Snapshot{Document: doc, InspectedAt: header.InspectedAt}, true, nil
}

// WithBaseline reuses definitions from the current database's baseline and
// any additional catalogs the caller is authorized to read.
func WithBaseline(ctx context.Context, doc uir.UIR, authorized ...uir.UIR) context.Context {
	bodies := map[[2]string]string{}
	definitions := map[string]string{}
	for _, fn := range doc.Functions {
		if fn.Content != nil {
			bodies[[2]string{fn.Package, fn.Method}] = *fn.Content
		}
	}
	for _, source := range append([]uir.UIR{doc}, authorized...) {
		for _, fn := range source.Functions {
			if fn.Content != nil {
				definitions[mssqlcatalog.DefinitionDigest(*fn.Content)] = *fn.Content
			}
		}
	}
	if len(bodies) != 0 {
		ctx = inspector.WithPriorDefinitions(ctx, func(schema, name string) string { return bodies[[2]string{schema, name}] })
	}
	if len(definitions) != 0 {
		ctx = inspector.WithDefinitionDigests(ctx, func(digest string) (string, bool, error) {
			body, ok := definitions[digest]
			return body, ok, nil
		})
	}
	return ctx
}
