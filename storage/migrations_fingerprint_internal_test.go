package storage

import (
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("migrations fingerprint", func() {
	schema := func(files map[string]string) fstest.MapFS {
		fsys := fstest.MapFS{}
		for name, body := range files {
			fsys["migrations/"+name] = &fstest.MapFile{Data: []byte(body)}
		}
		return fsys
	}
	base := map[string]string{"01_a.hcl": `table "a" {}`, "02_b.hcl": `table "b" {}`}

	DescribeTable("changes exactly when the migrations change",
		func(changed map[string]string, differs bool) {
			before, err := migrationsFingerprint(schema(base))
			Expect(err).NotTo(HaveOccurred())
			after, err := migrationsFingerprint(schema(changed))
			Expect(err).NotTo(HaveOccurred())
			Expect(after != before).To(Equal(differs))
		},
		Entry("the same files", map[string]string{"01_a.hcl": `table "a" {}`, "02_b.hcl": `table "b" {}`}, false),
		Entry("an edited file", map[string]string{"01_a.hcl": `table "a" { column "x" {} }`, "02_b.hcl": `table "b" {}`}, true),
		Entry("a renamed file", map[string]string{"01_a.hcl": `table "a" {}`, "03_b.hcl": `table "b" {}`}, true),
		Entry("content moved between files", map[string]string{"01_a.hcl": `table "a" {}table "b" {}`, "02_b.hcl": ``}, true),
		Entry("an added file", map[string]string{"01_a.hcl": `table "a" {}`, "02_b.hcl": `table "b" {}`, "03_c.hcl": `table "c" {}`}, true),
	)

	It("fingerprints the embedded migrations", func() {
		Expect(MigrationsFingerprint()).To(MatchRegexp(`^[0-9a-f]{64}$`))
	})
})
