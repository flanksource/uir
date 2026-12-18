package storage

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/flanksource/commons-db/git"
	"gorm.io/gorm"
)

// GitSourceOptions identifies an ordered batch. An empty RepositoryURI means
// the reader must use its own authorized manifest side, including its commit.
type GitSourceOptions struct {
	RepositoryURI string
	Commit        string
	Paths         []string
}

type GitSourceReader func(context.Context, GitSourceOptions) ([][]byte, error)

type ExternalSources struct {
	Snapshot  ModuleSnapshot
	Location  ModuleLocation
	Revisions []SourceRevision
	GitReader GitSourceReader
}

type ExternalContent struct {
	Content []byte
	Origin  string
	Err     error
}

// ReadExternalSources verifies the active revisions supplied by a snapshot query.
// Preserve per-file errors so a caller can distinguish partial coverage.
func ReadExternalSources(ctx context.Context, db *gorm.DB, request ExternalSources) []ExternalContent {
	reads := make([]ExternalContent, len(request.Revisions))
	var pending, stored []int
	var hashes []string
	for i, rev := range request.Revisions {
		if rev.GitPath != "" {
			pending = append(pending, i)
		} else {
			stored = append(stored, i)
			hashes = append(hashes, rev.ContentHash)
		}
	}
	if len(stored) > 0 {
		contents, err := ReadSourceBlobs(ctx, db, hashes)
		for _, i := range stored {
			if err != nil {
				reads[i].Err = fmt.Errorf("read generated sources of external snapshot %s: %w", request.Snapshot.ID, err)
			} else {
				reads[i] = ExternalContent{Content: contents[request.Revisions[i].ContentHash], Origin: "snapshot"}
			}
		}
	}
	for len(pending) > 0 {
		const maxPaths = 256
		const maxBytes = 16 << 20
		var size int64
		n := 0
		for n < len(pending) && n < maxPaths {
			next := request.Revisions[pending[n]].SizeBytes
			if n > 0 && next > maxBytes-size {
				break
			}
			size += next
			n++
		}
		request.readGit(ctx, pending[:n], reads)
		pending = pending[n:]
	}
	return reads
}

var pinnedCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func (req ExternalSources) readGit(ctx context.Context, pending []int, reads []ExternalContent) {
	opts := GitSourceOptions{Commit: req.Snapshot.GitCommit}
	if req.Location.RepositoryURI != nil {
		opts.RepositoryURI = *req.Location.RepositoryURI
	}
	positions := map[string]int{}
	for _, i := range pending {
		path := req.Revisions[i].GitPath
		if _, ok := positions[path]; !ok {
			positions[path] = len(opts.Paths)
			opts.Paths = append(opts.Paths, path)
		}
	}
	contents, err := opts.read(ctx, req.GitReader)
	for _, i := range pending {
		rev := req.Revisions[i]
		if err != nil {
			reads[i].Err = fmt.Errorf("read Git source %q of snapshot %s: %w", rev.PathKey, req.Snapshot.ID, err)
			continue
		}
		content := contents[positions[rev.GitPath]]
		if fmt.Sprintf("%x", sha256.Sum256(content)) != rev.ContentHash {
			reads[i].Err = fmt.Errorf("git source %q at %s does not match indexed content hash", rev.PathKey, opts.Commit)
			continue
		}
		reads[i] = ExternalContent{Content: content, Origin: "git"}
	}
}

func (o GitSourceOptions) read(ctx context.Context, reader GitSourceReader) ([][]byte, error) {
	if !pinnedCommit.MatchString(o.Commit) {
		return nil, fmt.Errorf("incomplete Git source binding for %q", o.Commit)
	}
	for _, path := range o.Paths {
		if !fs.ValidPath(path) || path == "." || strings.ContainsRune(path, 0) {
			return nil, fmt.Errorf("invalid Git source path %q", path)
		}
	}
	if reader == nil {
		if o.RepositoryURI == "" {
			return nil, fmt.Errorf("snapshot requires a manifest Git source reader")
		}
		reader = readLocalGitSources
	}
	contents, err := reader(ctx, o)
	if err == nil && len(contents) != len(o.Paths) {
		return nil, fmt.Errorf("git source reader returned %d results for %d paths", len(contents), len(o.Paths))
	}
	return contents, err
}

func readLocalGitSources(ctx context.Context, options GitSourceOptions) ([][]byte, error) {
	directory := options.RepositoryURI
	if parsed, err := url.Parse(directory); err == nil && parsed.Scheme == "file" && parsed.Host == "" {
		directory = parsed.Path
	}
	if !filepath.IsAbs(directory) {
		return nil, fmt.Errorf("git repository %q requires a configured Git source reader", options.RepositoryURI)
	}
	files, err := git.ReadLocalFiles(ctx, git.LocalFilesOptions{Root: directory, Commit: options.Commit, Files: options.Paths})
	if err != nil {
		return nil, err
	}
	contents := make([][]byte, len(options.Paths))
	for i, path := range options.Paths {
		file, ok := files[path]
		if !ok {
			return nil, fmt.Errorf("missing Git source %q", path)
		}
		if file.Type != "blob" || file.Mode != "100644" && file.Mode != "100755" {
			return nil, fmt.Errorf("Git source %q is not a regular file", path)
		}
		contents[i] = file.Content
	}
	return contents, nil
}
