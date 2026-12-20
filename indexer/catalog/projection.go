package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	"github.com/flanksource/uir/storage"
	"github.com/klauspost/compress/zstd"
	"gorm.io/gorm"
)

// Projection caches immutable shards of a producer's keyed records. The caller
// serializes access and invalidates a key whenever its value changes.
type Projection struct {
	shards [128]*shard
}

type shard struct {
	digest string
	source string
}

type projectionManifest struct {
	Header json.RawMessage   `json:"header"`
	Parts  map[string]string `json:"parts"`
}

func bucket(key string) byte { return sha256.Sum256([]byte(key))[0] % 128 }

func (p *Projection) Invalidate(key string) { p.shards[bucket(key)] = nil }

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func partition[T any](records map[string]T) [128]map[string]T {
	var groups [128]map[string]T
	for key, v := range records {
		i := bucket(key)
		if groups[i] == nil {
			groups[i] = map[string]T{}
		}
		groups[i][key] = v
	}
	return groups
}

// Prepare computes stable content identity independently of the compression codec.
func Prepare[T any](p *Projection, header any, records map[string]T) (string, error) {
	body, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	manifest := projectionManifest{Header: body, Parts: map[string]string{}}
	var groups *[128]map[string]T
	for i, s := range p.shards {
		if s == nil {
			if groups == nil {
				g := partition(records)
				groups = &g
			}
			s = &shard{}
			if len(groups[i]) != 0 {
				raw, err := json.Marshal(groups[i])
				if err != nil {
					return "", err
				}
				s.digest = digest(raw)
			}
			p.shards[i] = s
		}
		if s.digest != "" {
			manifest.Parts[partName(i)] = s.digest
		}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	return digest(raw), nil
}

func partName(i int) string { return fmt.Sprintf("part-%02x.zst", i) }

func projectionDocument(root, path, source string) indexer.PublishedDocument {
	pkg := root + "/" + path
	return indexer.PublishedDocument{PathKey: path, PackagePath: pkg, Source: source, ContentHash: digest([]byte(source)),
		Content: storage.DocumentContent{Version: storage.DocumentFormatVersion, PackagePath: pkg, Symbols: []storage.DocumentSymbol{}, Occurrences: []storage.DocumentOccurrence{}, Diagnostics: []storage.DocumentDiagnostic{}}}
}

type ProjectionInput[T any] struct {
	Root, Producer string
	Header         any
	Records        map[string]T
	Cache          *Projection
}

// BuildProjection prepares a module for atomic publication alongside producer data.
func BuildProjection[T any](in ProjectionInput[T]) (_ indexer.Publication, err error) {
	generation, err := Prepare(in.Cache, in.Header, in.Records)
	if err != nil {
		return indexer.Publication{}, err
	}
	header, err := json.Marshal(in.Header)
	if err != nil {
		return indexer.Publication{}, err
	}
	manifest := projectionManifest{Header: header, Parts: map[string]string{}}
	pub := indexer.Publication{RootKey: in.Root, Name: in.Root, Location: indexer.ExternalLocation{URI: "projection://" + in.Root}, Revision: generation, Options: indexer.PublishOptions{Producer: in.Producer, NonGit: true}}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		return indexer.Publication{}, err
	}
	defer func() { err = errors.Join(err, enc.Close()) }()
	var groups *[128]map[string]T
	for i, s := range in.Cache.shards {
		if s.digest == "" {
			continue
		}
		if s.source == "" {
			if groups == nil {
				g := partition(in.Records)
				groups = &g
			}
			raw, err := json.Marshal(groups[i])
			if err != nil {
				return indexer.Publication{}, err
			}
			if digest(raw) != s.digest {
				return indexer.Publication{}, fmt.Errorf("projection shard %d changed during publication", i)
			}
			s = &shard{digest: s.digest, source: base64.StdEncoding.EncodeToString(enc.EncodeAll(raw, nil))}
			in.Cache.shards[i] = s
		}
		manifest.Parts[partName(i)] = s.digest
		pub.Documents = append(pub.Documents, projectionDocument(in.Root, partName(i), s.source))
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return indexer.Publication{}, err
	}
	pub.Documents = append(pub.Documents, projectionDocument(in.Root, "manifest.json", string(raw)))
	return pub, nil
}

// ReadProjection verifies the requested revision and each shard before exposing records.
func ReadProjection[T any](ctx context.Context, db *gorm.DB, snapshot string, header any) (map[string]T, Projection, string, error) {
	var cache Projection
	records := map[string]T{}
	pipeline, err := query.NewPipeline(db)
	if err != nil {
		return nil, cache, "", err
	}
	doc, err := pipeline.ReadModuleSource(ctx, snapshot, "manifest.json")
	if err != nil {
		return nil, cache, "", err
	}
	if digest([]byte(doc.Content)) != doc.Revision {
		return nil, cache, "", fmt.Errorf("projection revision mismatch for %s", snapshot)
	}
	var manifest projectionManifest
	if err = json.Unmarshal([]byte(doc.Content), &manifest); err != nil {
		return nil, cache, "", err
	}
	if err = json.Unmarshal(manifest.Header, header); err != nil {
		return nil, cache, "", err
	}
	slots := map[string]int{}
	for i := range cache.shards {
		cache.shards[i] = &shard{}
		slots[partName(i)] = i
	}
	if len(manifest.Parts) == 0 {
		return records, cache, doc.Revision, nil
	}
	parts, err := pipeline.ReadModuleSources(ctx, query.ModuleSourcesOptions{SnapshotID: snapshot, Paths: slices.Sorted(maps.Keys(manifest.Parts))})
	if err != nil {
		return nil, cache, "", err
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, cache, "", err
	}
	defer dec.Close()
	for _, part := range parts {
		i, ok := slots[part.Path]
		if !ok {
			return nil, cache, "", fmt.Errorf("invalid projection shard %q", part.Path)
		}
		compressed, err := base64.StdEncoding.DecodeString(part.Content)
		if err != nil {
			return nil, cache, "", err
		}
		raw, err := dec.DecodeAll(compressed, nil)
		if err != nil {
			return nil, cache, "", err
		}
		if digest(raw) != manifest.Parts[part.Path] {
			return nil, cache, "", fmt.Errorf("projection shard %q digest mismatch", part.Path)
		}
		var group map[string]T
		if err = json.Unmarshal(raw, &group); err != nil {
			return nil, cache, "", err
		}
		for key, v := range group {
			if int(bucket(key)) != i {
				return nil, cache, "", fmt.Errorf("misplaced projection record %q", key)
			}
			records[key] = v
		}
		cache.shards[i] = &shard{digest: manifest.Parts[part.Path], source: part.Content}
	}
	return records, cache, doc.Revision, nil
}
