package query

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/uir/internal/progress"

	"github.com/flanksource/uir/storage"
)

var pinnedGitRevision = regexp.MustCompile(`^[a-fA-F0-9]{40,64}$`)

// gitSources recovers, from the pinned commit of one scope, the sources its checkout and stored blobs
// no longer hold, writing each one's bytes or error into reads at the source's index.
type gitSources struct {
	scope        moduleScope
	resolvedRoot string
	sources      []verifiedSource
	reads        []sourceRead
}

// read recovers the pending sources from the repository holding the scope's checkout, listing and
// reading them at the pinned commit.
func (recovery *gitSources) read(ctx context.Context, pending []int) {
	if len(pending) == 0 {
		return
	}
	commit := recovery.scope.snapshot.GitCommit
	if commit == "" && recovery.scope.snapshot.WorktreeState == storage.WorktreeClean {
		commit = recovery.scope.snapshot.Revision
	}
	if !pinnedGitRevision.MatchString(commit) {
		recovery.fail(pending, func(source verifiedSource) error {
			return fmt.Errorf("source %q has changed since snapshot %s and no pinned Git revision can recover it", source.path, source.snapshot)
		})
		return
	}
	repository, err := git.Discover(ctx, git.DiscoverOptions{Path: recovery.resolvedRoot})
	if err != nil {
		recovery.fail(pending, func(source verifiedSource) error {
			return fmt.Errorf("locate Git repository for source %q: %w", source.path, err)
		})
		return
	}
	asked, paths := recovery.repositoryPaths(repository.Root, pending)
	if len(asked) == 0 {
		return
	}
	files, err := readCommittedSources(ctx, repository.Root, commit, paths)
	if err != nil {
		recovery.fail(asked, func(source verifiedSource) error {
			return fmt.Errorf("read Git source %q at %s: %w", source.path, commit, err)
		})
		return
	}
	for position, index := range asked {
		source := recovery.sources[index]
		file, found := files[paths[position]]
		switch {
		case !found:
			recovery.reads[index].err = fmt.Errorf("read Git source %q at %s: %s is missing at the commit", source.path, commit, paths[position])
		case file.Type != "blob":
			recovery.reads[index].err = fmt.Errorf("read Git source %q at %s: %s names a %s, not a blob", source.path, commit, paths[position], file.Type)
		case contentHash(file.Content) != source.hash:
			recovery.reads[index].err = fmt.Errorf("git source %q at %s does not match indexed content hash", source.path, commit)
		default:
			recovery.reads[index] = sourceRead{content: file.Content, origin: "git"}
		}
	}
}

// repositoryPaths are the repository-relative paths of the pending sources, and the indexes of the
// sources asked for; a source outside the repository gets its error instead.
func (recovery *gitSources) repositoryPaths(repoRoot string, pending []int) ([]int, []string) {
	var asked []int
	var paths []string
	for _, index := range pending {
		source := recovery.sources[index]
		modulePath := filepath.Join(recovery.scope.location.CanonicalPath, filepath.FromSlash(source.path))
		relative, err := filepath.Rel(repoRoot, modulePath)
		if err != nil || !filepath.IsLocal(relative) {
			recovery.reads[index].err = fmt.Errorf("source %q escapes Git repository %q", source.path, repoRoot)
			continue
		}
		asked = append(asked, index)
		paths = append(paths, filepath.ToSlash(relative))
	}
	return asked, paths
}

func (recovery *gitSources) fail(indexes []int, reason func(verifiedSource) error) {
	for _, index := range indexes {
		recovery.reads[index] = sourceRead{err: reason(recovery.sources[index])}
	}
}

// readCommittedSources reads the files at the repository-relative paths of commit.
func readCommittedSources(ctx context.Context, repoRoot, commit string, paths []string) (map[string]git.LocalFile, error) {
	ctx, finish := progress.Begin(ctx, "Git", 0)
	defer finish()
	progress.Item(ctx, fmt.Sprintf("Reading %d source blobs", len(paths)))
	return git.ReadLocalFiles(ctx, git.LocalFilesOptions{Root: repoRoot, Commit: commit, Files: paths})
}
