package browser

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAgentAndFrameCompatibility(t *testing.T) {
	const raw = "Mozilla/5.0 (X11; Linux x86_64) HeadlessChrome/158.0.8127.107 Safari/537.36"
	const want = "Mozilla/5.0 (X11; Linux x86_64) Chrome/158.0.8127.107 Safari/537.36"
	if normalizeAgent(raw) != want || normalizeAgent(want) != want {
		t.Fatal("unexpected browser version or platform change")
	}
	for _, path := range []string{"/app/_/bscframe", "/u/1/app/_/bscframe?mode=1", "/u/123/app/_/bscframe/"} {
		if doc, ok := localDocument(StudioOrigin + path); !ok || doc != childPage {
			t.Errorf("not a supported frame: %s", path)
		}
	}
	for _, url := range []string{StudioOrigin + "/u/abc/app/_/bscframe", StudioOrigin + "/app/_/bscframe.js", StudioOrigin + "/anything/bscframe", "https://example.invalid/app/_/bscframe"} {
		if _, ok := localDocument(url); ok {
			t.Errorf("unexpected local document: %s", url)
		}
	}
}

func TestUnboundSnapshotValidation(t *testing.T) {
	if !validSnapshot("opaque", "", "") || validSnapshot("", "", "") {
		t.Fatal("renewal must require a nonempty snapshot")
	}
	for _, params := range [][2]string{{"abc", ""}, {"", "input"}, {"abc", "input"}} {
		if validSnapshot("opaque", params[0], params[1]) || !validSnapshot("!sample", params[0], params[1]) {
			t.Fatal("relaxed bound proof validation")
		}
	}
}

func TestOfflineAgent(t *testing.T) {
	if os.Getenv("GG_TEST_FIXTURES") == "" {
		t.Skip("no offline test renderer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	var b Pool
	defer b.Close()
	ua, e := b.UserAgent(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if ua == "" || strings.Contains(ua, "HeadlessChrome/") {
		t.Fatal("unexpected HTTP agent")
	}
	p, e := b.enter(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer b.leave()
	page, err := p.openSigner(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer page.close()
	var actual string
	if e = page.eval(ctx, "navigator.userAgent", &actual); e != nil || actual != ua || ua != page.ua {
		t.Fatal("page and upstream agents differ", e)
	}
	t.Log("verified browser UA", actual)
}
