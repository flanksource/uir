package uir

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// BuildCache stores immutable, canonical UIR. SetWalkBuild returns the winning
// bytes when another worker has already published the same input.
type BuildCache[K ~string] interface {
	GetWalkBuild(kind K, key string) ([]byte, bool, error)
	SetWalkBuild(kind K, key string, raw []byte) ([]byte, error)
	DeleteWalkBuild(kind K, key string) error
}

type WalkBuild[K ~string, T any] struct {
	Cache       BuildCache[K]
	Kind        K
	Fingerprint string
	Digest      string
	Current     func(T) (bool, error)
}

func (b WalkBuild[K, T]) Resolve(lower func() (T, error)) (T, bool, error) {
	var zero T
	if b.Cache == nil || b.Kind == "" || b.Digest == "" || lower == nil {
		return zero, false, fmt.Errorf("incomplete walk build for %q", b.Kind)
	}
	key := b.key(b.Digest)
	raw, found, err := b.Cache.GetWalkBuild(b.Kind, key)
	if err != nil {
		return zero, false, fmt.Errorf("walk build cache: read %s %s: %w", b.Kind, key, err)
	}
	if found {
		value, err := b.decode(key, raw)
		if err != nil {
			return zero, false, err
		}
		if b.Current == nil {
			return value, true, nil
		}
		current, err := b.Current(value)
		if err != nil {
			return zero, false, fmt.Errorf("validate %s %s: %w", b.Kind, key, err)
		}
		if current {
			return value, true, nil
		}
		if err := b.Cache.DeleteWalkBuild(b.Kind, key); err != nil {
			return zero, false, fmt.Errorf("walk build cache: drop stale %s %s: %w", b.Kind, key, err)
		}
	}
	value, err := b.publish(key, lower)
	return value, false, err
}

func (b WalkBuild[K, T]) publish(key string, lower func() (T, error)) (T, error) {
	var zero T
	value, err := lower()
	if err != nil {
		return zero, err
	}
	raw, err := Marshal(value)
	if err != nil {
		return zero, fmt.Errorf("walk build cache: encode %s %s: %w", b.Kind, key, err)
	}
	if _, err := b.decode(key, raw); err != nil {
		return zero, err
	}
	raw, err = b.Cache.SetWalkBuild(b.Kind, key, raw)
	if err != nil {
		return zero, fmt.Errorf("walk build cache: store %s %s: %w", b.Kind, key, err)
	}
	return b.decode(key, raw)
}

func (b WalkBuild[K, T]) decode(key string, raw []byte) (T, error) {
	var out T
	if err := Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("walk build cache: decode %s %s: %w", b.Kind, key, err)
	}
	return out, nil
}

const BuildWindow = 32

type batchReader[K ~string] interface {
	GetWalkBuilds(kind K, keys []string) (map[string][]byte, error)
}

type buildWindow[K ~string] struct {
	BuildCache[K]
	kind    K
	pending map[string][]byte
}

func (b WalkBuild[K, T]) key(digest string) string {
	sum := sha256.Sum256([]byte(b.Fingerprint + "\x00" + digest))
	return hex.EncodeToString(sum[:])
}

// Prefetch returns a single-use window for a sequential walk. Each lookup
// releases its payload. Misses are recorded too, avoiding a second GET.
func (b WalkBuild[K, T]) Prefetch(digests []string) (BuildCache[K], error) {
	if len(digests) > BuildWindow {
		return nil, fmt.Errorf("build window exceeds %d entries", BuildWindow)
	}
	reader, ok := b.Cache.(batchReader[K])
	if !ok || len(digests) == 0 {
		return b.Cache, nil
	}
	keys := make([]string, len(digests))
	for i, digest := range digests {
		keys[i] = b.key(digest)
	}
	values, err := reader.GetWalkBuilds(b.Kind, keys)
	if err != nil {
		return nil, fmt.Errorf("prefetch %s builds: %w", b.Kind, err)
	}
	pending := make(map[string][]byte, len(keys))
	for _, key := range keys {
		pending[key] = values[key]
	}
	return &buildWindow[K]{BuildCache: b.Cache, kind: b.Kind, pending: pending}, nil
}

func (w *buildWindow[K]) GetWalkBuild(kind K, key string) ([]byte, bool, error) {
	if raw, ok := w.pending[key]; ok && kind == w.kind {
		delete(w.pending, key)
		return raw, raw != nil, nil
	}
	return w.BuildCache.GetWalkBuild(kind, key)
}
