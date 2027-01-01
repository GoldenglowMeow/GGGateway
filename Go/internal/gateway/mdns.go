package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/mdns"
)

var validMDNSName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Do not turn non-ASCII characters into lookalike DNS labels during case folding.
func normalizeMDNSName(s string) string {
	s = strings.TrimSpace(s)
	if strings.IndexFunc(s, func(r rune) bool { return r > 127 }) >= 0 {
		return s // rejected by Options.check
	}
	return strings.ToLower(s)
}

func newMDNSName() string { return "gg-" + strings.ToLower(rand.Text()[:4]) }

type lanPublication struct {
	name, state, ip string
	cancel          context.CancelFunc
}

// Called with g.mu held. Never wait for a network operation under the lock.
// A new publisher waits for the previous goodbye, including rapid off/on.
func (g *Gateway) syncMDNSLocked() {
	o := g.config.Options
	var name string
	if g.current != nil && o.LAN && o.MDNS && !g.Docker {
		name = o.MDNSName
		if name == "" {
			name = g.config.MDNSDefault
		}
	}
	if p := g.publication; p != nil {
		if p.name == name {
			return
		}
		p.cancel()
		g.publication = nil
	}
	if name == "" {
		return
	}
	ctx, cancel := context.WithCancel(g.ctx)
	p := &lanPublication{name: name, state: "publishing", cancel: cancel}
	g.publication = p
	prev, done := g.mdnsDone, make(chan struct{})
	g.mdnsDone = done
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer close(done)
		if prev != nil {
			<-prev
		}
		g.publishLAN(ctx, p)
	}()
}

func (g *Gateway) publishLAN(ctx context.Context, p *lanPublication) {
	update := func(state, ip string, err error) {
		g.mu.Lock()
		if g.publication != p || p.state == state && p.ip == ip {
			g.mu.Unlock()
			return
		}
		p.state, p.ip = state, ip
		g.mu.Unlock()
		g.store.updates.mark(environmentChanged)
		switch state {
		case "ready":
			g.logFrom("mDNS", "INFO", p.name+".local 已发布 · "+ip)
		case "conflict":
			g.logFrom("mDNS", "WARN", p.name+".local 已被其他设备使用")
		case "failed":
			g.logFrom("mDNS", "WARN", "域名发布失败 · "+err.Error())
		}
	}
	var last lanAddress
	var retry time.Time
	for ctx.Err() == nil {
		var address lanAddress
		findLANAddress(&address)
		if !address.ip.IsValid() {
			update("waiting", "", nil)
			last = lanAddress{}
		} else if address != last || time.Now().After(retry) {
			last = address
			update("publishing", "", nil)
			iface, err := net.InterfaceByIndex(address.index)
			if err == nil {
				sameLink := func() bool {
					var now lanAddress
					findLANAddress(&now)
					return address == now
				}
				local := netip.PrefixFrom(address.ip, address.prefixBits)
				err = mdns.Publish(ctx, p.name, iface, local, sameLink, func() {
					update("ready", address.ip.String(), nil)
				})
			}
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, mdns.ErrLinkChanged) {
				last = lanAddress{}
				continue
			}
			retry = time.Now().Add(time.Minute)
			if errors.Is(err, mdns.ErrConflict) {
				update("conflict", "", err)
			} else {
				update("failed", "", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
