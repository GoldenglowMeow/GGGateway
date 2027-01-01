package gateway

import (
	"context"
	"maps"
	"slices"
	"sort"
	"time"
)

// Completed calls are immutable. Fold additions into the two quota ledgers,
// then overlay the few in-flight calls on a private copy for each snapshot.
// Eviction and a new quota day cause a lazy rebuild.
type callRollup struct {
	prev, start, end  int64
	current, previous ledger
	accounts          accountParticipation
	seen              int
	prefixes          []Metrics
}

// Each participating account gets one count per request. Use the same
// final request status as the linked history, independently of billing.
type accountCallCounts struct {
	Calls     int `json:"calls"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

type accountParticipation map[string]accountCallCounts

func (counts accountParticipation) add(v *Event, start, end int64) {
	seen := map[string]bool{}
	v.matchingAccount(start, end, func(id string) bool {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
		n := counts[id]
		n.Calls++
		if v.success() {
			n.Succeeded++
		} else if v.Status >= 400 && v.Status != 499 {
			n.Failed++
		}
		counts[id] = n
		return false
	})
}

// One running total per block bounds the cost of the 18 moving trend buckets
// without keeping a second metrics object for every invocation.
const trendBlock = 64
const trendCount = 18

func (c *callRollup) update(rows []*Event) Metrics {
	addCharges(rows[c.seen:], c.current, c.previous, c.prev, c.start, c.end)
	for _, v := range rows[c.seen:] {
		c.accounts.add(v, c.start, c.end)
	}
	c.seen = len(rows)
	var total Metrics
	if n := len(c.prefixes); n > 0 {
		total = c.prefixes[n-1]
	}
	for i := len(c.prefixes) * trendBlock; i < len(rows); i++ {
		r := rows[i]
		if r.Time >= c.start && r.Time < c.end {
			total.add(r)
		}
		if (i+1)%trendBlock == 0 {
			c.prefixes = append(c.prefixes, total)
		}
	}
	return total
}

func (c *callRollup) before(rows []*Event, t int64) Metrics {
	n := sort.Search(len(rows), func(i int) bool { return rows[i].Time >= t })
	var m Metrics
	if n >= trendBlock {
		m = c.prefixes[n/trendBlock-1]
	}
	for _, v := range rows[n/trendBlock*trendBlock : n] {
		if v.Time >= c.start && v.Time < c.end {
			m.add(v)
		}
	}
	return m
}

func (m Metrics) since(a Metrics) Metrics {
	return Metrics{
		Total: m.Total - a.Total, OK: m.OK - a.OK, Errors: m.Errors - a.Errors,
		Cancelled: m.Cancelled - a.Cancelled, Active: m.Active - a.Active,
		Input: m.Input - a.Input, Output: m.Output - a.Output, Cached: m.Cached - a.Cached,
		Thoughts: m.Thoughts - a.Thoughts, First: m.First - a.First, Samples: m.Samples - a.Samples,
		Generated: m.Generated - a.Generated, Window: m.Window - a.Window,
	}
}

func (l ledger) clone() ledger {
	out := make(ledger, len(l))
	for k, row := range l {
		row.fields = maps.Clone(row.fields)
		out[k] = row
	}
	return out
}

func (s *Store) callOverview(out M, active []Event, now time.Time) error {
	prev, start, end := cycleBounds(now)
	out["previousStart"], out["start"], out["reset"] = prev, start, end
	s.mu.Lock()
	idx, err := s.callIndexLocked(prev)
	if err != nil {
		idx = &eventIndex{}
	}
	rows := idx.rows
	c := idx.rollup
	if c == nil || c.start != start {
		c = &callRollup{prev: prev, start: start, end: end, current: ledger{}, previous: ledger{}, accounts: accountParticipation{}}
		idx.rollup = c
	}
	totals := c.update(rows)
	current, previous := c.current.clone(), c.previous.clone()
	accounts := maps.Clone(c.accounts)
	elapsed := max(int64(1), now.UnixMilli()-start)
	trend := make([]Metrics, trendCount)
	var last Metrics
	for i := range trend {
		prefix := totals
		if i < trendCount-1 {
			cut := start + (elapsed*int64(i+1)+trendCount-1)/trendCount
			prefix = c.before(rows, cut)
		}
		trend[i] = prefix.since(last)
		last = prefix
	}
	recent := slices.Clone(rows[max(0, len(rows)-10):])
	active = s.archives.pendingCalls(active)
	live := make([]*Event, 0, len(active))
	for i := range active {
		// A request can finish between collecting g.active and locking the
		// store. In that case the persisted version is already accounted for.
		if _, done := slices.BinarySearchFunc(rows, &active[i], order); !done {
			live = append(live, &active[i])
		}
	}
	s.mu.Unlock()
	addCharges(live, current, previous, prev, start, end)
	for _, v := range live {
		accounts.add(v, start, end)
		if v.Time >= start && v.Time < end {
			totals.add(v)
			trend[min((v.Time-start)*trendCount/elapsed, trendCount-1)].add(v)
		}
	}
	recent = append(recent, live...)
	slices.SortFunc(recent, func(a, b *Event) int { return order(b, a) })
	if recent == nil {
		recent = []*Event{}
	}
	recent = recent[:min(10, len(recent))]
	links, linkErr := s.availableCaptures(context.Background(), recent)
	if linkErr == nil {
		for i, v := range recent {
			if v.Capture != "" && !links[v.Capture] {
				row := *v
				row.clearCapture()
				recent[i] = &row
			}
		}
	} else if err == nil {
		err = linkErr
	}
	out["recent"] = recent
	out["stats"], out["previousStats"] = current.entries(), previous.entries()
	out["accountCounts"] = accounts
	out["metrics"], out["trend"] = totals, trend
	return err
}
