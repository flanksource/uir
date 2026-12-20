package main

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("compact command", func() {
	It("reports payload savings separately from orphan counts", func(ctx SpecContext) {
		runtime := &commandRuntime{database: openCommandDatabase(ctx)}
		root := newRootCommand(runtime)
		root.SetArgs([]string{"compact", "--json"})
		output, err := captureStdout(func() error {
			return root.ExecuteContext(context.WithValue(ctx, runtimeContextKey{}, runtime))
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchJSON(`{"documents":0,"source_blobs":0,"orphan_blobs":0,"bytes_saved":0}`))
	})
})
