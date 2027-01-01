package browser

import "testing"

func TestIdleSlotsExcludeLeases(t *testing.T) {
	p := new(process)
	for _, id := range []string{"A", "B", "C", "D"} {
		p.tabs.Store(id, &tab{session: id})
	}
	for _, id := range []string{"A", "B", "C"} {
		if p.returnSlot(id) != "" {
			t.Fatal("early eviction")
		}
	}
	if p.returnSlot("detached") != "" || p.claim("detached") {
		t.Fatal("dead tab entered idle pool")
	}
	if !p.claim("A") || p.claim("A") {
		t.Fatal("lease claimed twice")
	}
	if p.returnSlot("D") != "" || p.returnSlot("A") != "B" {
		t.Fatal("not LRU")
	}
	if p.claim("B") || !p.claim("C") {
		t.Fatal("incorrect eviction")
	}
}
