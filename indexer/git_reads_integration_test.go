package indexer

import (
	"os/exec"
	"path/filepath"

	"github.com/flanksource/uir/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Git reads of an index run", func() {
	It("reads a checkout's status once to index it and once to confirm the checkpoint, and its visible files once", func(ctx SpecContext) {
		database := openIndexerDB(ctx, indexerSQLiteOptions())
		app := filepath.Join(canonicalTempDir(), "app")
		writeModule(app, "example.org/app", "", "package app\n\nfunc Value() int { return 1 }\n")
		output, err := exec.CommandContext(ctx, "git", "-C", app, "init", "-q").CombinedOutput()
		Expect(err).ToNot(HaveOccurred(), string(output))
		commitCheckout(ctx, app, "test: checkout")
		engine, err := New(database)
		Expect(err).NotTo(HaveOccurred())

		_, timings := checkpointTestRun(ctx, checkpointTestRequest{engine, ModuleOptions{Path: app, Reason: storage.ReasonAdd}})
		reads := map[string]int64{}
		for _, metric := range []string{"git_status", "git_ls_files"} {
			reads[metric], _ = timings.Counter(metric, "ops")
		}
		Expect(reads).To(Equal(map[string]int64{"git_status": 2, "git_ls_files": 1}),
			"the checkpoint reads the status again after the run, so it never records inputs that changed during it")
	})
})
