package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// Simulate out-of-order browser events without an installed browser.
type testEndpoint struct {
	conn net.Conn
	read *bufio.Reader
}

func newTestEndpoint(t *testing.T) (*process, testEndpoint) {
	t.Helper()
	local, peer := net.Pipe()
	p := &process{pipe: local, done: make(chan struct{})}
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	go p.read()
	t.Cleanup(func() {
		peer.Close()
		select {
		case <-p.done:
		case <-time.After(4 * time.Second):
			t.Error("CDP reader still running")
		}
	})
	return p, testEndpoint{peer, bufio.NewReader(peer)}
}

func (e testEndpoint) next(t *testing.T, method string) (int64, string) {
	t.Helper()
	data, err := e.read.ReadBytes(0)
	if err != nil {
		t.Fatal(err)
	}
	var req struct {
		ID     int64
		Method string
		Params struct{ TargetID string }
	}
	if err := json.Unmarshal(data[:len(data)-1], &req); err != nil || req.Method != method {
		t.Fatalf("expected %s, got %s: %v", method, req.Method, err)
	}
	return req.ID, req.Params.TargetID
}
func (e testEndpoint) deliver(t *testing.T, raw string) {
	t.Helper()
	if _, err := e.conn.Write(append([]byte(raw), 0)); err != nil {
		t.Fatal(err)
	}
}

func TestAbandonedTabCreation(t *testing.T) {
	p, peer := newTestEndpoint(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := p.newTab(ctx); result <- err }()
	id, _ := peer.next(t, "Target.createTarget")
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation waited for target creation")
	}
	peer.deliver(t, fmt.Sprintf(`{"id":%d,"result":{"targetId":"late-tab"}}`, id))
	id, target := peer.next(t, "Target.closeTarget")
	if target != "late-tab" {
		t.Fatalf("closed wrong target %q", target)
	}
	peer.deliver(t, fmt.Sprintf(`{"id":%d,"result":{"success":true}}`, id))
}

func TestTabFailureOnlyCancelsItsOwnCall(t *testing.T) {
	p, peer := newTestEndpoint(t)
	for _, name := range []string{"one", "two"} {
		p.tabs.Store(name, &tab{session: name, p: p, target: "page-" + name, done: make(chan struct{})})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- p.tab("one").eval(ctx, "1", nil) }()
	peer.next(t, "Runtime.evaluate")
	peer.deliver(t, `{"method":"Inspector.targetCrashed","sessionId":"one"}`)
	if err := <-result; !errors.Is(err, errTabClosed) {
		t.Fatalf("wrong error %v", err)
	}
	id, target := peer.next(t, "Target.closeTarget")
	if target != "page-one" {
		t.Fatal("closed sibling")
	}
	peer.deliver(t, fmt.Sprintf(`{"id":%d,"result":{"success":true}}`, id))
	peer.deliver(t, `{"method":"Target.detachedFromTarget","params":{"sessionId":"one"}}`)
	go func() { result <- p.tab("two").eval(ctx, "2", nil) }()
	id, _ = peer.next(t, "Runtime.evaluate")
	peer.deliver(t, fmt.Sprintf(`{"id":%d,"result":{"result":{"value":2}}}`, id))
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if p.tab("one") != nil || p.tab("two") == nil {
		t.Fatal("wrong tab registry")
	}
}

func TestTabNavigationMatchesLoaderAndFrame(t *testing.T) {
	p, peer := newTestEndpoint(t)
	page := &tab{p: p, session: "test", loaded: make(chan documentLoad, 4), done: make(chan struct{})}
	p.tabs.Store(page.session, page)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	resolved := make(chan error, 1)
	go func() { _, err := page.navigate(ctx, PageURL(0)); resolved <- err }()
	id, _ := peer.next(t, "Page.navigate")
	// Page.load can precede the navigate response. The previous document and
	// child frame are irrelevant even when delivered in the same session.
	for _, ids := range [][2]string{{"main", "previous"}, {"child", "current"}, {"main", "current"}} {
		peer.deliver(t, fmt.Sprintf(`{"method":"Page.lifecycleEvent","sessionId":"test","params":{"name":"load","frameId":%q,"loaderId":%q}}`, ids[0], ids[1]))
	}
	peer.deliver(t, fmt.Sprintf(`{"id":%d,"result":{"frameId":"main","loaderId":"current"}}`, id))
	if err := <-resolved; err != nil {
		t.Fatal(err)
	}
	if len(page.loaded) != 0 {
		t.Fatal("accepted a stale document")
	}
}

// A local stub deliberately returns its own marker to catch cross-tab routing.
func TestOfflineConcurrentTabs(t *testing.T) {
	if os.Getenv("GG_TEST_FIXTURES") == "" {
		t.Skip("no offline test renderer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var b Pool
	defer b.Close()
	const count = 5
	slots := make([]Slot, count)
	run := func(i int) error {
		marker := fmt.Sprint(i)
		page := &slots[i]
		page.AuthUser = i
		proof, err := b.Sign(ctx, page, "digest", "test", func() (obj, error) {
			return obj{"scriptDigest": "test", "entryGlobal": "localStub", "bytecode": marker, "interpreterSource": `window.localStub={a:(marker,ready)=>ready(cb=>cb('!local-'+marker))}`}, nil
		})
		if err != nil {
			return err
		}
		if proof != "!local-"+marker || !strings.Contains(page.LayoutSummary(), "topLevel=true") {
			return errors.New("wrong tab or result")
		}
		return nil
	}
	errs := make(chan error, count)
	for i := range slots {
		go func() { errs <- run(i) }()
	}
	for range slots {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	active, evicted := 0, -1
	for i := range slots {
		if slots[i].Ready() {
			active++
		} else {
			evicted = i
		}
	}
	if active != maxIdleSlots || evicted < 0 {
		t.Fatalf("kept %d idle tabs", active)
	}
	if err := run(evicted); err != nil {
		t.Fatal(err)
	}
	p := slots[evicted].p
	countTabs := func() int {
		n := 0
		p.tabs.Range(func(_, _ any) bool { n++; return true })
		return n
	}
	if n := countTabs(); n != maxIdleSlots {
		t.Fatalf("retained %d tabs after reuse", n)
	}
	for i := range slots {
		slots[i].Release()
	}
	if n := countTabs(); n != 0 {
		t.Fatalf("%d tabs not released", n)
	}
	// Target.closeTarget acknowledges the close before the final renderer exits.
	// Use a single delayed enumeration to also check the browser's own list.
	time.Sleep(300 * time.Millisecond)
	var targets struct{ TargetInfos []struct{ URL, Type string } }
	if err := p.call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		t.Fatal(err)
	}
	for _, info := range targets.TargetInfos {
		if info.Type == "page" && strings.HasPrefix(info.URL, StudioOrigin+"/") {
			t.Fatal("abandoned sign page still present in browser")
		}
	}
	b.Idle(0)
	if b.p != nil {
		t.Fatal("browser did not idle")
	}
}
