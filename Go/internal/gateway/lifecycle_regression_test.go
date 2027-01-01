package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
)

func TestSettingsConflictAtomicAcrossConnections(t *testing.T) {
	dir := t.TempDir()
	open := func() *Store {
		s, e := OpenStore(dir)
		must(t, e)
		t.Cleanup(func() { s.Close() })
		return s
	}
	a := open()
	first, err := New(a)
	must(t, err)
	t.Cleanup(first.Close)
	b := open()
	second, err := New(b)
	must(t, err)
	t.Cleanup(second.Close)
	orig := second.Snapshot()
	opts := first.Snapshot().Options
	opts.Retries = 7
	must(t, first.Configure(opts))
	other := orig.Options
	other.IdleMinutes = 23
	if err := second.Configure(other); !errors.Is(err, errConfigConflict) {
		t.Fatalf("stale writer: %v", err)
	}
	if second.Snapshot().Options.IdleMinutes != orig.Options.IdleMinutes {
		t.Fatal("failed save changed memory")
	}
	opts.Retries = 8
	must(t, first.Configure(opts))
	fresh, err := b.Load()
	must(t, err)
	if fresh.Options.Retries != 8 || fresh.Options.IdleMinutes != orig.Options.IdleMinutes {
		t.Fatal("changed disk state")
	}
	firstCopy := fresh.clone()
	secondCopy := fresh.clone()
	start := make(chan struct{})
	done := make(chan error, 2)
	go func() { <-start; done <- a.saveConfig(&firstCopy) }()
	go func() { <-start; done <- b.saveConfig(&secondCopy) }()
	close(start)
	x, y := <-done, <-done
	if !((x == nil && errors.Is(y, errConfigConflict)) || (y == nil && errors.Is(x, errConfigConflict))) {
		t.Fatalf("writers returned %v, %v", x, y)
	}
}

func TestExistingSettingsMigrateAndLegacyWritesInvalidateSnapshot(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	must(t, err)
	c, err := s.Load()
	must(t, err)
	c.Options.Retries = 8
	must(t, s.saveConfig(&c))
	// Recreate the pre-revision schema in this temporary database only.
	_, err = s.db.Exec("DROP TRIGGER settings_written; DROP TRIGGER settings_updated; DROP TABLE settings_revision")
	must(t, err)
	must(t, s.Close())
	s, err = OpenStore(dir)
	must(t, err)
	defer s.Close()
	loaded, err := s.Load()
	must(t, err)
	if loaded.Options.Retries != 8 || loaded.diskRevision != 1 {
		t.Fatal("old settings not adopted")
	}
	newer := loaded.clone()
	newer.Options.Retries = 3
	p, err := s.seal("settings", newer)
	must(t, err)
	_, err = s.db.Exec("INSERT OR REPLACE INTO settings(id,payload) VALUES(1,?)", p)
	must(t, err)
	if !errors.Is(s.saveConfig(&loaded), errConfigConflict) {
		t.Fatal("older client write was overwritten")
	}
	fresh, err := s.Load()
	must(t, err)
	if fresh.Options.Retries != 3 {
		t.Fatal("newer settings lost")
	}
}

type terminalListener struct{ err error }

func (l *terminalListener) Accept() (net.Conn, error) { return nil, l.err }
func (*terminalListener) Close() error                { return nil }
func (*terminalListener) Addr() net.Addr              { return &net.TCPAddr{IP: net.IPv6loopback, Port: 18080} }

func TestOnlyLiveRequiredListenerCanStopService(t *testing.T) {
	g, _ := testPorts(t, false)
	b := binding{"::1", 18080}
	for _, tc := range []struct {
		name                             string
		required, retired, closed, fatal bool
	}{
		{"required", true, false, false, true},
		{"normal-close", true, false, true, false},
		{"retired", true, true, false, false},
		{"optional", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &terminalListener{errors.New("accept failed")}
			if tc.closed {
				l.err = net.ErrClosed
			}
			s := &HTTPServer{server: &http.Server{}, gateway: g, sockets: map[binding]net.Listener{b: l}, desired: map[binding]bool{b: tc.required}, failed: make(chan error, 1)}
			if tc.retired {
				s.sockets[b] = &terminalListener{}
			}
			err := s.server.Serve(l)
			if retry := s.retryListener(b, l, err); retry == tc.required {
				t.Fatalf("retry=%v required=%v", retry, tc.required)
			}
			if !tc.required && s.sockets[b] != nil {
				t.Fatal("failed optional socket still installed")
			}
			if (len(s.failed) > 0) != tc.fatal {
				t.Fatalf("failure report: %v", len(s.failed))
			}
			if tc.retired && s.sockets[b] == nil {
				t.Fatal("removed replacement")
			}
			must(t, s.Shutdown(context.Background()))
		})
	}
}
