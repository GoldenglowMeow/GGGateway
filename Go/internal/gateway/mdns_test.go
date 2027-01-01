package gateway

import (
	"strings"
	"testing"
)

func TestMDNSSettingsPersistAndValidate(t *testing.T) {
	g, _ := testPorts(t, false)
	c := g.Snapshot()
	name := c.MDNSDefault
	if !strings.HasPrefix(name, "gg-") || len(name) != 7 || !validMDNSName.MatchString(name) || c.Options.MDNS {
		t.Fatal("bad installation defaults")
	}
	o := c.Options
	o.MDNS = true
	o.MDNSName = " Test-1 "
	must(t, g.Configure(o))
	loaded, err := g.store.Load()
	must(t, err)
	if loaded.Options.MDNSName != "test-1" || loaded.MDNSDefault != name || g.DesktopStatus().MDNSURL != "" {
		t.Fatal("disabled LAN or default changed")
	}
	for _, bad := range []string{"-abc", "abc-", "abc.local", "a b", "a/b", "K", "网关", strings.Repeat("a", 64)} {
		o.MDNSName = bad
		if g.Configure(o) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	o.MDNSName = name
	must(t, g.Configure(o))
	if g.Snapshot().Options.MDNSName != "" || g.Snapshot().MDNSDefault != name {
		t.Fatal("reset failed")
	}
	c = g.Snapshot()
	c.MDNSDefault = ""
	must(t, g.store.Save(c))
	first, err := g.store.Load()
	must(t, err)
	second, err := g.store.Load()
	must(t, err)
	if first.MDNSDefault == "" || first.MDNSDefault != second.MDNSDefault {
		t.Fatal("old data not assigned stable hostname")
	}
}
