package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Rows are immutable after publication. The index never retains a capture body
// or a persisted timeline. Read those only when the user opens a detail sheet.
type eventIndex struct {
	partialFrom  int64 // nonzero for the overview before the first full history query
	rows         []*Event
	logRows      []*logRecord
	unreadable   map[string]bool
	logCursor    string // invalidated by edits inside an already visible window
	logSeen      int    // length at the last log window read
	page         *recentPage
	previousPage *recentPage // previous quota cycle, calls only
	rollup       *callRollup // only built for the console's calls index
}

func (i *eventIndex) noteUnreadable(kind, key string) {
	if i.unreadable == nil {
		i.unreadable = map[string]bool{}
	}
	i.unreadable[strings.TrimPrefix(key, kind+":")] = true
}

func (s *Store) historyWarning() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	missing := 0
	for _, v := range s.indexes {
		missing += len(v.unreadable)
	}
	if missing == 0 {
		return ""
	}
	return fmt.Sprintf("有 %d 条历史记录无法读取，原始数据已保留，列表与统计可能不完整。", missing)
}

func order(a, b *Event) int {
	if x := cmp.Compare(a.Time, b.Time); x != 0 {
		return x
	}
	return strings.Compare(a.ID, b.ID)
}
func (v Event) historyRow() *Event {
	v.Data = nil
	v.Timeline = nil
	v.Diagnosis = ""
	return &v
}
func (i *eventIndex) add(e *Event) {
	if i.logRows != nil {
		i.addLog(asLog(e))
		return
	}
	pos := len(i.rows)
	if pos > 0 && order(i.rows[pos-1], e) > 0 {
		pos, _ = slices.BinarySearchFunc(i.rows, e, order)
	}
	v := e.historyRow()
	i.rows = slices.Insert(i.rows, pos, v)
	// An older request may finish after a newer one. Account for a late
	// insertion in the already indexed prefix exactly once. Appends are
	// folded lazily by the next reader, never on an idle console's behalf.
	for _, p := range [2]*recentPage{i.page, i.previousPage} {
		if p != nil && pos < p.seen {
			p.insert(v)
			p.seen++
		}
	}
	if c := i.rollup; c != nil && pos < c.seen {
		addCharges([]*Event{v}, c.current, c.previous, c.prev, c.start, c.end)
		c.accounts.add(v, c.start, c.end)
		c.seen++
		c.prefixes = c.prefixes[:min(len(c.prefixes), pos/trendBlock)]
	}
}
func (i *eventIndex) remove(e *Event) {
	if i.logRows != nil {
		i.discardLogs(map[string]bool{e.ID: true})
		return
	}
	if pos, ok := slices.BinarySearchFunc(i.rows, e, order); ok {
		i.rows = slices.Delete(i.rows, pos, pos+1)
		i.rollup, i.page, i.previousPage = nil, nil, nil
	}
}

// Disk evictions normally form a prefix. Equal timestamps use a different
// tie-breaker in SQLite, and temporary rows can be interleaved.
func (i *eventIndex) discard(ids map[string]bool) {
	for id := range ids {
		delete(i.unreadable, id)
	}
	if i.logRows != nil {
		i.discardLogs(ids)
		return
	}
	n := 0
	for n < len(i.rows) && ids[i.rows[n].ID] {
		n++
	}
	if n > 0 {
		clear(i.rows[:n])
		i.rows = i.rows[n:]
		i.rollup, i.page, i.previousPage = nil, nil, nil
	}
	if n < len(ids) {
		i.removeIf(func(v *Event) bool { return ids[v.ID] })
	}
}
func (i *eventIndex) removeIf(match func(*Event) bool) {
	before := len(i.rows)
	i.rows = slices.DeleteFunc(i.rows, match)
	if len(i.rows) != before {
		i.rollup, i.page, i.previousPage = nil, nil, nil
	}
}
func (s *Store) history(kind string) ([]*Event, error) {
	_ = s.archives.wait(context.Background(), kind, "")
	s.mu.Lock()
	idx, err := s.indexLocked(kind)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if kind == "logs" {
		records := slices.Clone(idx.logRows)
		s.mu.Unlock()
		expanded := make([]*Event, len(records))
		for i, r := range records {
			row := r.event()
			expanded[i] = &row
		}
		return expanded, nil
	}
	defer s.mu.Unlock()
	return slices.Clone(idx.rows), nil
}
func (s *Store) indexLocked(kind string) (*eventIndex, error) {
	if kind == "logs" {
		return s.logIndexLocked()
	}
	if kind == "calls" {
		return s.callIndexLocked(0)
	}
	idx := s.indexes[kind]
	if idx == nil {
		idx = &eventIndex{}
		field := "payload"
		if kind == "captures" {
			field = "coalesce((SELECT summary FROM capture_index WHERE capture_index.id=events.id),payload)"
		}
		// Capture summaries already include the byte count of their request
		// chunks. Only a capture without a summary needs the legacy size scan.
		size := "length(payload)"
		if kind == "captures" {
			size = "CASE WHEN NOT EXISTS (SELECT 1 FROM capture_index WHERE id=events.id) THEN " + payloadBytes + " ELSE 0 END"
		}
		rs, e := s.db.Query("SELECT id,"+field+","+size+" FROM events WHERE kind=? ORDER BY stamp,seq", kind)
		if e != nil {
			return nil, e
		}
		defer rs.Close()
		type legacySummary struct {
			key   string
			event Event
		}
		var backfill []legacySummary
		for rs.Next() {
			var k string
			var p []byte
			var length int
			if e = rs.Scan(&k, &p, &length); e != nil {
				return nil, e
			}
			var v Event
			if e = s.open(k, p, &v); e != nil {
				idx.noteUnreadable(kind, k)
				continue
			}
			v.Data = nil
			v.Timeline = nil
			v.Diagnosis = ""
			v.normalizeThinkingLabel()
			if length > 0 {
				v.ByteSize = length
				if kind == "captures" {
					summaryRow := v
					summaryRow.RequestParts = nil
					backfill = append(backfill, legacySummary{key: k, event: summaryRow})
				}
			}
			idx.rows = append(idx.rows, &v)
		}
		if e = rs.Err(); e != nil {
			return nil, e
		}
		_ = rs.Close()
		if len(backfill) > 0 {
			if tx, txErr := s.db.Begin(); txErr == nil {
				stmt, stmtErr := tx.Prepare("INSERT OR IGNORE INTO capture_index(id,summary) VALUES(?,?)")
				inserted := false
				if stmtErr == nil {
					for _, item := range backfill {
						if sealed, sealErr := s.seal(item.key, item.event); sealErr == nil {
							if res, execErr := stmt.Exec(item.key, sealed); execErr == nil {
								if n, _ := res.RowsAffected(); n > 0 {
									inserted = true
								}
							}
						}
					}
					_ = stmt.Close()
				}
				if stmtErr == nil && tx.Commit() == nil && inserted {
					s.diskSizes = nil
				} else {
					_ = tx.Rollback()
				}
			}
		}
		for _, record := range s.temporary[kind] {
			if record.Diagnosis != "" || record.Data != nil || record.Timeline != nil {
				record = record.historyRow()
			}
			idx.rows = append(idx.rows, record)
		}
		slices.SortFunc(idx.rows, order)
		if len(idx.unreadable) > 0 {
			if len(idx.rows) == 0 {
				return nil, errors.New("无法读取已保存的历史记录，请检查密钥或备份")
			}
			s.updates.mark(runtimeChanged)
		}
		s.indexes[kind] = idx
	}
	return idx, nil
}

// A revision also tracks pruning and clearing older log launches, which
// don't necessarily change the last row ID. No SQL reads on the hot path.
func (s *Store) activity() map[string]uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]uint64{"calls": s.revisions["calls"], "captures": s.revisions["captures"], "logs": s.revisions["logs"], "links": s.revisions["links"]}
}
func (g *Gateway) snapshotRows(kind string, live []Event) ([]*Event, error) {
	rows, err := g.store.history(kind)
	if err != nil || kind != "calls" || len(live) == 0 {
		return rows, err
	}
	// Avoid a full history scan and resort just to insert a few live rows.
	slices.SortFunc(live, func(a, b Event) int { return order(&a, &b) })
	for i := range live {
		pos, exists := slices.BinarySearchFunc(rows, &live[i], order)
		if !exists {
			rows = slices.Insert(rows, pos, &live[i])
		}
	}
	return rows, nil
}
func canonical(m string) string {
	name := strings.TrimPrefix(strings.TrimPrefix(m, "models/"), "pg-")
	if rest, ok := strings.CutSuffix(name, "-nothinking"); ok {
		return rest
	}
	if v, ok := parseModelVariant(m); ok {
		return strings.TrimPrefix(v.base, "pg-")
	}
	return name
}
func (v *Event) upstream() string {
	if v.Upstream != "" {
		return v.Upstream
	}
	return canonical(v.Model)
}
func (v *Event) totalTokens() int64 {
	u := v.Usage
	return max(u.Total, u.Input+u.Tools+u.Output+u.Thoughts)
}
func (v *Event) success() bool { return v.Status >= 200 && v.Status < 400 }
func (v *Event) speedSample() (int64, int64) {
	if !v.success() {
		return 0, 0
	}
	n := v.Usage.Output + v.Usage.Thoughts
	elapsed := v.Duration - v.First
	if v.GenerationStartTokens > 0 {
		n -= v.GenerationStartTokens
		elapsed = v.GenerationEndMS - v.GenerationStartMS
	} else if !v.Stream || v.First <= 0 {
		return 0, 0
	}
	if n <= 0 || elapsed < 100 {
		return 0, 0
	}
	return n, elapsed
}
func cycleBounds(now time.Time) (int64, int64, int64) {
	end := midnight(now)
	return end.AddDate(0, 0, -2).UnixMilli(), end.AddDate(0, 0, -1).UnixMilli(), end.UnixMilli()
}

type ledgerKey struct{ id, model string }
type ledger map[ledgerKey]ledgerRow
type ledgerRow struct {
	fields          M
	labelAt, tierAt *Event
}

func (l ledger) entry(v *Event, at int64, id, name, tier, model string) M {
	k := ledgerKey{id, model}
	row := l[k]
	if row.fields == nil {
		row.fields = M{"id": id, "model": model, "label": name, "tier": tier, "calls": int64(0), "failed": int64(0), "tokens": int64(0), "accepted": int64(0), "spent": int64(0)}
	}
	if name != "" && (row.labelAt == nil || order(row.labelAt, v) <= 0) {
		row.labelAt = v
		row.fields["label"] = name
	}
	if last := number(row.fields["tierAt"]); tier != "" && (row.tierAt == nil || at > last || at == last && order(row.tierAt, v) <= 0) {
		row.tierAt = v
		row.fields["tierAt"] = at
		row.fields["tier"] = tier
	}
	l[k] = row
	return row.fields
}
func (l ledger) entries() []M {
	rows := make([]M, 0, len(l))
	for _, r := range l {
		rows = append(rows, r.fields)
	}
	slices.SortFunc(rows, func(a, b M) int {
		if d := cmp.Compare(number(b["calls"]), number(a["calls"])); d != 0 {
			return d
		}
		return cmp.Or(strings.Compare(str(a["model"]), str(b["model"])), strings.Compare(str(a["id"]), str(b["id"])))
	})
	return rows
}
func accumulate(rows []*Event, now time.Time) ([]M, []M) {
	prev, start, end := cycleBounds(now)
	current, previous := ledger{}, ledger{}
	addCharges(rows, current, previous, prev, start, end)
	return current.entries(), previous.entries()
}

func addCharges(rows []*Event, current, previous ledger, prev, start, end int64) {
	scope := func(t int64) ledger {
		if t < prev || t >= end {
			return nil
		}
		if t < start {
			return previous
		}
		return current
	}
	for _, v := range rows {
		if v.ReplayOf != "" || v.Time < prev && len(v.Charges) == 0 {
			continue
		}
		model := v.upstream()
		if bucket := scope(v.Time); bucket != nil {
			r := bucket.entry(v, v.Time, v.AccountID, v.Account, v.Tier, model)
			r["calls"] = number(r["calls"]) + 1
			if v.Status == 499 {
				r["cancelled"] = number(r["cancelled"]) + 1
			} else if v.Status >= 400 {
				r["failed"] = number(r["failed"]) + 1
			}
			r["tokens"] = number(r["tokens"]) + v.totalTokens()
			if len(v.Charges) == 0 && v.success() && v.AccountID != "" {
				r["successAt"] = max(number(r["successAt"]), v.Time)
				r["accepted"] = number(r["accepted"]) + 1
				r["spent"] = number(r["spent"]) + v.totalTokens()
			}
		}
		for _, attempt := range v.Charges {
			if !attempt.Accepted && !attempt.Recovered && attempt.Limit == "" {
				continue
			}
			l := scope(attempt.Time)
			if l == nil {
				continue
			}
			r := l.entry(v, attempt.Time, attempt.AccountID, attempt.Label, attempt.Tier, model)
			if attempt.Accepted {
				r["accepted"] = number(r["accepted"]) + 1
				r["spent"] = number(r["spent"]) + attempt.Tokens
			}
			if attempt.Accepted || attempt.Recovered {
				r["successAt"] = max(number(r["successAt"]), attempt.Time)
			}
			if attempt.Limit != "" {
				k := attempt.Limit + "At"
				r[k] = max(number(r[k]), attempt.Time)
			}
		}
	}
}
func (s *Store) stats() []M {
	rows, _ := s.history("calls")
	a, _ := accumulate(rows, time.Now())
	return a
}

type Metrics struct {
	Total     int   `json:"total"`
	OK        int   `json:"ok"`
	Errors    int   `json:"errors"`
	Cancelled int   `json:"cancelled"`
	Active    int   `json:"active"`
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Cached    int64 `json:"cached"`
	Thoughts  int64 `json:"thoughts"`
	First     int64 `json:"first"`
	Samples   int64 `json:"samples"`
	Generated int64 `json:"generated"`
	Window    int64 `json:"window"`
}

func (m *Metrics) add(v *Event) {
	m.Total++
	switch {
	case v.Status == 0:
		m.Active++
	case v.success():
		m.OK++
	case v.Status == 499:
		m.Cancelled++
	default:
		m.Errors++
	}
	if v.ReplayOf != "" {
		return
	}
	m.Input += v.Usage.Input + v.Usage.Tools
	m.Output += v.Usage.Output + v.Usage.Thoughts
	m.Cached += min(v.Usage.Input, v.Usage.Cached)
	m.Thoughts += v.Usage.Thoughts
	if v.success() && v.Stream && v.First > 0 {
		m.First += v.First
		m.Samples++
	}
	n, ms := v.speedSample()
	m.Generated += n
	m.Window += ms
}

// Single values also come from links on the account and quota pages.
type recordSelection map[string]bool

func recordValues(raw any) recordSelection {
	var values recordSelection
	add := func(value string) {
		if value == "" {
			return
		}
		if values == nil {
			values = make(recordSelection)
		}
		values[value] = true
	}
	switch list := raw.(type) {
	case string:
		add(list)
	case A:
		for _, v := range list {
			add(str(v))
		}
	case []string:
		for _, v := range list {
			add(v)
		}
	}
	return values
}

func (s recordSelection) includes(value string) bool { return len(s) == 0 || s[value] }

func inScope(v *Event, accounts recordSelection, from, until int64) bool {
	return v.matchingAccount(from, until, accounts.includes)
}

// Visit each attempt in its quota window. Older records can omit the final
// account's attempt, in which case the last attempt time is the best match.
func (v *Event) matchingAccount(from, until int64, matches func(string) bool) bool {
	inside := func(t int64) bool { return t >= from && (until == 0 || t < until) }
	if len(v.Charges) == 0 {
		return inside(v.Time) && matches(v.AccountID)
	}
	finalCovered := false
	tail := v.Time
	for _, c := range v.Charges {
		if inside(c.Time) && matches(c.AccountID) {
			return true
		}
		if c.AccountID == v.AccountID {
			finalCovered = true
		}
		tail = max(tail, c.Time)
	}
	return !finalCovered && inside(tail) && matches(v.AccountID)
}
func searchRecord(v *Event, text string) bool {
	if text == "" {
		return true
	}
	label := strconv.Itoa(v.Status)
	if v.Status == 499 {
		label += " 取消"
	}
	for _, part := range []string{v.Model, v.Upstream, v.ID, v.Capture, v.Account, v.Message, v.Protocol, v.Path, v.Key, v.Source, v.ErrorType, label} {
		if strings.Contains(strings.ToLower(part), text) {
			return true
		}
	}
	for _, c := range v.Charges {
		if strings.Contains(strings.ToLower(c.Label), text) {
			return true
		}
	}
	return false
}
func recordRange(q M, now time.Time) (int64, int64) {
	prev, from, to := cycleBounds(now)
	switch str(q["period"]) {
	case "previous":
		return prev, from
	case "day":
		return from, to
	case "24h":
		return now.Add(-24 * time.Hour).UnixMilli(), now.UnixMilli() + 1
	case "custom":
		return number(q["start"]), number(q["end"])
	default:
		return 0, 0
	}
}
func (g *Gateway) queryRecords(kind string, q M) (M, error) {
	return g.readRecords(context.Background(), kind, q, nil)
}

var windowSeed = maphash.MakeSeed()

// Recheck the ordered prefix against the new snapshot before appending.
// Unlike an offset alone, this detects completed calls moving across a page
// boundary even if the total and the last visible ID stayed the same.
func recordWindow(rows []*Event, skip int, previous string) ([]*Event, int, string) {
	var h maphash.Hash
	h.SetSeed(windowSeed)
	cursor := func() string { return strconv.FormatUint(h.Sum64(), 36) }
	add := func(v *Event) {
		h.WriteString(v.ID)
		h.WriteByte(0)
		h.WriteString(strconv.Itoa(v.Status))
		h.WriteByte(0)
	}
	for _, v := range rows[:min(skip, len(rows))] {
		add(v)
	}
	if skip > len(rows) || skip > 0 && cursor() != previous {
		skip = 0
		h.Reset()
		rows = rows[:min(500, len(rows))]
	}
	for _, v := range rows[skip:] {
		add(v)
	}
	return rows[skip:], skip, cursor()
}

// Downloads apply the same filters and order once, then stream an immutable
// snapshot. Re-running offset queries while an active call ends can skip a row.
func (g *Gateway) readRecords(ctx context.Context, kind string, q M, download http.ResponseWriter) (M, error) {
	if err := g.store.archives.wait(ctx, kind, ""); err != nil {
		return nil, err
	}
	var live []Event
	var currentKeys map[string]bool
	var keyIDs recordSelection
	if kind == "calls" {
		keyIDs = recordValues(q["keyIds"])
		g.mu.Lock()
		currentKeys = make(map[string]bool, len(g.config.Keys))
		for _, k := range g.config.Keys {
			currentKeys[k.ID] = true
		}
		for _, v := range g.active {
			live = append(live, v)
		}
		g.mu.Unlock()
	}
	offset := max(0, int(number(q["offset"])))
	limit := min(500, max(1, int(number(q["limit"]))))
	if q["limit"] == nil {
		limit = 100
	}
	now := time.Now()
	from, until := recordRange(q, now)
	query := strings.ToLower(strings.TrimSpace(str(q["search"])))
	protocols, accounts, models := recordValues(q["protocol"]), recordValues(q["account"]), recordValues(q["model"])
	status := str(q["status"])
	launch, level, category := str(q["launch"]), str(q["level"]), str(q["category"])
	if launch == "current" {
		launch = g.launch
	}
	levels := map[string]int{"DEBUG": 1, "INFO": 2, "WARN": 3, "ERROR": 4}
	zone := time.Local
	if tz := str(q["timezone"]); len(tz) > 0 && len(tz) < 90 {
		if z, err := time.LoadLocation(tz); err == nil {
			zone = z
		}
	}
	selectedSources := map[string]bool{}
	for _, source := range arr(q["sources"]) {
		selectedSources[str(source)] = true
	}
	sortKey := str(q["sort"])
	if sortKey == "time" && str(q["direction"]) != "asc" {
		sortKey = ""
	}
	// The default chronological views share bounded, append-only summaries.
	// Arbitrary search text and user-defined sorts are never retained.
	filter := recordFilter{kind: kind, from: from, until: until, zone: zone, launch: launch, category: category}
	var summary recordSummary
	var matches []*Event
	unfiltered := sortKey == "" && query == "" && len(accounts) == 0 && len(models) == 0 && len(protocols) == 0 && len(keyIDs) == 0 &&
		status == "" && level == "" && len(selectedSources) == 0
	if kind == "logs" {
		var match func(*logRecord) bool
		if !unfiltered {
			match = func(v *logRecord) bool {
				return levels[v.Protocol] >= levels[level] &&
					(len(selectedSources) == 0 || selectedSources[v.source()]) && v.matches(query)
			}
		}
		if download != nil {
			return nil, g.store.exportLogs(ctx, download, filter, match)
		}
		return g.store.logWindow(filter, q, limit, offset, sortKey, match)
	}
	window := download == nil && q["window"] == true
	skip := offset
	if window {
		// A live update can validate the existing prefix without asking
		// for another page of otherwise identical rows.
		if offset > 0 && q["limit"] != nil && number(q["limit"]) == 0 {
			limit = 0
		}
		limit += min(offset, math.MaxInt-limit)
		offset = 0
	}
	if download == nil && unfiltered && offset <= recentPageSize-limit && str(q["period"]) != "24h" && str(q["period"]) != "custom" {
		var err error
		previous := kind == "calls" && str(q["period"]) == "previous"
		summary, matches, err = g.store.recentRecords(filter, live, offset, limit, previous)
		if err != nil {
			return nil, err
		}
	} else {
		rows, err := g.snapshotRows(kind, live)
		if err != nil {
			return nil, err
		}
		summary = newRecordSummary()
		for j := len(rows) - 1; j >= 0; j-- {
			if j%1024 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			v := rows[j]
			if !summary.accept(v, filter) {
				continue
			}
			if kind == "captures" && (!protocols.includes(v.Protocol) || !accounts.includes(v.AccountID)) {
				continue
			}
			if kind == "calls" {
				if len(keyIDs) != 0 && !keyIDs[v.KeyID] && !(keyIDs["@deleted"] && v.KeyID != "" && !currentKeys[v.KeyID]) {
					continue
				}
				if !protocols.includes(v.Protocol) || !inScope(v, accounts, from, until) {
					continue
				}
				m := v.upstream()
				if m != "" {
					summary.models[m]++
				}
				if !models.includes(m) {
					continue
				}
			}
			if !searchRecord(v, query) {
				continue
			}
			summary.counts.add(v)
			if status == "ok" && !v.success() || status == "fail" && v.Status < 400 {
				continue
			}
			if download == nil {
				summary.include(v, zone)
			}
			if download != nil || sortKey != "" || summary.metrics.Total > offset && len(matches) < limit {
				matches = append(matches, v)
			}
		}
	}
	if sortKey != "" {
		// Sort filtered references before slicing. Ties remain newest-first.
		descending := str(q["direction"]) != "asc"
		slices.SortStableFunc(matches, func(a, b *Event) int {
			if sortKey == "first" && (a.First == 0 || b.First == 0) {
				return cmp.Compare(min(b.First, 1), min(a.First, 1))
			}
			if descending {
				a, b = b, a
			}
			switch sortKey {
			case "size":
				return cmp.Compare(a.ByteSize, b.ByteSize)
			case "duration", "total":
				return cmp.Compare(a.Duration, b.Duration)
			case "first":
				return cmp.Compare(a.First, b.First)
			case "status":
				return cmp.Compare(a.Status, b.Status)
			case "user":
				return strings.Compare(a.Account, b.Account)
			case "name":
				return strings.Compare(a.Model, b.Model)
			case "tokens":
				return cmp.Compare(a.totalTokens(), b.totalTokens())
			default:
				return cmp.Compare(a.Time, b.Time)
			}
		})
		if download == nil {
			matches = matches[min(len(matches), offset):]
			matches = matches[:min(limit, len(matches))]
		}
	}
	var cursor string
	if window {
		matches, offset, cursor = recordWindow(matches, skip, str(q["windowCursor"]))
	}
	var links recordSelection
	if kind == "calls" {
		var err error
		links, err = g.store.availableCaptures(ctx, matches)
		if err != nil {
			return nil, err
		}
	}
	listRow := func(v *Event) Event {
		row := *v
		if kind == "calls" && row.Capture != "" && !links[row.Capture] {
			row.clearCapture()
		}
		row.Timeline = nil
		row.Diagnosis = ""
		row.Charges = nil
		row.Data = nil
		return row
	}
	if download != nil {
		return nil, exportRecordList(ctx, download, matches, listRow)
	}
	items := make([]Event, 0, len(matches))
	for _, v := range matches {
		items = append(items, listRow(v))
	}
	result := recordResult(summary, items, offset)
	if window {
		result["windowCursor"], result["windowOffset"] = cursor, offset
	}
	if kind == "calls" {
		result["activeUsage"] = summary.activeUsage
	}
	for id := range summary.keyIDs {
		if !currentKeys[id] {
			result["hasDeletedKeys"] = true
			break
		}
	}
	return result, nil
}

func recordResult(summary recordSummary, items []Event, offset int) M {
	next := offset + len(items)
	if next >= summary.metrics.Total {
		next = 0
	}
	return M{"items": items, "before": next, "counts": summary.counts, "stats": summary.metrics, "models": summary.models, "accounts": summary.names, "days": summary.days, "launches": summary.launches, "bytes": summary.bytes, "sources": summary.sources}
}

func (v *Event) logSource() string {
	if v.Source == "" {
		return "其他"
	}
	return v.Source
}
