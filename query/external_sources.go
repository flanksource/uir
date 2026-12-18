package query

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/flanksource/uir/storage"
	"gorm.io/gorm"
)

type GitSourceOptions = storage.GitSourceOptions
type GitSourceReader = storage.GitSourceReader

func readExternalSources(ctx context.Context, database *gorm.DB, scope moduleScope, sources []verifiedSource, reader GitSourceReader) []sourceRead {
	reads := make([]sourceRead, len(sources))
	revisions := make(map[string]storage.SourceRevision, len(sources))
	var missing []string
	for _, source := range sources {
		if source.revision != nil {
			revisions[filepath.ToSlash(source.path)] = *source.revision
		} else {
			missing = append(missing, filepath.ToSlash(source.path))
		}
	}
	if len(missing) > 0 {
		loaded, err := storage.EffectiveSources(ctx, database, storage.EffectiveSourcesOptions{SnapshotID: scope.snapshot.ID, Paths: missing})
		if err != nil {
			for index := range reads {
				reads[index].err = err
			}
			return reads
		}
		for path, revision := range loaded {
			revisions[path] = revision
		}
	}
	var pending []int
	request := storage.ExternalSources{Location: scope.location, Snapshot: scope.snapshot, GitReader: reader}
	for i, source := range sources {
		revision, found := revisions[filepath.ToSlash(source.path)]
		if !found || revision.ContentHash != source.hash {
			reads[i].err = fmt.Errorf("source %q does not match snapshot %s", source.path, source.snapshot)
			continue
		}
		pending = append(pending, i)
		request.Revisions = append(request.Revisions, revision)
	}
	for position, result := range storage.ReadExternalSources(ctx, database, request) {
		reads[pending[position]] = sourceRead{content: result.Content, origin: result.Origin, err: result.Err}
	}
	return reads
}
