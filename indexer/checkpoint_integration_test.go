package indexer

import (
	"context"
	"os"
	"path/filepath"

	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/uir/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type checkpointTestRequest struct {
	engine  *Indexer
	options ModuleOptions
}

func checkpointTestRun(ctx context.Context, request checkpointTestRequest) ([]ModuleResult, *rpchttp.Timings) {
	GinkgoHelper()
	run, err := StartModulesTask(ctx, request.engine, []ModuleOptions{request.options})
	Expect(err).NotTo(HaveOccurred())
	waiting, timings := rpchttp.WithTimings(ctx)
	results, err := run.Wait(waiting)
	Expect(err).NotTo(HaveOccurred())
	return results, timings
}

var _ = Describe("Index checkpoints", func() {
	It("reuses versioned dependencies after their temporary worktrees are removed", func(ctx SpecContext) {
		database := openIndexerDB(ctx, indexerSQLiteOptions())
		base := canonicalTempDir()
		proxy, pricing, shop := filepath.Join(base, "proxy"), filepath.Join(base, "pricing"), filepath.Join(base, "shop")
		useModuleProxy(proxy)
		writeTaggedModule(ctx, proxy, pricing, "example.org/pricing", "")
		writeVersionedConsumer(ctx, shop, "shop", "example.org/pricing")
		gitOutput(ctx, shop, "init")
		commitPaths(ctx, shop, "initial", ".")
		engine, err := New(database)
		Expect(err).NotTo(HaveOccurred())
		indexOnce(ctx, engine, pricing)
		request := checkpointTestRequest{engine, ModuleOptions{Path: shop, Reason: storage.ReasonReindex}}
		first, _ := checkpointTestRun(ctx, request)
		again, timings := checkpointTestRun(ctx, request)
		Expect(again).To(ConsistOf(And(HaveField("SnapshotID", first[0].SnapshotID), HaveField("Unchanged", true))))
		calls, _ := timings.Counter("fingerprint-reuse", "calls")
		Expect(calls).To(Equal(int64(1)))
	})

	DescribeTable("skips discovery and dependencies across indexers for unchanged dirty checkout inputs", func(ctx SpecContext, options func() storage.DBOptions) {
		database := openIndexerDB(ctx, options())
		workspace := canonicalTempDir()
		writeTwoPackageModule(workspace)
		gitOutput(ctx, workspace, "init")
		commitPaths(ctx, workspace, "initial", "go.mod", "cart.go", "checkout.go", "tax/tax.go")
		writeFile(filepath.Join(workspace, "untracked.go"), "package shop\nfunc Untracked() {}\n")
		var first []ModuleResult
		for iteration := range 3 {
			engine, err := New(database)
			Expect(err).NotTo(HaveOccurred())
			run, err := StartModulesTask(ctx, engine, []ModuleOptions{{Path: workspace, IncludeTests: true, Reason: storage.ReasonReindex}})
			Expect(err).NotTo(HaveOccurred())
			waiting, timings := rpchttp.WithTimings(ctx)
			results, err := run.Wait(waiting)
			Expect(err).NotTo(HaveOccurred())
			if iteration == 0 {
				first = results
			} else {
				Expect(results).To(ConsistOf(And(HaveField("SnapshotID", first[0].SnapshotID), HaveField("Unchanged", true))))
				for _, phase := range []string{"discover", "dependencies", "typecheck", "verify-inputs"} {
					calls, _ := timings.Counter(phase, "calls")
					Expect(calls).To(BeZero(), phase)
				}
			}
		}
	}, Entry("SQLite", indexerSQLiteOptions), Entry("PostgreSQL", indexerPostgresOptions))

	// checkpointChange changes one input of a cached request over the app and lib checkouts of a workspace.
	type checkpointChange struct {
		name  string
		apply func(ctx SpecContext, engine *Indexer, workspace string, options *ModuleOptions)
	}
	// checkpointChanges apply in order to one indexed workspace. Every change but force leaves a request the
	// next run caches again, so force, which never reuses, comes last.
	checkpointChanges := []checkpointChange{
		{"untracked addition", func(_ SpecContext, _ *Indexer, workspace string, _ *ModuleOptions) {
			writeFile(filepath.Join(workspace, "app", "new.go"), "package app\nfunc Added() {}\n")
		}},
		{"dependency source", func(_ SpecContext, _ *Indexer, workspace string, _ *ModuleOptions) {
			writeFile(filepath.Join(workspace, "lib", "main.go"), "package lib\nfunc Base() int { return 2 }\n")
		}},
		{"ignored workspace manifest", func(_ SpecContext, _ *Indexer, workspace string, _ *ModuleOptions) {
			file := filepath.Join(workspace, "go.work")
			content, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			writeFile(file, string(content)+"\n// changed workspace\n")
		}},
		{"HEAD commit", func(ctx SpecContext, _ *Indexer, workspace string, _ *ModuleOptions) {
			app := filepath.Join(workspace, "app")
			writeFile(filepath.Join(app, "README.md"), "metadata\n")
			commitPaths(ctx, app, "metadata", "README.md")
		}},
		{"saved snapshot head", func(ctx SpecContext, engine *Indexer, workspace string, _ *ModuleOptions) {
			app := filepath.Join(workspace, "app")
			_, err := engine.IndexModules(ctx, ModuleOptions{Path: app, ExactLocation: app, IncludeTests: true, Reason: storage.ReasonReindex})
			Expect(err).NotTo(HaveOccurred())
		}},
		{"test selection", func(_ SpecContext, _ *Indexer, _ string, options *ModuleOptions) { options.IncludeTests = true }},
		{"force", func(_ SpecContext, _ *Indexer, _ string, options *ModuleOptions) { options.Force = true }},
	}

	It("invalidates a cached request when an input changes, and caches the changed request again", func(ctx SpecContext) {
		database := openIndexerDB(ctx, indexerSQLiteOptions())
		workspace := canonicalTempDir()
		writeCheckouts(ctx, workspace, map[string][2]string{
			"lib": {"", "package lib\nfunc Base() int { return 1 }\n"},
			"app": {"\nrequire example.org/lib v0.0.0\n", "package app\nimport \"example.org/lib\"\nfunc Value() int { return lib.Base() }\n"},
		})
		engine, err := New(database)
		Expect(err).NotTo(HaveOccurred())
		request := checkpointTestRequest{engine, ModuleOptions{Path: filepath.Join(workspace, "app"), Reason: storage.ReasonReindex}}
		checkpointTestRun(ctx, request)
		for _, change := range checkpointChanges {
			By(change.name)
			_, warm := checkpointTestRun(ctx, request)
			reused, _ := warm.Counter("fingerprint-reuse", "calls")
			Expect(reused).To(Equal(int64(1)), "before %s, the unchanged request is cached", change.name)
			change.apply(ctx, engine, workspace, &request.options)
			_, changed := checkpointTestRun(ctx, request)
			discovered, _ := changed.Counter("discover", "calls")
			Expect(discovered).To(BeNumerically(">", 0), "after %s, the request takes the normal indexing path", change.name)
		}
	})
})
