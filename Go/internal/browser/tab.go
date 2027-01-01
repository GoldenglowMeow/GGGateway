package browser

import (
	"context"
	"errors"
	"time"
)

// A tab owns a single top-level document. Session IDs, execution context IDs
// and load events belong to that target, never to the shared CDP connection.
type tab struct {
	p               *process
	target, session string
	world           int
	ua              string
	loaded          chan documentLoad
	done            chan struct{}
}

type documentLoad struct {
	FrameID, LoaderID string
}

var errTabClosed = errors.New("签名标签页已关闭")

func (p *process) tab(sid string) *tab {
	v, _ := p.tabs.Load(sid)
	t, _ := v.(*tab)
	return t
}

// Called by the CDP reader. Never wait for a CDP reply on the reader itself.
func (p *process) handleTabEvent(r *rpcResult) {
	switch r.Method {
	case "Page.lifecycleEvent":
		if r.Params.Name == "load" {
			if t := p.tab(r.Session); t != nil {
				select {
				case t.loaded <- documentLoad{r.Params.FrameID, r.Params.LoaderID}:
				default:
				}
			}
		}
	case "Target.detachedFromTarget":
		if t := p.forgetTab(r.Params.SessionID); t != nil {
			go p.closeTarget(t.target)
		}
	case "Inspector.targetCrashed", "Inspector.detached":
		if t := p.forgetTab(r.Session); t != nil {
			go p.closeTarget(t.target)
		}
	}
}

func (p *process) forgetTab(sid string) *tab {
	v, ok := p.tabs.LoadAndDelete(sid)
	if !ok {
		return nil
	}
	t := v.(*tab)
	close(t.done)
	p.claim(sid)
	return t
}

func (p *process) closeTarget(id string) {
	if id == "" {
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	// The request may already have been canceled. The target still needs cleanup.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.call(ctx, "", "Target.closeTarget", obj{"targetId": id}, nil)
}

func (t *tab) close() {
	if t.p.forgetTab(t.session) != nil {
		t.p.closeTarget(t.target)
	}
}

func (t *tab) call(ctx context.Context, method string, params obj, reply any) error {
	return t.p.call(ctx, t.session, method, params, reply)
}

func (p *process) newTab(ctx context.Context) (*tab, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var target struct{ TargetID string }
	budget := 4 * time.Second
	if p.ua == "" && managedLinuxService() {
		// The initial target can be allocated before Chromium finishes
		// starting its renderer on a low-CPU host.
		budget = 12 * time.Second
	}
	alloc, stop := context.WithTimeout(ctx, budget)
	err := p.call(alloc, "", "Target.createTarget", obj{"url": "about:blank"}, &target)
	stop()
	if err != nil {
		return nil, err
	}
	if target.TargetID == "" {
		return nil, errors.New("浏览器未返回标签页标识")
	}
	var attached struct{ SessionID string }
	if err = p.call(ctx, "", "Target.attachToTarget", obj{"targetId": target.TargetID, "flatten": true}, &attached); err != nil || attached.SessionID == "" {
		p.closeTarget(target.TargetID)
		if err == nil {
			err = errors.New("浏览器未返回标签页会话")
		}
		return nil, err
	}
	t := &tab{p: p, target: target.TargetID, session: attached.SessionID, loaded: make(chan documentLoad, 4), done: make(chan struct{})}
	p.tabs.Store(t.session, t)
	ok := false
	defer func() {
		if !ok {
			t.close()
		}
	}()
	// Install the local-only request handler before navigating off about:blank.
	if err = t.call(ctx, "Fetch.enable", obj{"patterns": []obj{{"urlPattern": "*"}}}, nil); err != nil {
		return nil, err
	}
	if err = t.call(ctx, "Page.enable", obj{}, nil); err != nil {
		return nil, err
	}
	if err = t.call(ctx, "Page.setLifecycleEventsEnabled", obj{"enabled": true}, nil); err != nil {
		return nil, err
	}
	if _, err = t.navigate(ctx, StudioOrigin+"/"); err != nil {
		return nil, err
	}
	if err = t.configureAgent(ctx); err != nil {
		return nil, err
	}
	ok = true
	return t, nil
}

func (t *tab) navigate(ctx context.Context, addr string) (string, error) {
	var nav struct{ FrameID, LoaderID, ErrorText string }
	if err := t.call(ctx, "Page.navigate", obj{"url": addr}, &nav); err != nil {
		return "", err
	}
	if nav.ErrorText != "" || nav.FrameID == "" || nav.LoaderID == "" {
		return "", errors.New("签名页导航失败")
	}
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-t.p.done:
			return "", disconnected
		case <-t.done:
			return "", errTabClosed
		case ready := <-t.loaded:
			// Ignore the initial blank page and nested documents.
			if ready.FrameID == nav.FrameID && ready.LoaderID == nav.LoaderID {
				return nav.FrameID, nil
			}
		}
	}
}

// The UA probe at startup already opened an empty tab. Give it to the first
// account. A tab that has held an account is closed, never reassigned.
func (p *process) openSigner(ctx context.Context, index int) (*tab, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	p.slotMu.Lock()
	t := p.spare
	p.spare = nil
	p.slotMu.Unlock()
	if t == nil || p.tab(t.session) != t {
		var err error
		t, err = p.newTab(ctx)
		if err != nil {
			return nil, err
		}
	}
	ok := false
	defer func() {
		if !ok {
			t.close()
		}
	}()
	if t.ua != p.ua {
		return nil, errors.New("签名标签页与浏览器的 User-Agent 不一致")
	}
	frame, err := t.navigate(ctx, PageURL(index))
	if err != nil {
		return nil, err
	}
	if err = t.call(ctx, "Page.disable", nil, nil); err != nil {
		return nil, err
	}
	var world struct{ ExecutionContextID int }
	if err = t.call(ctx, "Page.createIsolatedWorld", obj{"frameId": frame, "worldName": "GG Gateway"}, &world); err != nil {
		return nil, err
	}
	if world.ExecutionContextID == 0 {
		return nil, errors.New("无法创建浏览器控制环境")
	}
	t.world = world.ExecutionContextID
	if err = t.eval(ctx, hostJS, nil); err != nil {
		return nil, err
	}
	ok = true
	return t, nil
}
