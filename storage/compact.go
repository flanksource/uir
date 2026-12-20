package storage

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

type CompactResult struct {
	Documents   int   `json:"documents"`
	SourceBlobs int   `json:"source_blobs"`
	OrphanBlobs int64 `json:"orphan_blobs"`
	BytesSaved  int64 `json:"bytes_saved"`
}

// Compact repacks retained payloads without changing snapshot membership.
// BytesSaved measures payload savings before SQLite page reclamation.
func Compact(ctx context.Context, db *gorm.DB) (CompactResult, error) {
	var result CompactResult
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if tx.Name() == "postgres" {
			if err := tx.Exec("LOCK TABLE documents, source_revisions, source_blobs IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
				return err
			}
		}
		deleted := tx.Exec("DELETE FROM source_blobs WHERE content_hash NOT IN (SELECT content_hash FROM source_revisions)")
		if deleted.Error != nil {
			return fmt.Errorf("remove unused source blobs: %w", deleted.Error)
		}
		result.OrphanBlobs = deleted.RowsAffected
		if err := result.compactDocuments(tx); err != nil {
			return err
		}
		return result.compactBlobs(tx)
	})
	if err != nil {
		return CompactResult{}, err
	}
	if db.Name() == "sqlite" {
		if err := db.WithContext(ctx).Exec("VACUUM").Error; err != nil {
			return result, fmt.Errorf("compaction committed but SQLite vacuum failed: %w", err)
		}
	}
	return result, nil
}

func (r *CompactResult) compactDocuments(tx *gorm.DB) error {
	var last int64
	for {
		var rows []struct {
			Ordinal int64
			Payload string
		}
		err := tx.Table("documents").Select("ordinal, CAST(content AS TEXT) AS payload").Where("ordinal > ?", last).Order("ordinal").Limit(16).Scan(&rows).Error
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, row := range rows {
			last = row.Ordinal
			raw, err := decodeStoredDocument([]byte(row.Payload))
			if err != nil {
				return fmt.Errorf("read document %d: %w", last, err)
			}
			if strings.HasPrefix(row.Payload, documentPrefix) {
				continue
			}
			packed, err := encodeStoredDocument(raw)
			if err != nil {
				return fmt.Errorf("pack document %d: %w", last, err)
			}
			if len(packed) >= len(row.Payload) {
				continue
			}
			restored, err := decodeStoredDocument([]byte(packed))
			if err != nil {
				return fmt.Errorf("verify packed document %d: %w", last, err)
			}
			if !bytes.Equal(raw, restored) {
				return fmt.Errorf("document %d changed during compaction", last)
			}
			if err := tx.Exec("UPDATE documents SET content=? WHERE ordinal=?", packed, last).Error; err != nil {
				return err
			}
			r.Documents++
			r.BytesSaved += int64(len(row.Payload) - len(packed))
		}
	}
}

func (r *CompactResult) compactBlobs(tx *gorm.DB) error {
	var last string
	for {
		var rows []struct {
			ContentHash string
			Content     []byte
		}
		err := tx.Table("source_blobs").Select("content_hash, content").Where("content_hash > ?", last).Order("content_hash").Limit(16).Scan(&rows).Error
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, row := range rows {
			last = row.ContentHash
			blob := SourceBlob{ContentHash: last, Content: row.Content}
			if err := blob.decode(); err != nil {
				return err
			}
			if _, err := verifiedBlob(blob); err != nil {
				return err
			}
			if len(blob.Content) != len(row.Content) {
				continue
			}
			packed, err := encodeBlob(blob.Content)
			if err != nil {
				return err
			}
			if len(packed) >= len(row.Content) {
				continue
			}
			blob.Content = packed
			if err := blob.decode(); err != nil {
				return err
			}
			if _, err := verifiedBlob(blob); err != nil {
				return err
			}
			if err := tx.Exec("UPDATE source_blobs SET content=? WHERE content_hash=?", packed, last).Error; err != nil {
				return err
			}
			r.SourceBlobs++
			r.BytesSaved += int64(len(row.Content) - len(packed))
		}
	}
}
