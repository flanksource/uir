package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/uir"
	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/indexer/catalog"
	sqlcatalog "github.com/flanksource/uir/sql/catalog"
	"github.com/flanksource/uir/storage"
	"gorm.io/gorm"
)

type catalogPublisher func(context.Context, *gorm.DB, string, uir.UIR, time.Time) error

func BenchmarkSQLCatalogPublication(b *testing.B) {
	for _, implementation := range []struct {
		name    string
		publish catalogPublisher
	}{{"shards", publishShards}, {"objects", sqlcatalog.Publish}} {
		b.Run(implementation.name, func(b *testing.B) {
			profilePublication(b, implementation.publish)
		})
	}
}

func profilePublication(b *testing.B, publish catalogPublisher) {
	doc := benchmarkCatalog()
	stamp := time.Unix(1000, 0)
	ctx := b.Context()
	for b.Loop() {
		b.StopTimer()
		db, err := storage.UirDB(ctx, storage.DBOptions{DSN: filepath.Join(b.TempDir(), "catalog.db")})
		if err != nil {
			b.Fatal(err)
		}
		prev := blobMetrics{}
		for i, phase := range []string{"cold", "matching", "changed"} {
			namespace := "primary"
			if i == 1 {
				namespace = "replica"
			}
			markCatalogLocation(&doc, namespace, stamp.Add(time.Duration(i%2)*time.Second))
			doc.Functions[0].Content = new("SELECT id FROM dbo.table_000")
			if i == 2 {
				doc.Functions[0].Content = new("SELECT id + 1 FROM dbo.table_000")
			}
			b.StartTimer()
			start := time.Now()
			err := publish(ctx, db, namespace, doc, stamp.Add(time.Duration(i)*time.Second))
			elapsed := time.Since(start)
			b.StopTimer()
			if err != nil {
				b.Fatal(err)
			}
			var metrics blobMetrics
			if err := db.Table("source_blobs").Select("count(*) AS blobs, coalesce(sum(length(content)), 0) AS bytes").Scan(&metrics).Error; err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(metrics.Blobs-prev.Blobs), phase+"-new-blobs")
			b.ReportMetric(float64(metrics.Bytes-prev.Bytes), phase+"-stored-B")
			b.ReportMetric(float64(elapsed.Microseconds())/1000, phase+"-ms-last")
			prev = metrics
		}
		pool, err := db.DB()
		if err != nil {
			b.Fatal(err)
		}
		if err := pool.Close(); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

func markCatalogLocation(doc *uir.UIR, namespace string, stamp time.Time) {
	for i := range doc.Tables {
		table := &doc.Tables[i]
		table.Location = uir.Location{Path: namespace + "/dbo/" + table.Type, LastModified: &stamp}
		for j := range table.Columns {
			table.Columns[j].Location.Path = table.Location.Path
		}
	}
	for i := range doc.Functions {
		routine := &doc.Functions[i]
		routine.Location = uir.Location{Path: namespace + "/dbo/" + routine.Method, LastModified: &stamp}
	}
}

type blobMetrics struct{ Blobs, Bytes int64 }

func benchmarkCatalog() uir.UIR {
	var doc uir.UIR
	for i := range 458 {
		doc.Tables = append(doc.Tables, uir.NewTable(fmt.Sprintf("table_%03d", i), uir.Identifier{Package: "dbo"}).
			WithColumns(uir.NewColumn("id", "bigint", uir.RecordFieldTypeInt), uir.NewColumn("state", "nvarchar(64)", uir.RecordFieldTypeString)).
			Build())
	}
	for i := range 604 {
		name, table := fmt.Sprintf("routine_%03d", i), fmt.Sprintf("table_%03d", i%458)
		routine := uir.NewMethod(name, uir.Identifier{Package: "dbo"}).Build()
		routine.Content = new(strings.Repeat("SELECT id, state FROM dbo."+table+" WHERE id = @id\n", 15))
		doc.Functions = append(doc.Functions, routine)
	}
	return doc
}

func publishShards(ctx context.Context, db *gorm.DB, namespace string, doc uir.UIR, stamp time.Time) error {
	header := struct {
		Root              string
		InspectedAt       time.Time
		Document          uir.UIR
		Tables, Functions []string
	}{Root: "legacy-sql/" + namespace, InspectedAt: stamp.UTC(), Document: doc}
	header.Document.Tables, header.Document.Functions = nil, nil
	records := make(map[string]json.RawMessage)
	for _, table := range doc.Tables {
		key := "table\x00" + table.Package + "\x00" + table.Type
		raw, err := json.Marshal(table)
		if err != nil {
			return err
		}
		records[key] = raw
		header.Tables = append(header.Tables, key)
	}
	for _, routine := range doc.Functions {
		key := "routine\x00" + routine.Package + "\x00" + routine.Method
		raw, err := json.Marshal(routine)
		if err != nil {
			return err
		}
		records[key] = raw
		header.Functions = append(header.Functions, key)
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
