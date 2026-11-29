package symboldiff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	commonsgit "github.com/flanksource/commons-db/git"

	"github.com/flanksource/uir/internal/progress"

	"golang.org/x/mod/modfile"
)

// GitLocator reads a patch's sides from the git repository holding a directory: every blob through one
// git cat-file --batch process, and a worktree diff's new sides, which git does not have, from the
// worktree, hashed by one git hash-object process to prove they are still the patch's bytes. The
// worktree's go.mod files name each file's package.
type GitLocator struct {
	toplevel string
	modules  map[string]string
}

var _ SourceLocator = (*GitLocator)(nil)

// gitCommand builds every git process the package starts; tests count them through it.
var gitCommand = func(ctx context.Context, directory string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, "git", append([]string{"-C", directory}, args...)...)
	command.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return command
}

// blobID is an index line's object id, abbreviated or full.
var blobID = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

func NewGitLocator(ctx context.Context, directory string) (*GitLocator, error) {
	repository, err := commonsgit.Discover(ctx, commonsgit.DiscoverOptions{Path: directory})
	if err != nil {
		return nil, fmt.Errorf("a patch's blobs are read from the git repository holding %q: %w", directory, err)
	}
	return &GitLocator{toplevel: repository.Root, modules: map[string]string{}}, nil
}

func runGit(ctx context.Context, directory, stdin string, args ...string) ([]byte, error) {
	ctx, finish := progress.Begin(ctx, "Git", 0)
	defer finish()
	progress.Item(ctx, strings.Join(args, " "))
	return gitRun{directory: directory, stdin: stdin}.output(ctx, args...)
}

// gitRun is one git process: the directory it runs in, its stdin, and environment added to the default.
type gitRun struct {
	directory, stdin string
	env              []string
}

func (run gitRun) output(ctx context.Context, args ...string) ([]byte, error) {
	command := gitCommand(ctx, run.directory, args...)
	command.Stdin = strings.NewReader(run.stdin)
	command.Env = append(command.Env, run.env...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s in %q: %w: %s", strings.Join(args, " "), run.directory, err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}

// Read reads every request's blob through one git cat-file process, in order. A new side git does not
// have is read from the worktree; a missing old side is an error.
func (locator *GitLocator) Read(ctx context.Context, requests []BlobRequest) ([]Blob, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	ids := make([]string, len(requests))
	for index, request := range requests {
		if !blobID.MatchString(request.ID) || presentBlob(request.ID) == "" {
			return nil, fmt.Errorf("%s side of %s: %q is not the id of a present blob", sideLabel(request), request.Path, request.ID)
		}
		ids[index] = request.ID
	}
	read, err := commonsgit.ReadLocalBlobs(ctx, commonsgit.LocalBlobsOptions{Directory: locator.toplevel, IDs: ids})
	if errors.Is(err, commonsgit.ErrAmbiguousObject) {
		return nil, fmt.Errorf("%w; produce the patch with --full-index", err)
	}
	if err != nil {
		return nil, err
	}
	blobs := make([]Blob, len(requests))
	var fallbacks []int
	for index, request := range requests {
		switch {
		case read[index].Missing && !request.New:
			return nil, fmt.Errorf("old side of %s: blob %s is missing from the repository", request.Path, request.ID)
		case read[index].Missing:
			fallbacks = append(fallbacks, index)
		default:
			blobs[index] = Blob{Content: read[index].Content}
		}
	}
	return blobs, locator.readWorktree(ctx, requests, fallbacks, blobs)
}

// readWorktree reads the new sides git does not have from the worktree, and hashes them with one git
// hash-object process: each must still hash to the patch's id.
func (locator *GitLocator) readWorktree(ctx context.Context, requests []BlobRequest, fallbacks []int, blobs []Blob) error {
	if len(fallbacks) == 0 {
		return nil
	}
	paths := make([]string, len(fallbacks))
	for position, index := range fallbacks {
		request := requests[index]
		content, err := os.ReadFile(filepath.Join(locator.toplevel, filepath.FromSlash(request.Path)))
		if err != nil {
			return fmt.Errorf("blob %s of %s is not in the repository, and its worktree file cannot be read: %w", request.ID, request.Path, err)
		}
		blobs[index] = Blob{Content: content, Worktree: true}
		paths[position] = request.Path
	}
	hashes, err := commonsgit.HashLocalFiles(ctx, commonsgit.LocalFilesHashOptions{Directory: locator.toplevel, Paths: paths})
	if err != nil {
		return err
	}
	for position, index := range fallbacks {
		if request := requests[index]; !strings.HasPrefix(hashes[position], request.ID) {
			return fmt.Errorf("worktree changed since the patch was produced: %s hashes to %s, the patch's new side is blob %s", request.Path, hashes[position], request.ID)
		}
	}
	return nil
}

// RootKey is the module of the repository's top-level go.mod.
func (locator *GitLocator) RootKey() (string, error) {
	module, err := locator.moduleAt(".")
	if err == nil && module == "" {
		err = fmt.Errorf("repository %s has no top-level go.mod to name the diff's root", locator.toplevel)
	}
	return module, err
}

// PackagePath is the import path of the directory holding file: the nearest enclosing go.mod's module
// path joined with the directory below it.
func (locator *GitLocator) PackagePath(file string) (string, error) {
	for directory := path.Dir(file); ; directory = path.Dir(directory) {
		module, err := locator.moduleAt(directory)
		if err != nil {
			return "", err
		}
		if module != "" {
			relative, err := filepath.Rel(directory, path.Dir(file))
			if err != nil {
				return "", fmt.Errorf("package of %s below module %s: %w", file, module, err)
			}
			return path.Join(module, filepath.ToSlash(relative)), nil
		}
		if directory == "." {
			return "", fmt.Errorf("%s is outside every Go module of %s", file, locator.toplevel)
		}
	}
}

// moduleAt is the module path of the worktree's go.mod in directory, "" when it has none.
func (locator *GitLocator) moduleAt(directory string) (string, error) {
	if module, found := locator.modules[directory]; found {
		return module, nil
	}
	manifest := filepath.Join(locator.toplevel, filepath.FromSlash(directory), "go.mod")
	content, err := os.ReadFile(manifest)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		locator.modules[directory] = ""
		return "", nil
	case err != nil:
		return "", err
	}
	module := modfile.ModulePath(content)
	if module == "" {
		return "", fmt.Errorf("%s has no module line", manifest)
	}
	locator.modules[directory] = module
	return module, nil
}
