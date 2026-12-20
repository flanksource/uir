package uir_test

import (
	"fmt"
	"github.com/flanksource/uir"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type batchStore struct {
	values  map[string][]byte
	batches []int
}

func (s *batchStore) GetWalkBuild(string, string) ([]byte, bool, error) {
	return nil, false, fmt.Errorf("unexpected single lookup")
}
func (s *batchStore) GetWalkBuilds(_ string, keys []string) (map[string][]byte, error) {
	s.batches = append(s.batches, len(keys))
	found := map[string][]byte{}
	for _, k := range keys {
		if v, ok := s.values[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}
func (s *batchStore) SetWalkBuild(_ string, k string, v []byte) ([]byte, error) {
	s.values[k] = v
	return v, nil
}
func (s *batchStore) DeleteWalkBuild(_ string, k string) error { delete(s.values, k); return nil }

var _ = Describe("bounded build prefetch", func() {
	It("reads hits and misses once per window without retaining an expired window", func() {
		store := &batchStore{values: map[string][]byte{}}
		req := uir.WalkBuild[string, string]{Kind: "rule", Cache: store}
		for pass := range 2 {
			cache, err := req.Prefetch([]string{"a", "b"})
			Expect(err).NotTo(HaveOccurred())
			for _, digest := range []string{"a", "b"} {
				r := req
				r.Cache, r.Digest = cache, digest
				value, hit, err := r.Resolve(func() (string, error) { return digest, nil })
				Expect(err).NotTo(HaveOccurred())
				Expect(hit).To(Equal(pass == 1))
				Expect(value).To(Equal(digest))
			}
		}
		Expect(store.batches).To(Equal([]int{2, 2}))
		_, err := req.Prefetch(make([]string, uir.BuildWindow+1))
		Expect(err).To(HaveOccurred())
	})
})
