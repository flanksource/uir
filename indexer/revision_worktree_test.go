package indexer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("revision worktree cleanup", func() {
	var checkout, scratch, head string

	BeforeEach(func(ctx SpecContext) {
		checkout = canonicalTempDir()
		scratch = canonicalTempDir()
		gitOutput(ctx, checkout, "init")
		writeFile(filepath.Join(checkout, "snapshot.txt"), "historical snapshot\n")
		head = commitPaths(ctx, checkout, "test: snapshot", "snapshot.txt")
	})

	// smudgeSnapshot makes checking out snapshot.txt run script as a required smudge filter, from a
	// commit it returns.
	smudgeSnapshot := func(ctx SpecContext, script string) string {
		GinkgoHelper()
		writeFile(filepath.Join(checkout, ".gitattributes"), "snapshot.txt filter=probe\n")
		commit := commitPaths(ctx, checkout, "test: filter the snapshot", ".gitattributes")
		filter := filepath.Join(canonicalTempDir(), "smudge")
		Expect(os.WriteFile(filter, []byte(script), 0o755)).To(Succeed())
		gitOutput(ctx, checkout, "config", "filter.probe.smudge", filter)
		gitOutput(ctx, checkout, "config", "filter.probe.required", "true")
		return commit
	}

	It("removes the registration and the scratch when checking out the commit fails", func(ctx SpecContext) {
		commit := smudgeSnapshot(ctx, "#!/bin/sh\nexit 1\n")

		_, err := revisionWorktree(ctx, revisionWorktreeOptions{Repository: checkout, Commit: commit, Directory: scratch})

		Expect(err).To(HaveOccurred())
		Expect(strings.Count(gitOutput(ctx, checkout, "worktree", "list", "--porcelain"), "worktree ")).To(Equal(1))
		entries, err := os.ReadDir(scratch)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})

	It("never runs the checkout's hooks in a scratch worktree", func(ctx SpecContext) {
		hooks := canonicalTempDir()
		marker := filepath.Join(hooks, "ran")
		Expect(os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755)).To(Succeed())
		gitOutput(ctx, checkout, "config", "core.hooksPath", hooks)

		prepared, err := revisionWorktree(ctx, revisionWorktreeOptions{Repository: checkout, Commit: head, Directory: scratch})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(prepared.cleanup)

		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("removes its missing locked registration after cancellation without pruning other worktrees", func(ctx SpecContext) {
		other := filepath.Join(canonicalTempDir(), "other")
		gitOutput(ctx, checkout, "worktree", "add", "--detach", other, head)
		Expect(os.RemoveAll(other)).To(Succeed())
		workCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		prepared, err := revisionWorktree(workCtx, revisionWorktreeOptions{Repository: checkout, Commit: head, Directory: scratch})
		Expect(err).NotTo(HaveOccurred())
		gitOutput(ctx, checkout, "worktree", "lock", "--reason", "initializing", prepared.worktree)
		Expect(os.RemoveAll(prepared.worktree)).To(Succeed())
		cancel()

		Expect(prepared.cleanup()).To(Succeed())

		listed := gitOutput(ctx, checkout, "worktree", "list", "--porcelain")
		Expect(listed).NotTo(ContainSubstring(prepared.worktree))
		Expect(listed).To(ContainSubstring(other))
		Expect(prepared.cleanup()).To(Succeed(), "cleanup is idempotent")
	})

	It("cleans scratch when creation fails before a worktree is registered", func(ctx SpecContext) {
		_, err := revisionWorktree(ctx, revisionWorktreeOptions{Repository: checkout, Commit: "missing-revision", Directory: scratch})

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("is not a working tree"))
		entries, err := os.ReadDir(scratch)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})

	It("cleans a locked registration when creation is canceled", func(ctx SpecContext) {
		// The filter runs under the checkout git worktree add starts; it locks the registration, stops
		// git worktree add itself (the checkout's parent), and lets the checkout finish.
		commit := smudgeSnapshot(ctx, "#!/bin/sh\ncat >/dev/null\ngit worktree lock --reason initializing \"$PWD\"\n"+
			"kill -STOP \"$(ps -o ppid= -p \"$PPID\" | tr -d ' ')\"\ntouch ready\n")
		workCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		finished := make(chan error, 1)
		go func() {
			_, err := revisionWorktree(workCtx, revisionWorktreeOptions{Repository: checkout, Commit: commit, Directory: scratch})
			finished <- err
		}()
		Eventually(func() ([]string, error) {
			return filepath.Glob(filepath.Join(scratch, "uir-revision-*", "worktree", "ready"))
		}).WithTimeout(10 * time.Second).Should(HaveLen(1))
		cancel()

		// Stopped Git uses the runner's full ten-second termination grace period.
		Eventually(finished).WithTimeout(20 * time.Second).Should(Receive(MatchError(context.Canceled)))
		Expect(strings.Count(gitOutput(ctx, checkout, "worktree", "list", "--porcelain"), "worktree ")).To(Equal(1))
		entries, err := os.ReadDir(scratch)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
})
