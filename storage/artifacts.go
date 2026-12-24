package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"
)

// Artifacts are immutable build outputs. A zero TTL keeps them until swept.
type Artifacts struct {
	Kind string
	TTL  time.Duration
}

func (a Artifacts) deadline(now time.Time) int64 {
	if a.TTL == 0 {
		return 0
	}
	return now.Add(a.TTL).UnixMilli()
}

// Insert verifies uncompressed hashes before writing and returns keys already present.
func (a Artifacts) Insert(ctx context.Context, db *gorm.DB, values map[string][]byte) ([]string, error) {
	if a.Kind == "" || a.TTL < 0 {
		return nil, errors.New("invalid artifact kind or retention")
	}
	encoded := make(map[string][]byte, len(values))
	for hash, body := range values {
		raw, err := verifiedBlob(SourceBlob{ContentHash: hash, Content: body})
		if err != nil {
			return nil, err
		}
		encoded[hash], err = encodeBlob(raw)
		if err != nil {
			return nil, err
		}
	}
	var existing []string
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		for hash, content := range encoded {
			result := tx.Exec(`INSERT INTO artifact_blobs(kind,content_hash,content,touched_at,expires_at)
 VALUES(?,?,?,?,?) ON CONFLICT(kind,content_hash) DO UPDATE SET content=excluded.content,touched_at=excluded.touched_at,expires_at=excluded.expires_at
 WHERE artifact_blobs.expires_at>0 AND artifact_blobs.expires_at<=excluded.touched_at`, a.Kind, hash, content, now.UnixMilli(), a.deadline(now))
			if result.Error != nil {
				return fmt.Errorf("store %s artifact: %w", a.Kind, result.Error)
			}
			if result.RowsAffected == 0 {
				existing = append(existing, hash)
			}
		}
		return nil
	})
	return existing, err
}

// Read coalesces touches for up to a minute or 1% of the TTL, whichever is shorter.
// With metadataOnly, results carry no payloads.
func (a Artifacts) Read(ctx context.Context, db *gorm.DB, hashes []string, metadataOnly bool) (map[string][]byte, error) {
	result, due, err := a.Load(ctx, db, hashes, metadataOnly)
	if err != nil {
		return nil, err
	}
	return result, a.Renew(ctx, db, due)
}

// Load is Read without its write, so a query-only pool can serve it. due names
// the artifacts whose lease the caller must pass to Renew on the writer.
func (a Artifacts) Load(ctx context.Context, db *gorm.DB, hashes []string, metadataOnly bool) (result map[string][]byte, due []string, err error) {
	if a.Kind == "" || a.TTL < 0 {
		return nil, nil, errors.New("invalid artifact kind or retention")
	}
	result = make(map[string][]byte, len(hashes))
	columns := "content_hash,touched_at,expires_at"
	if !metadataOnly {
		columns += ",content"
	}
	interval := time.Minute
	if a.TTL > 0 {
		interval = min(interval, a.TTL/100)
	}
	for batch := range slices.Chunk(hashes, 256) {
		now := time.Now()
		var rows []struct {
			ContentHash          string
			TouchedAt, ExpiresAt int64
			Content              []byte
		}
		if err := db.WithContext(ctx).Table("artifact_blobs").Select(columns).
			Where("kind=? AND content_hash IN ? AND (expires_at=0 OR expires_at>?)", a.Kind, batch, now.UnixMilli()).Scan(&rows).Error; err != nil {
			return nil, nil, fmt.Errorf("load %s artifacts: %w", a.Kind, err)
		}
		for _, row := range rows {
			if row.TouchedAt <= now.Add(-interval).UnixMilli() || (a.TTL == 0 && row.ExpiresAt != 0) ||
				(a.TTL > 0 && row.ExpiresAt != row.TouchedAt+a.TTL.Milliseconds()) {
				due = append(due, row.ContentHash)
			}
			result[row.ContentHash] = nil
			if metadataOnly {
				continue
			}
			blob := SourceBlob{ContentHash: row.ContentHash, Content: row.Content}
			if err := blob.decode(); err != nil {
				return nil, nil, err
			}
			raw, err := verifiedBlob(blob)
			if err != nil {
				return nil, nil, err
			}
			result[row.ContentHash] = raw
		}
	}
	return result, due, nil
}

// Renew extends the leases Load reported as due.
func (a Artifacts) Renew(ctx context.Context, db *gorm.DB, hashes []string) error {
	if a.Kind == "" || a.TTL < 0 {
		return errors.New("invalid artifact kind or retention")
	}
	for batch := range slices.Chunk(hashes, 256) {
		now := time.Now()
		if err := db.WithContext(ctx).Exec(`UPDATE artifact_blobs SET touched_at=?,expires_at=?
 WHERE kind=? AND content_hash IN ? AND touched_at<=? AND (expires_at=0 OR expires_at>?)`,
			now.UnixMilli(), a.deadline(now), a.Kind, batch, now.UnixMilli(), now.UnixMilli()).Error; err != nil {
			return fmt.Errorf("renew %s artifacts: %w", a.Kind, err)
		}
	}
	return nil
}

type ArtifactSweep struct {
	Scanned, Deleted int
	DeletedBytes     int64
}

// Sweep deletes expired artifacts and idle outputs without live pointers.
// The delete rechecks the timestamps in case a reader renewed the lease.
func (a Artifacts) Sweep(ctx context.Context, db *gorm.DB, idle time.Duration, live func(string) bool) (ArtifactSweep, error) {
	scanned, hashes, err := a.Idle(ctx, db, idle, live)
	if err != nil {
		return ArtifactSweep{Scanned: scanned}, err
	}
	result, err := a.DeleteIdle(ctx, db, idle, hashes)
	result.Scanned = scanned
	return result, err
}

// Idle names the artifacts a sweep would delete, without writing.
func (a Artifacts) Idle(ctx context.Context, db *gorm.DB, idle time.Duration, live func(string) bool) (scanned int, hashes []string, err error) {
	if a.Kind == "" || live == nil {
		return 0, nil, errors.New("artifact sweep requires kind and live predicate")
	}
	now := time.Now()
	last := ""
	for {
		var rows []struct {
			ContentHash          string
			TouchedAt, ExpiresAt int64
		}
		if err := db.WithContext(ctx).Table("artifact_blobs").Select("content_hash,touched_at,expires_at").Where("kind=? AND content_hash>?", a.Kind, last).Order("content_hash").Limit(256).Scan(&rows).Error; err != nil {
			return scanned, nil, err
		}
		if len(rows) == 0 {
			return scanned, hashes, nil
		}
		scanned += len(rows)
		for _, row := range rows {
			last = row.ContentHash
			if (row.ExpiresAt > 0 && row.ExpiresAt <= now.UnixMilli()) || (!live(last) && row.TouchedAt <= now.Add(-idle).UnixMilli()) {
				hashes = append(hashes, last)
			}
		}
	}
}

// DeleteIdle deletes the artifacts Idle named that are still expired or idle.
func (a Artifacts) DeleteIdle(ctx context.Context, db *gorm.DB, idle time.Duration, hashes []string) (ArtifactSweep, error) {
	var result ArtifactSweep
	if a.Kind == "" {
		return result, errors.New("artifact sweep requires kind")
	}
	for batch := range slices.Chunk(hashes, 256) {
		now := time.Now()
		var deleted []struct{ Size int64 }
		err := db.WithContext(ctx).Raw(`DELETE FROM artifact_blobs WHERE kind=? AND content_hash IN ? AND
 ((expires_at>0 AND expires_at<=?) OR touched_at<=?) RETURNING length(content) AS size`, a.Kind, batch, now.UnixMilli(), now.Add(-idle).UnixMilli()).Scan(&deleted).Error
		if err != nil {
			return result, err
		}
		result.Deleted += len(deleted)
		for _, row := range deleted {
			result.DeletedBytes += row.Size
		}
	}
	return result, nil
}

// ApplyRetention expires stale rows even if their build pointers are gone.
func (a Artifacts) ApplyRetention(ctx context.Context, db *gorm.DB) (int, error) {
	now := time.Now()
	if err := db.WithContext(ctx).Exec("DELETE FROM artifact_blobs WHERE kind=? AND expires_at>0 AND expires_at<=?", a.Kind, now.UnixMilli()).Error; err != nil {
		return 0, err
	}
	if a.TTL <= 0 {
		return 0, nil
	}
	result := db.WithContext(ctx).Exec("UPDATE artifact_blobs SET expires_at=? WHERE kind=? AND expires_at=0", a.deadline(now), a.Kind)
	return int(result.RowsAffected), result.Error
}
