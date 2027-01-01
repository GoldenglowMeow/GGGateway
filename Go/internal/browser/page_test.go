package browser

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLocalDocumentPolicy(t *testing.T) {
	for _, idx := range []int{0, 3} {
		doc, ok := localDocument(PageURL(idx))
		if !ok || doc != slotPage || !strings.HasPrefix(PageURL(idx), StudioOrigin+"/") {
			t.Fatal("wrong sign page")
		}
	}
	if doc, ok := localDocument(StudioOrigin + "/app/_/bscframe"); !ok || doc != childPage || !strings.Contains(doc.policy, "require-trusted-types-for 'script'") {
		t.Fatal("invalid nested document policy")
	}
	for _, bad := range []string{"http://aistudio.google.com/", "https://aistudio.google.com.example.org/", "https://user@aistudio.google.com/", StudioOrigin + "/other", StudioOrigin + "/u/-1/prompts/new_chat"} {
		if _, ok := localDocument(bad); ok {
			t.Errorf("unexpected document %q", bad)
		}
	}
	if validAgent("") || validAgent("abc\nheader: x") || !validAgent("Test Browser/1.0") {
		t.Fatal("UA validation")
	}
}
func TestSafeBrowserDiagnostics(t *testing.T) {
	const secret = "hidden-cookie"
	for _, input := range []string{"TypeError: " + secret, "Error: GG_INIT_TIMEOUT\n" + secret} {
		if strings.Contains(scriptFailure(input).Error(), secret) {
			t.Error("leaked JS detail")
		}
	}
	var l startupLog
	l.Write([]byte("No usable sand"))
	l.Write([]byte("box! " + secret))
	if msg := l.failure().Error(); !strings.Contains(msg, "沙箱不可用") || strings.Contains(msg, secret) {
		t.Error(msg)
	}
}

// Uses the same isolated renderer as the optional gateway offline smoke test.
func TestOfflinePageIsolation(t *testing.T) {
	if os.Getenv("GG_TEST_FIXTURES") == "" {
		t.Skip("no offline test renderer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	p, err := start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	first, err := p.openSigner(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	second, err := p.openSigner(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer second.close()
	if first.session == second.session || first.target == second.target {
		t.Fatal("accounts share a target")
	}
	for index, tab := range map[int]*tab{0: first, 3: second} {
		var entry struct{ Result struct{ Value bool } }
		if err := tab.call(ctx, "Runtime.evaluate", obj{"expression": "typeof window.invokeSlot === 'undefined' && typeof window.signSlot === 'undefined'"}, &entry); err != nil || !entry.Result.Value {
			t.Fatal("control methods exposed in page JS", err)
		}
		var actual string
		if e := tab.eval(ctx, "location.href", &actual); e != nil || actual != PageURL(index) {
			t.Fatal("wrong sign page", e)
		}
		var ok bool
		if e := tab.eval(ctx, `window.top===window && window.parent===window && !window.opener &&
    window.innerWidth>0 && window.innerHeight>0 && document.getElementById('gg-prompt-input').clientWidth>0`, &ok); e != nil || !ok {
			t.Fatal("signing page is not a top-level document with a viewport", e)
		}
		if e := tab.eval(ctx, expr("invokeSlot", "sign", obj{}), nil); e == nil || !strings.Contains(e.Error(), "尚未就绪") {
			t.Fatalf("missing stage error: %v", e)
		}
	}
	if err := first.eval(ctx, `document.body.dataset.marker="test"`, nil); err != nil {
		t.Fatal(err)
	}
	first.close()
	var clean bool
	if err := second.eval(ctx, `document.body.dataset.marker === undefined`, &clean); err != nil || !clean {
		t.Fatal("second tab changed", err)
	}
}
