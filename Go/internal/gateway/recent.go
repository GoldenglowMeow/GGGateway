package gateway

import (
	"maps"
	"slices"
	"time"
)

// Each window is bounded independently of page depth and browser count.
const recentPageSize = 500

type recordFilter struct {
	kind, launch, category string
	from, until            int64
	zone                   *time.Location
}

type recentPage struct {
	filter  recordFilter
	summary recordSummary
	seen    int
	tail    []*Event
}

type recordSummary struct {
	counts, metrics Metrics
	activeUsage     map[string]Usage
	names           map[string]string
	namedAt         map[string]*Event
	models, days    map[string]int
	launches        map[string]int64
	sources         map[string]bool
	keyIDs          map[string]bool
	bytes           int64
	dayKey          int
	day             string
}

func newRecordSummary() recordSummary {
	return recordSummary{names: map[string]string{}, namedAt: map[string]*Event{}, models: map[string]int{}, days: map[string]int{}, launches: map[string]int64{}, sources: map[string]bool{}}
}
func (s recordSummary) clone() recordSummary {
	s.names = maps.Clone(s.names)
	s.namedAt = maps.Clone(s.namedAt)
	s.models = maps.Clone(s.models)
	s.days = maps.Clone(s.days)
	s.launches = maps.Clone(s.launches)
	s.sources = maps.Clone(s.sources)
	s.keyIDs = maps.Clone(s.keyIDs)
	s.activeUsage = maps.Clone(s.activeUsage)
	return s
}

func (s *recordSummary) name(id, label string, v *Event) {
	if id == "" || label == "" {
		return
	}
	if old := s.namedAt[id]; old == nil || order(old, v) < 0 {
		s.namedAt[id], s.names[id] = v, label
	}
}

// Facets include historical accounts and launch batches even if no record
// from that account or batch matches the current filter.
func (s *recordSummary) accept(v *Event, f recordFilter) bool {
	switch f.kind {
	case "logs":
		t := v.LaunchTime
		if t == 0 {
			t = v.Time
		}
		if old, ok := s.launches[v.Launch]; !ok || old > t {
			s.launches[v.Launch] = t
		}
		if f.launch != "" && f.launch != v.Launch {
			return false
		}
		s.sources[v.logSource()] = true
	case "captures":
		s.name(v.AccountID, v.Account, v)
		control := v.Category == "control"
		if f.category == "chat" && control || f.category == "control" && !control {
			return false
		}
	case "calls":
		if v.KeyID != "" {
			if s.keyIDs == nil {
				s.keyIDs = make(map[string]bool)
			}
			s.keyIDs[v.KeyID] = true
		}
		s.name(v.AccountID, v.Account, v)
		for _, a := range v.Charges {
			s.name(a.AccountID, a.Label, v)
		}
	}
	return true
}

func (s *recordSummary) include(v *Event, zone *time.Location) {
	s.metrics.add(v)
	if v.Status == 0 && v.ID != "" && v.ReplayOf == "" {
		if s.activeUsage == nil {
			s.activeUsage = make(map[string]Usage)
		}
		s.activeUsage[v.ID] = v.Usage
	}
	s.bytes += int64(v.ByteSize)
	t := time.UnixMilli(v.Time).In(zone)
	y, m, d := t.Date()
	if key := y*10000 + int(m)*100 + d; key != s.dayKey {
		s.dayKey = key
		s.day = t.Format("2006-01-02")
	}
	s.days[s.day]++
}
func (s *recordSummary) collect(v *Event, f recordFilter) bool {
	if !s.accept(v, f) {
		return false
	}
	if f.kind == "calls" {
		if !inScope(v, nil, f.from, f.until) {
			return false
		}
		if model := v.upstream(); model != "" {
			s.models[model]++
		}
	}
	s.include(v, f.zone)
	s.counts = s.metrics
	return true
}

func (p *recentPage) insert(v *Event) {
	if !p.summary.collect(v, p.filter) {
		return
	}
	n := len(p.tail)
	if n == 0 || order(p.tail[n-1], v) < 0 {
		p.tail = append(p.tail, v)
	} else {
		pos, _ := slices.BinarySearchFunc(p.tail, v, order)
		p.tail = slices.Insert(p.tail, pos, v)
	}
	if len(p.tail) > recentPageSize {
		p.tail = p.tail[1:]
	}
}

func (s *Store) recentRecords(filter recordFilter, live []Event, offset, limit int, previous bool) (recordSummary, []*Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.indexLocked(filter.kind)
	if err != nil {
		return recordSummary{}, nil, err
	}
	page := idx.recent(filter, previous)
	result := page.summary.clone()
	// A row outside the newest offset+limit completed calls can't enter the
	// requested window when inserting additional in-flight calls.
	rows := slices.Clone(page.tail[max(0, len(page.tail)-offset-limit):])
	for i := range live {
		v := &live[i]
		if _, done := slices.BinarySearchFunc(idx.rows, v, order); !done && result.collect(v, filter) {
			pos, _ := slices.BinarySearchFunc(rows, v, order)
			rows = slices.Insert(rows, pos, v)
		}
	}
	slices.Reverse(rows)
	rows = rows[min(offset, len(rows)):]
	return result, rows[:min(limit, len(rows))], nil
}

func (idx *eventIndex) recent(filter recordFilter, previous bool) *recentPage {
	// Switching quota cycles shouldn't evict the other cycle's running totals.
	slot := &idx.page
	if previous {
		slot = &idx.previousPage
	}
	page := *slot
	// LoadLocation may yield distinct pointers for the same timezone.
	if page != nil && page.filter.zone.String() == filter.zone.String() {
		filter.zone = page.filter.zone
	}
	if page == nil || page.filter != filter || page.seen > len(idx.rows) {
		page = &recentPage{filter: filter, summary: newRecordSummary()}
		*slot = page
	}
	for _, v := range idx.rows[page.seen:] {
		page.insert(v)
	}
	page.seen = len(idx.rows)
	return page
}
