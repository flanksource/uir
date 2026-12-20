package storage_test

import (
	"strings"
	"time"

	"github.com/flanksource/uir/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("artifact blobs", func() {
	DescribeTable("verifies content, refreshes live entries and replaces expired bytes", func(ctx SpecContext, opts func() storage.DBOptions) {
		db := openDB(ctx, opts())
		store := storage.Artifacts{Kind: "ast", TTL: time.Hour}
		body := strings.Repeat("generated", 1000)
		key := digest(body)
		items := map[string][]byte{key: []byte(body)}
		existing, err := store.Insert(ctx, db, items)
		Expect(err).NotTo(HaveOccurred())
		Expect(existing).To(BeEmpty())
		Expect(store.Insert(ctx, db, items)).To(Equal([]string{key}))
		Expect(store.Read(ctx, db, []string{key}, false)).To(Equal(items))
		Expect(store.Read(ctx, db, []string{key}, true)).To(Equal(map[string][]byte{key: nil}))
		stamp := time.Now().Add(-time.Second)
		Expect(db.Exec("UPDATE artifact_blobs SET touched_at=?, expires_at=?", stamp.UnixMilli(), stamp.Add(store.TTL).UnixMilli()).Error).To(Succeed())
		Expect(store.Read(ctx, db, []string{key}, false)).To(Equal(items))
		var touched int64
		Expect(db.Raw("SELECT touched_at FROM artifact_blobs").Row().Scan(&touched)).To(Succeed())
		Expect(touched).To(Equal(stamp.UnixMilli()), "a hot read should not rewrite the lease")
		Expect(db.Exec("UPDATE artifact_blobs SET touched_at=?, expires_at=?", stamp.Add(-30*time.Minute).UnixMilli(), stamp.Add(30*time.Minute).UnixMilli()).Error).To(Succeed())
		Expect(store.Read(ctx, db, []string{key}, true)).To(HaveKey(key))
		Expect(db.Raw("SELECT touched_at FROM artifact_blobs").Row().Scan(&touched)).To(Succeed())
		Expect(touched).To(BeNumerically(">", stamp.UnixMilli()))
		Expect(db.Exec("UPDATE artifact_blobs SET content=?", []byte("broken")).Error).To(Succeed())
		_, err = store.Read(ctx, db, []string{key}, false)
		Expect(err).To(HaveOccurred())
		Expect(db.Exec("UPDATE artifact_blobs SET expires_at=1").Error).To(Succeed())
		Expect(store.Read(ctx, db, []string{key}, false)).To(BeEmpty())
		Expect(store.Insert(ctx, db, items)).To(BeEmpty())
		Expect(store.Read(ctx, db, []string{key}, false)).To(Equal(items))
	}, Entry("SQLite", sqliteOptions("artifacts.db")), Entry("PostgreSQL", postgresOptions("uir_artifacts")))
})
