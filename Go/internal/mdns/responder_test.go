package mdns

import (
	"errors"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func pack(t *testing.T, msg dnsmessage.Message) []byte {
	t.Helper()
	data, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestRepliesAndWithdraw(t *testing.T) {
	r := record{dnsmessage.MustNewName("gg-a7k2.local."), [4]byte{192, 168, 1, 1}}
	query := dnsmessage.Message{Header: dnsmessage.Header{ID: 423}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("GG-a7k2.LOCAL."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	q := pack(t, query)
	ignore := func(b []byte, ready bool) {
		t.Helper()
		resp, _, err := r.handle(b, port, ready)
		if resp != nil || err != nil {
			t.Fatal("expected ignored packet")
		}
	}
	ignore(q, false)
	for n := 0; n < len(q); n++ {
		ignore(q[:n], true)
	}
	reply, unicast, err := r.handle(q, port, true)
	if reply == nil || err != nil || unicast || reply.ID != 0 || !reply.Authoritative || reply.Answers[0].Header.Class != unique|1 || reply.Answers[0].Header.TTL != 120 {
		t.Fatalf("bad multicast response %v", reply)
	}
	reply, unicast, err = r.handle(q, 42526, true)
	if reply == nil || err != nil || !unicast || reply.ID != 423 || len(reply.Questions) != 1 || reply.Answers[0].Header.TTL != 10 || reply.Answers[0].Header.Class != 1 {
		t.Fatal("bad legacy response")
	}
	query.Questions[0].Class |= unique
	reply, unicast, err = r.handle(pack(t, query), port, true)
	if reply == nil || !unicast || err != nil || reply.ID != 0 {
		t.Fatal("bad QU response")
	}
	query.Questions[0].Class = dnsmessage.ClassINET
	query.Answers = []dnsmessage.Resource{r.resource(65, false)}
	ignore(pack(t, query), true)
	query.Answers = nil
	query.Questions[0].Type = dnsmessage.TypeAAAA
	ignore(pack(t, query), true)
	query.Questions[0].Type = dnsmessage.TypeA
	query.Questions[0].Name = dnsmessage.MustNewName("other.local.")
	ignore(pack(t, query), true)
	ignore(pack(t, r.announcement(ttl)), true)
	rival := r
	rival.ip[3] = 2
	ignore(pack(t, rival.announcement(0)), true)
	for _, ready := range []bool{false, true} {
		if _, _, err = r.handle(pack(t, rival.announcement(ttl)), port, ready); !errors.Is(err, ErrConflict) {
			t.Fatal("missed conflict")
		}
	}
	if _, _, err = r.handle(pack(t, rival.probe()), port, false); !errors.Is(err, ErrConflict) {
		t.Fatal("larger IP should win simultaneous probe")
	}
	if _, _, err = rival.handle(pack(t, r.probe()), port, false); err != nil {
		t.Fatal("both owners lost")
	}
	if reply, _, _ := r.handle(pack(t, rival.probe()), port, true); reply == nil {
		t.Fatal("established name not defended")
	}
}
