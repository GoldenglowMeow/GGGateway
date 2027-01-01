package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
)

// Profile lookups belong to a saved login, not to an invocation. Gateway.mu
// protects pending and makes invalidation atomic with account replacement.
type profileSync struct {
	pending map[string]*profileJob
	slots   chan struct{}
	standby interface {
		signer
		Idle(time.Duration)
	}
}

type profileJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // read only after done
}

func (p *profileSync) cancel(id string) {
	if job := p.pending[id]; job != nil {
		delete(p.pending, id)
		job.cancel()
	}
}

func (p *profileSync) cancelAll() {
	for id := range p.pending {
		p.cancel(id)
	}
}

func (g *Gateway) syncProfileLocked(a Account, live *session) *profileJob {
	if !eligible(a) || g.config.Paused || g.ctx.Err() != nil {
		return nil
	}
	p := &g.profiles
	if job := p.pending[a.ID]; job != nil {
		return job
	}
	if p.pending == nil {
		p.pending = make(map[string]*profileJob)
		p.slots = make(chan struct{}, 4)
	}
	if live == nil && p.standby == nil {
		p.standby = &browser.Pool{}
	}
	svc, options := g.current, g.config.Options
	ctx, cancel := context.WithCancel(g.ctx)
	job := &profileJob{cancel: cancel, done: make(chan struct{})}
	p.pending[a.ID] = job
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer cancel()
		select {
		case p.slots <- struct{}{}:
			job.err = g.loadProfile(ctx, job, a, svc, live, options)
			<-p.slots
		case <-ctx.Done():
		}
		g.mu.Lock()
		if p.pending[a.ID] == job {
			delete(p.pending, a.ID)
		}
		if ctx.Err() != nil {
			job.err = errors.New("账号或服务已变更")
		}
		close(job.done)
		g.mu.Unlock()
	}()
	return job
}

// Use an isolated snapshot so a slow page cannot hold the generation lock,
// modify the live session or replace an account's selected Google user.
func (g *Gateway) loadProfile(ctx context.Context, job *profileJob, a Account, svc *run, live *session, o Options) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var probe *session
	if live != nil {
		probe = newSession(a, svc.client, live.pool, nil)
	} else {
		// Share the browser across a batch of imports, releasing it as soon
		// as its UA is cached. No listener or signing session is needed.
		pool := g.profiles.standby
		_, err := pool.UserAgent(ctx)
		pool.Idle(0)
		if err != nil {
			if ctx.Err() == nil {
				g.logFrom("Session", "WARN", "暂时无法读取浏览器信息，启动服务后重试账号同步")
			}
			return errors.New("无法读取浏览器信息，请检查浏览器是否可用")
		}
		client := g.upstreamClient(o)
		defer client.CloseIdleConnections()
		probe = newSession(a, client, pool, nil)
	}
	defer probe.retire()
	probe.logDiagnostic = g.logFrom
	pageCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	err := probe.readPage(pageCtx)
	stop()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if probe.auth != a.AuthUser {
		probe.warn(ctx, "页面账号序号与所选账号不一致，已跳过账号信息同步")
		return errors.New("请检查 Google 账号序号")
	}
	if err != nil {
		probe.warn(ctx, optionalFailure("AIStudioPage", err)+"，未更新邮箱")
	} else if probe.email == "" {
		probe.report(ctx, "Session", "DEBUG", "页面未提供账号邮箱")
	} else if err := g.saveProfile(a, job, probe.email, ""); err != nil {
		return err
	}

	// A running service has its own tier/catalog refresh. When stopped, only
	// inspect the tier, without loading a catalog or changing login status.
	if live == nil && !requiredFailure(ctx, err) {
		raw, tierErr := probe.fetch(ctx, rpcBase+"/GetAiStudioBenefitTier", []byte("[]"), probe.site, nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if tier := parseBenefitTier(raw); tierErr == nil && tier != "" {
			if err := g.saveProfile(a, job, "", tier); err != nil {
				return err
			}
			probe.report(ctx, "Upstream", "INFO", "检测到账号等级 "+knownTier(tier))
			return nil
		}
		probe.warn(ctx, optionalFailure("GetAiStudioBenefitTier", tierErr)+"，未更新账号等级")
	}
	if probe.email == "" {
		return errors.New("暂未获取到账号信息，请查看运行日志")
	}
	return nil
}

func (g *Gateway) saveProfile(a Account, job *profileJob, email, tier string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.config.index(a.ID)
	if g.profiles.pending[a.ID] != job || g.ctx.Err() != nil || g.config.Paused || i < 0 {
		return context.Canceled
	}
	current := g.config.Accounts[i]
	if !eligible(current) || current.AuthUser != a.AuthUser {
		return context.Canceled
	}
	c := g.config.clone()
	if email != "" && current.Email == a.Email && current.Email != email {
		c.Accounts[i].Email = email
	} else if tier != "" && current.Tier == a.Tier && current.Tier != tier {
		c.Accounts[i].Tier = tier
	} else {
		return nil
	}
	return g.commitLocked(c)
}
