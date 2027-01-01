package gateway

import (
	"cmp"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// Logs have none of the billing, time line or capture fields in Event. Keep a
// compact immutable row per log, expanding only the selected page for the UI.
type logRecord struct {
	ID         string `json:"id"`
	Time       int64  `json:"time"`
	Launch     string `json:"launch"`
	LaunchTime int64  `json:"launchTime"`
	Protocol   string `json:"protocol"`
	Source     string `json:"source"`
	Message    string `json:"message"`
	ByteSize   int    `json:"-"`
}

func asLog(v *Event) *logRecord {
	return &logRecord{v.ID, v.Time, v.Launch, v.LaunchTime, v.Protocol, v.Source, v.Message, v.ByteSize}
}

func (v *logRecord) source() string {
	if v.Source == "" {
		return "其他"
	}
	return v.Source
}

func (v *logRecord) matches(query string) bool {
	if query == "" {
		return true
	}
	for _, field := range [...]string{v.Message, v.Protocol, v.source(), v.ID} {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}
	return false
}

func (v *logRecord) event() Event {
	return Event{ID: v.ID, Time: v.Time, Launch: v.Launch, Details: Details{LaunchTime: v.LaunchTime},
		Protocol: v.Protocol, Source: v.Source, Message: v.Message, ByteSize: v.ByteSize}
}

func logOrder(a, b *logRecord) int {
	if n := cmp.Compare(a.Time, b.Time); n != 0 {
		return n
	}
	return strings.Compare(a.ID, b.ID)
}

// A cold reader uses its own WAL snapshot. Record changes made while it is
// decoding so a busy server never has to start the scan over on every append.
type logLoad struct {
	done     chan struct{}
	inserted []*logRecord
	removed  map[string]bool
}

func (s *Store) readLogIndex() (*eventIndex, error) {
	rs, err := s.reader.Query("SELECT id,payload FROM events WHERE kind='logs' ORDER BY stamp,seq")
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	idx := &eventIndex{logRows: make([]*logRecord, 0)}
	for rs.Next() {
		var key string
		var data sql.RawBytes
		if err := rs.Scan(&key, &data); err != nil {
			return nil, err
		}
		var row logRecord
		if err := s.open(key, data, &row); err != nil {
			idx.noteUnreadable("logs", key)
			continue
		}
		row.ByteSize = len(data)
		idx.logRows = append(idx.logRows, &row)
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(idx.logRows, logOrder)
	return idx, nil
}

// Enter and return with the store mutex held. The lock is released for every
// disk read and during waits for another reader to finish its cold load.
func (s *Store) logIndexLocked() (*eventIndex, error) {
	for s.indexes["logs"] == nil {
		if inFlight := s.logLoad; inFlight != nil {
			s.mu.Unlock()
			<-inFlight.done
			s.mu.Lock()
			continue
		}
		load := &logLoad{done: make(chan struct{}), removed: map[string]bool{}}
		s.logLoad = load
		s.mu.Unlock()
		idx, err := s.readLogIndex()
		s.mu.Lock()
		s.logLoad = nil
		close(load.done)
		// Clearing logs replaces the index, invalidating this entire snapshot.
		if current := s.indexes["logs"]; current != nil {
			return current, nil
		}
		if err != nil {
			return nil, err
		}
		for _, r := range load.inserted {
			idx.addLog(r)
		}
		if len(load.removed) > 0 {
			idx.discard(load.removed)
		}
		for _, v := range s.temporary["logs"] {
			idx.addLog(asLog(v))
		}
		if len(idx.unreadable) > 0 {
			s.updates.mark(runtimeChanged)
			if len(idx.logRows) == 0 {
				return nil, errors.New("无法读取已保存的运行日志，请检查密钥或备份")
			}
		}
		s.indexes["logs"] = idx
	}
	return s.indexes["logs"], nil
}

func (idx *eventIndex) addLog(v *logRecord) {
	pos := len(idx.logRows)
	if pos > 0 && logOrder(idx.logRows[pos-1], v) >= 0 {
		var exists bool
		pos, exists = slices.BinarySearchFunc(idx.logRows, v, logOrder)
		if exists {
			return
		} // The WAL snapshot can include early concurrent appends.
		if pos < idx.logSeen {
			idx.logCursor = ""
		}
	}
	idx.logRows = slices.Insert(idx.logRows, pos, v)
	if idx.page != nil && pos < idx.page.seen {
		idx.page = nil
	}
}

func (idx *eventIndex) discardLogs(ids map[string]bool) {
	n := 0
	for n < len(idx.logRows) && ids[idx.logRows[n].ID] {
		n++
	}
	if n > 0 {
		clear(idx.logRows[:n])
		idx.logRows = idx.logRows[n:]
		idx.logSeen = max(0, idx.logSeen-n)
		idx.page = nil
	}
	if n < len(ids) {
		before := len(idx.logRows)
		idx.logRows = slices.DeleteFunc(idx.logRows, func(v *logRecord) bool { return ids[v.ID] })
		if len(idx.logRows) != before {
			idx.logCursor = ""
			idx.logSeen = 0
			idx.page = nil
		}
	}
}

// This method takes a short metadata snapshot only. Never hold the write lock
// during an arbitrary filter, or during a traversal of a new window.
func (s *Store) logWindow(f recordFilter, q M, limit, offset int, sortKey string, match func(*logRecord) bool) (M, error) {
	s.mu.Lock()
	idx, err := s.logIndexLocked()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if idx.logCursor == "" {
		idx.logCursor = secret(12)
	}
	cursor := idx.logCursor
	rows := idx.logRows
	idx.logSeen = len(rows)
	window := truth(q["logWindow"]) && sortKey == ""
	if before := obj(q["beforeRow"]); window && str(before["id"]) != "" {
		s.mu.Unlock()
		return s.olderLogs(idx, cursor, f, &logRecord{ID: str(before["id"]), Time: number(before["time"])}, limit, match), nil
	}
	rev := s.revisions["logs"]
	var summary recordSummary
	cached := idx.page
	if cached != nil && cached.filter.zone.String() == f.zone.String() {
		f.zone = cached.filter.zone
	}
	if match == nil && cached != nil && cached.filter == f && len(rows)-cached.seen <= recentPageSize {
		defer s.mu.Unlock()
		for _, r := range rows[cached.seen:] {
			cached.summary.collectLog(r, f)
		}
		cached.seen = len(rows)
		summary = cached.summary.clone()
	} else {
		rows = slices.Clone(rows)
		s.mu.Unlock()
		summary = newRecordSummary()
		filtered := rows[:0]
		for _, r := range rows {
			if !summary.acceptLog(r, f) {
				continue
			}
			if match != nil {
				if !match(r) {
					continue
				}
				filtered = append(filtered, r)
			}
			summary.includeLog(r, f)
		}
		if match != nil {
			rows = filtered
		} else {
			s.mu.Lock()
			if s.indexes["logs"] == idx && s.revisions["logs"] == rev {
				idx.page = &recentPage{filter: f, summary: summary.clone(), seen: len(rows)}
			}
			s.mu.Unlock()
		}
	}

	if window {
		offset = 0
		if after := obj(q["afterRow"]); str(after["id"]) != "" && str(q["logCursor"]) == cursor {
			pos, found := slices.BinarySearchFunc(rows, &logRecord{ID: str(after["id"]), Time: number(after["time"])}, logOrder)
			if found {
				pos++
			}
			rows = rows[pos:]
		}
	} else if sortKey != "" {
		// Sorted queries own a filtered snapshot. Iterate from the end as
		// for cursor queries, retaining newest-first order on equal sizes.
		asc := str(q["direction"]) == "asc"
		if sortKey == "size" {
			slices.SortStableFunc(rows, func(a, b *logRecord) int {
				if asc {
					return cmp.Compare(b.ByteSize, a.ByteSize)
				}
				return cmp.Compare(a.ByteSize, b.ByteSize)
			})
		} else if asc && sortKey == "time" {
			slices.SortStableFunc(rows, func(a, b *logRecord) int { return cmp.Compare(b.Time, a.Time) })
		}
	}
	items := make([]Event, 0, min(len(rows), limit))
	skip := offset
	more := false
	for i := len(rows) - 1; i >= 0; i-- {
		if f.launch != "" && rows[i].Launch != f.launch {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(items) == limit {
			more = true
			break
		}
		row := rows[i].event()
		row.Source = rows[i].source()
		items = append(items, row)
	}
	result := recordResult(summary, items, offset)
	if !window {
		return result, nil
	}
	delete(result, "before")
	result["logCursor"] = cursor
	result["more"] = more
	return result, nil
}

// The first page or its live update owns the counts and filter options.
// An older page needs only the requested rows and one match for "more".
// Copy small windows of immutable pointers so sparse searches don't block writers.
func (s *Store) olderLogs(idx *eventIndex, cursor string, f recordFilter, before *logRecord, limit int, match func(*logRecord) bool) M {
	items := make([]Event, 0, limit)
	batch := make([]*logRecord, max(limit+1, 512))
	more := false
	for {
		s.mu.Lock()
		if s.indexes["logs"] != idx || idx.logCursor != cursor {
			s.mu.Unlock()
			break
		}
		end, _ := slices.BinarySearchFunc(idx.logRows, before, logOrder)
		start := max(0, end-len(batch))
		n := copy(batch, idx.logRows[start:end])
		s.mu.Unlock()
		for _, row := range slices.Backward(batch[:n]) {
			if f.launch != "" && row.Launch != f.launch || match != nil && !match(row) {
				continue
			}
			if len(items) == limit {
				more = true
				break
			}
			e := row.event()
			e.Source = row.source()
			items = append(items, e)
		}
		if more || start == 0 {
			break
		}
		before = batch[0]
	}
	return M{"logCursor": cursor, "items": items, "more": more}
}

func (s *recordSummary) acceptLog(r *logRecord, f recordFilter) bool {
	t := r.LaunchTime
	if t == 0 {
		t = r.Time
	}
	if old, ok := s.launches[r.Launch]; !ok || old > t {
		s.launches[r.Launch] = t
	}
	if f.launch != "" && r.Launch != f.launch {
		return false
	}
	s.sources[r.source()] = true
	return true
}
func (s *recordSummary) includeLog(r *logRecord, f recordFilter) {
	s.include(&Event{Time: r.Time, ByteSize: r.ByteSize}, f.zone)
	s.counts = s.metrics
}
func (s *recordSummary) collectLog(r *logRecord, f recordFilter) {
	if s.acceptLog(r, f) {
		s.includeLog(r, f)
	}
}
