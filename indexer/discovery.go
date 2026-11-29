package indexer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/uir/internal/progress"

	"github.com/flanksource/uir/storage"
	"golang.org/x/mod/modfile"
)

// discoveredRoot is one root publication registers and indexes: a Go module found on disk, or the root
// a Publication names, whose LocalPath is then its URI and Kind storage.LocationExternal. Name is the
// root's display name when publication registers it.
type discoveredRoot struct {
	AnalysisMode      storage.AnalysisMode
	RootKey           string
	Name              string
	ParentRootKey     string
	MountPath         string
	LocalPath         string
	Kind              string
	Revision          string
	GitCommit         string
	ModuleVersion     string
	Historical        bool
	ModFile           string
	LastModifiedAt    time.Time
	WorktreeState     storage.WorktreeState
	RepositoryURI     string
	ContentSetHash    string
	ConfigurationHash string
	Dependencies      []dependencyObservation
	Variant           buildVariant
	WorkFile          string
	Files             []discoveredFile
}

type discoveredFile struct {
	retained     bool
	AbsolutePath string
	PathKey      string
	PackagePath  string
	Content      []byte
	ContentHash  string
	SizeBytes    int64
	ModifiedAt   time.Time
	GitPath      string
}

func populateRoot(ctx context.Context, root *discoveredRoot, roots []discoveredRoot, options discoveryOptions) error {
	ctx, finish := progress.Begin(ctx, "Filesystem", 0)
	defer finish()
	if options.Source == nil {
		if err := observeCheckpoint(ctx, root.LocalPath); err != nil {
			return err
		}
	}
	if options.Source == nil {
		checkout, err := readCheckout(ctx, root.LocalPath)
		if err != nil && !errors.Is(err, git.ErrNotRepository) {
			return fmt.Errorf("read the Git checkout of root %q: %w", root.RootKey, err)
		}
		root.GitCommit, root.Revision, root.RepositoryURI = checkout.Head, checkout.Head, checkout.Origin
	} else {
		setSourceIdentity(root, *options.Source)
	}
	visible, err := discoveryVisibility(ctx, root.LocalPath, options.Source)
	if err != nil {
		return err
	}
	moduleCache := map[string]string{}
	err = filepath.WalkDir(root.LocalPath, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if root.AnalysisMode != "" && current != root.LocalPath {
				if _, err := os.Stat(filepath.Join(current, "go.mod")); err == nil {
					return filepath.SkipDir
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			if current != root.LocalPath && !visible.Contains(current) {
				return filepath.SkipDir
			}
			return rootDirectoryAction(current, entry.Name(), root.LocalPath, roots)
		}
		if filepath.Ext(entry.Name()) != ".go" || (!options.IncludeTests && strings.HasSuffix(entry.Name(), "_test.go")) {
			return nil
		}
		if !visible.Contains(current) {
			return nil
		}
		progress.Item(ctx, current)
		file, err := readDiscoveredFile(current, root.LocalPath, entry, moduleCache)
		if err != nil {
			return err
		}
		root.Files = append(root.Files, file)
		progress.Advance(ctx, 1)
		return nil
	})
	if err != nil {
		return fmt.Errorf("discover Go sources in root %q: %w", root.RootKey, err)
	}
	sort.Slice(root.Files, func(i, j int) bool { return root.Files[i].PathKey < root.Files[j].PathKey })
	if options.Source == nil {
		if root.WorktreeState, err = worktreeState(ctx, root.LocalPath, root.GitCommit); err != nil {
			return err
		}
	}
	environment, err := readGoEnvironmentWithWork(ctx, root.LocalPath, options.Source != nil)
	if err != nil {
		return fmt.Errorf("root %q: %w", root.RootKey, err)
	}
	manifests, err := readManifests(root.LocalPath, environment.WorkFile)
	if err != nil {
		return fmt.Errorf("root %q: %w", root.RootKey, err)
	}
	root.ContentSetHash = contentSetHash(root.Files, manifests)
	for _, file := range root.Files {
		if file.ModifiedAt.After(root.LastModifiedAt) {
			root.LastModifiedAt = file.ModifiedAt
		}
	}
	for _, manifest := range manifests {
		if manifest.ModifiedAt.After(root.LastModifiedAt) {
			root.LastModifiedAt = manifest.ModifiedAt
		}
	}
	if options.Source == nil && root.GitCommit != "" && environment.WorkFile != "" {
		dirty, err := workspaceManifestDirty(ctx, root.LocalPath, root.GitCommit, environment.WorkFile)
		if err != nil {
			return err
		}
		if dirty {
			root.WorktreeState = storage.WorktreeDirty
		}
	}
	if options.Source == nil && root.WorktreeState == storage.WorktreeDirty {
		root.Revision = dirtyRevision(root.GitCommit, root.LastModifiedAt)
	}
	environment.Variant.BuildTags = options.Tags
	root.ConfigurationHash = configurationHash(options.IncludeTests, environment.Variant)
	root.Variant, root.WorkFile = environment.Variant, environment.WorkFile
	if options.Source == nil && root.AnalysisMode == "" {
		if err := observeCheckpointWorkspace(ctx, *root); err != nil {
			return err
		}
	}
	return nil
}

func workspaceManifestDirty(ctx context.Context, directory, commit, workFile string) (bool, error) {
	checkout, err := readCheckout(ctx, directory)
	if err != nil {
		return false, fmt.Errorf("find Git root for workspace of %q: %w", directory, err)
	}
	manifests := map[string]string{}
	for _, candidate := range []string{workFile, workFile + ".sum"} {
		relative, err := filepath.Rel(checkout.Root, candidate)
		if err != nil || !filepath.IsLocal(relative) {
			return true, nil
		}
		manifests[candidate] = filepath.ToSlash(relative)
	}
	committed, err := git.ReadLocalFiles(ctx, git.LocalFilesOptions{Root: checkout.Root, Commit: commit, Files: slices.Collect(maps.Values(manifests))})
	if err != nil {
		return false, fmt.Errorf("read workspace manifests of %q at %s: %w", directory, commit, err)
	}
	for candidate, relative := range manifests {
		current, err := os.ReadFile(candidate)
		if err != nil && !os.IsNotExist(err) {
			return false, fmt.Errorf("read workspace manifest %q: %w", candidate, err)
		}
		file, tracked := committed[relative]
		if !tracked && os.IsNotExist(err) {
			continue
		}
		if !tracked || os.IsNotExist(err) || !bytes.Equal(current, file.Content) {
			return true, nil
		}
	}
	return false, nil
}

func rootDirectoryAction(current, name, currentRoot string, roots []discoveredRoot) error {
	if current != currentRoot && isNestedRoot(current, currentRoot, roots) {
		return filepath.SkipDir
	}
	if current != currentRoot && shouldSkipDirectory(name) {
		return filepath.SkipDir
	}
	return nil
}

func readDiscoveredFile(current, rootPath string, entry fs.DirEntry, moduleCache map[string]string) (discoveredFile, error) {
	content, err := os.ReadFile(current)
	if err != nil {
		return discoveredFile{}, err
	}
	pathKey, err := filepath.Rel(rootPath, current)
	if err != nil {
		return discoveredFile{}, err
	}
	stat, err := entry.Info()
	if err != nil {
		return discoveredFile{}, err
	}
	return discoveredFile{
		AbsolutePath: current, PathKey: filepath.ToSlash(pathKey),
		PackagePath: packagePath(current, rootPath, moduleCache), Content: content,
		ContentHash: hashBytes(content), SizeBytes: stat.Size(), ModifiedAt: stat.ModTime().UTC(),
	}, nil
}

func packagePath(filePath, rootPath string, cache map[string]string) string {
	directory := filepath.Dir(filePath)
	for current := directory; pathWithin(current, rootPath); current = filepath.Dir(current) {
		if module, ok := cache[current]; ok {
			return joinModulePath(module, current, directory)
		}
		goModPath := filepath.Join(current, "go.mod")
		content, err := os.ReadFile(goModPath)
		if err == nil {
			parsed, parseErr := modfile.Parse(goModPath, content, nil)
			if parseErr == nil && parsed.Module != nil {
				cache[current] = parsed.Module.Mod.Path
				return joinModulePath(parsed.Module.Mod.Path, current, directory)
			}
		}
		if current == rootPath {
			break
		}
	}
	relative, err := filepath.Rel(rootPath, directory)
	if err != nil || relative == "." {
		return filepath.Base(rootPath)
	}
	return filepath.ToSlash(relative)
}

func joinModulePath(module, moduleDirectory, packageDirectory string) string {
	relative, err := filepath.Rel(moduleDirectory, packageDirectory)
	if err != nil || relative == "." {
		return module
	}
	return strings.TrimSuffix(module, "/") + "/" + filepath.ToSlash(relative)
}

func declaredSubmodule(parentPath, rootPath string) bool {
	content, err := os.ReadFile(filepath.Join(parentPath, ".gitmodules"))
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(parentPath, rootPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(content), "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if found && strings.TrimSpace(key) == "path" && filepath.Clean(strings.TrimSpace(value)) == filepath.Clean(relative) {
			return true
		}
	}
	return false
}

func pathWithin(path, parent string) bool {
	relative, err := filepath.Rel(parent, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func isNestedRoot(path, currentRoot string, roots []discoveredRoot) bool {
	for _, root := range roots {
		if root.LocalPath == path && root.LocalPath != currentRoot {
			return true
		}
	}
	return false
}

func isGitRoot(path string) bool {
	_, err := os.Lstat(filepath.Join(path, ".git"))
	return err == nil
}

func shouldSkipDirectory(name string) bool {
	return name == ".git" || name == "testdata" || name == "vendor" ||
		(strings.HasPrefix(name, ".") && name != ".") || strings.HasPrefix(name, "_")
}

func shouldSkipRootDiscovery(name string) bool {
	return name == ".git" || name == "testdata" ||
		(strings.HasPrefix(name, ".") && name != ".") || strings.HasPrefix(name, "_")
}

// worktreeState reports whether the module's files are exactly its revision's files: Git reports no
// change under the directory. An untracked file the module would index is such a change, because
// the run indexes only visible files and Git reports every untracked one it does not ignore. Without a
// revision the module is not in a Git checkout (or the checkout has no commit), so the state is
// unknown.
func worktreeState(ctx context.Context, directory, revision string) (storage.WorktreeState, error) {
	if revision == "" {
		return storage.WorktreeUnknown, nil
	}
	checkout, err := readCheckout(ctx, directory)
	if err != nil {
		return "", fmt.Errorf("read Git worktree state of %q: %w", directory, err)
	}
	if checkout.ChangedUnder(directory) {
		return storage.WorktreeDirty, nil
	}
	return storage.WorktreeClean, nil
}

func hashBytes(content []byte) string {
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:])
}
