package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/flanksource/uir/indexer"
	"github.com/flanksource/uir/query"
	"gorm.io/gorm"
)

type objectManifest struct {
	Header      json.RawMessage `json:"header"`
	Keys        []string        `json:"keys"`
	Definitions string          `json:"definitions"`
}

// BuildObjects publishes each record independently so content hashes can be
// reused across locations, even when other records differ.
func BuildObjects(root, producer string, header any, records map[string]json.RawMessage) (indexer.Publication, error) {
	raw, err := json.Marshal(header)
	if err != nil {
		return indexer.Publication{}, err
	}
	manifest := objectManifest{Header: raw, Keys: slices.Sorted(maps.Keys(records))}
	hashes := sha256.New()
	pub := indexer.Publication{RootKey: root, Name: root, Location: indexer.ExternalLocation{URI: "projection://" + root}, Options: indexer.PublishOptions{Producer: producer, NonGit: true}}
	for _, key := range manifest.Keys {
		path := objectPath(key)
		doc := projectionDocument(root, path, string(records[key]))
		doc.PackagePath = root + "/objects"
		doc.Content.PackagePath = doc.PackagePath
		_, _ = hashes.Write([]byte(doc.ContentHash))
		pub.Documents = append(pub.Documents, doc)
	}
	// Keys bind the ordered, fixed-width definition digests to their object names.
	manifest.Definitions = hex.EncodeToString(hashes.Sum(nil))
	raw, err = json.Marshal(manifest)
	if err != nil {
		return indexer.Publication{}, err
	}
	pub.Revision = digest(raw)
	pub.Documents = append(pub.Documents, projectionDocument(root, "manifest.json", string(raw)))
	return pub, nil
}

func objectPath(key string) string {
	return "objects/" + digest([]byte(key)) + ".json"
}

func ReadObjects(ctx context.Context, db *gorm.DB, snapshot string, header any) (map[string]json.RawMessage, error) {
	pipeline, err := query.NewPipeline(db)
	if err != nil {
		return nil, err
	}
	doc, err := pipeline.ReadModuleSource(ctx, snapshot, "manifest.json")
	if err != nil {
		return nil, err
	}
	if digest([]byte(doc.Content)) != doc.Revision {
		return nil, fmt.Errorf("projection revision mismatch for %s", snapshot)
	}
	var manifest objectManifest
	if err := json.Unmarshal([]byte(doc.Content), &manifest); err != nil {
		return nil, err
	}
	if manifest.Definitions == "" {
		records, _, _, err := ReadProjection[json.RawMessage](ctx, db, snapshot, header)
		return records, err
	}
	if err := json.Unmarshal(manifest.Header, header); err != nil {
		return nil, err
	}
	return readObjectRecords(ctx, pipeline, snapshot, manifest)
}

func readObjectRecords(ctx context.Context, pipeline *query.Pipeline, snapshot string, manifest objectManifest) (map[string]json.RawMessage, error) {
	records := make(map[string]json.RawMessage, len(manifest.Keys))
	if len(manifest.Keys) == 0 && manifest.Definitions == digest(nil) {
		return records, nil
	}
	if len(manifest.Keys) == 0 {
		return nil, fmt.Errorf("invalid empty projection %s", snapshot)
	}
	keys := make(map[string]string, len(manifest.Keys))
	for _, key := range manifest.Keys {
		keys[objectPath(key)] = key
	}
	docs, err := pipeline.ReadModuleSources(ctx, query.ModuleSourcesOptions{SnapshotID: snapshot, Paths: slices.Sorted(maps.Keys(keys))})
	if err != nil {
		return nil, err
	}
	for _, doc := range docs {
		key, ok := keys[doc.Path]
		if !ok {
			return nil, fmt.Errorf("unexpected projection object %q", doc.Path)
		}
		records[key] = json.RawMessage(doc.Content)
	}
	if len(records) != len(manifest.Keys) {
		return nil, fmt.Errorf("projection %s has missing objects", snapshot)
	}
	hashes := sha256.New()
	for _, key := range manifest.Keys {
		_, _ = hashes.Write([]byte(digest(records[key])))
	}
	if hex.EncodeToString(hashes.Sum(nil)) != manifest.Definitions {
		return nil, fmt.Errorf("projection %s definition digest mismatch", snapshot)
	}
	return records, nil
}
