package sql

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("memo", func() {
	It("holds at most its capacity, evicting the least recently used", func() {
		m := newMemo[int](2)
		m.put("a", 1)
		m.put("b", 2)
		_, _ = m.get("a") // a is now more recent than b
		m.put("c", 3)

		lookup := func(key string) any {
			value, ok := m.get(key)
			if !ok {
				return "evicted"
			}
			return value
		}
		Expect([]any{lookup("a"), lookup("b"), lookup("c"), m.len()}).To(Equal([]any{1, "evicted", 3, 2}))
	})

	It("replaces the value of a key it holds without growing", func() {
		m := newMemo[int](2)
		m.put("a", 1)
		m.put("a", 2)

		value, ok := m.get("a")
		Expect([]any{value, ok, m.len()}).To(Equal([]any{2, true, 1}))
	})

	It("refuses a capacity that holds nothing", func() {
		Expect(func() { newMemo[int](0) }).To(PanicWith(ContainSubstring("capacity 0")))
	})
})
