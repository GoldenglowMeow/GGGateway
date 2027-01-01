// Package mdns publishes one IPv4 host record on the same link as the LAN URL.
// It does not enumerate services or register the computer's system hostname.
package mdns

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

const (
	port   = 5353
	unique = 1 << 15 // QU in a question, cache flush in a resource record.
	ttl    = 120
)

var group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: port}
var ErrConflict = errors.New("域名已被其他设备使用")
var ErrLinkChanged = errors.New("局域网连接已变化")

type record struct {
	name dnsmessage.Name
	ip   [4]byte
}

func (r record) resource(age uint32, flush bool) dnsmessage.Resource {
	class := dnsmessage.ClassINET
	if flush {
		class |= unique
	}
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: r.name, Type: dnsmessage.TypeA, Class: class, TTL: age},
		Body:   &dnsmessage.AResource{A: r.ip},
	}
}

func (r record) probe() dnsmessage.Message {
	return dnsmessage.Message{
		Questions:   []dnsmessage.Question{{Name: r.name, Type: dnsmessage.TypeALL, Class: dnsmessage.ClassINET}},
		Authorities: []dnsmessage.Resource{r.resource(ttl, false)},
	}
}

func (r record) announcement(age uint32) dnsmessage.Message {
	return dnsmessage.Message{
		Header:  dnsmessage.Header{Response: true, Authoritative: true},
		Answers: []dnsmessage.Resource{r.resource(age, true)},
	}
}

func (r record) matches(n dnsmessage.Name) bool {
	return strings.EqualFold(n.String(), r.name.String())
}

func (r record) conflict(rrs []dnsmessage.Resource, probe bool) bool {
	for _, rr := range rrs {
		if rr.Header.TTL == 0 || rr.Header.Class&^unique != dnsmessage.ClassINET || !r.matches(rr.Header.Name) {
			continue
		}
		switch v := rr.Body.(type) {
		case *dnsmessage.AResource:
			// RFC 6762 section 8.2: the lexicographically later proposal wins simultaneous probes.
			if v.A != r.ip && (!probe || bytes.Compare(v.A[:], r.ip[:]) > 0) {
				return true
			}
		case *dnsmessage.AAAAResource, *dnsmessage.CNAMEResource:
			return true
		}
	}
	return false
}

// A nil reply means ignore the datagram. Known answers in a query aren't
// evidence of a conflicting owner (they can contain our own previous IP).
func (r record) handle(packet []byte, srcPort int, ready bool) (*dnsmessage.Message, bool, error) {
	var msg dnsmessage.Message
	if msg.Unpack(packet) != nil || msg.OpCode != 0 || msg.RCode != 0 {
		return nil, false, nil
	}
	if msg.Response {
		if srcPort == port && (r.conflict(msg.Answers, false) || r.conflict(msg.Additionals, false)) {
			return nil, false, ErrConflict
		}
		return nil, false, nil
	}
	for _, q := range msg.Questions {
		if !r.matches(q.Name) || (q.Type != dnsmessage.TypeALL && q.Type != dnsmessage.TypeA) {
			continue
		}
		if class := q.Class &^ unique; class != dnsmessage.ClassINET && class != dnsmessage.ClassANY {
			continue
		}
		if !ready {
			if srcPort == port && r.conflict(msg.Authorities, true) {
				return nil, false, ErrConflict
			}
			continue
		}
		reply := r.announcement(ttl)
		if srcPort != port {
			// Legacy unicast replies keep the client's transaction ID and question.
			reply.ID = msg.ID
			reply.Questions = []dnsmessage.Question{q}
			reply.Answers[0] = r.resource(10, false)
			return &reply, true, nil
		}
		unicast := q.Class&unique != 0
		if !unicast {
			for _, rr := range msg.Answers {
				if a, ok := rr.Body.(*dnsmessage.AResource); ok && r.matches(rr.Header.Name) && a.A == r.ip && rr.Header.TTL >= ttl/2 {
					return nil, false, nil
				}
			}
		}
		return &reply, unicast, nil
	}
	return nil, false, nil
}

// Publish owns the socket until cancellation, a name conflict, or a link
// change. Recheck the selected adapter even on a completely quiet network.
func Publish(ctx context.Context, label string, iface *net.Interface, local netip.Prefix, sameLink func() bool, ready func()) error {
	if !local.IsValid() || !local.Addr().Is4() || local.Bits() == 0 || iface == nil {
		return errors.New("局域网接口无效")
	}
	host, err := dnsmessage.NewName(label + ".local.")
	if err != nil {
		return err
	}
	r := record{host, local.Addr().As4()}
	c, err := net.ListenMulticastUDP("udp4", iface, group)
	if err != nil {
		return err
	}
	defer c.Close()
	conn := ipv4.NewPacketConn(c)
	if err = conn.SetMulticastTTL(255); err != nil {
		return err
	}
	if err = conn.SetTTL(255); err != nil {
		return err
	}
	if err = conn.SetMulticastLoopback(true); err != nil {
		return err
	}
	send := func(message dnsmessage.Message, dst *net.UDPAddr) error {
		p, err := message.Pack()
		if err != nil {
			return err
		}
		_, err = c.WriteToUDP(p, dst)
		return err
	}
	announced := false
	defer func() {
		if announced {
			_ = send(r.announcement(0), group)
		}
	}()
	const checkEvery = 5 * time.Second
	nextCheck := time.Now().Add(checkEvery)
	nextSend := time.Now().Add(time.Duration(rand.IntN(250)) * time.Millisecond)
	count := 0
	var packet [9000]byte
	// Do not close the socket on cancel until the goodbye is sent.
	stop := context.AfterFunc(ctx, func() { _ = c.SetReadDeadline(time.Now()) })
	defer stop()
	for ctx.Err() == nil {
		now := time.Now()
		if !now.Before(nextCheck) {
			if !sameLink() {
				return ErrLinkChanged
			}
			nextCheck = now.Add(checkEvery)
		}
		if count < 5 && !now.Before(nextSend) {
			if count < 3 {
				err = send(r.probe(), group)
				nextSend = now.Add(250 * time.Millisecond)
			} else {
				err = send(r.announcement(ttl), group)
				if err == nil && !announced {
					announced = true
					ready()
				}
				nextSend = now.Add(time.Second)
			}
			if err != nil {
				return err
			}
			count++
		}
		deadline := nextCheck
		if count < 5 && nextSend.Before(deadline) {
			deadline = nextSend
		}
		if err = c.SetReadDeadline(deadline); err != nil {
			return err
		}
		if ctx.Err() != nil {
			break
		}
		n, src, err := c.ReadFromUDP(packet[:])
		if err != nil {
			if e, ok := err.(net.Error); ok && e.Timeout() {
				continue
			}
			return err
		}
		ip, ok := netip.AddrFromSlice(src.IP)
		if !ok || src.Port == 0 || !local.Contains(ip.Unmap()) {
			continue
		}
		reply, unicast, err := r.handle(packet[:n], src.Port, announced)
		if err != nil {
			return err
		}
		if reply != nil {
			dst := group
			if unicast {
				dst = src
			}
			if err = send(*reply, dst); err != nil && !unicast {
				return err
			}
		}
	}
	return ctx.Err()
}
