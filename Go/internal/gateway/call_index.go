package gateway

import (
	"database/sql"
	"errors"
	"slices"
)

// The overview needs both quota days plus ten calls by start time. A normal
// history query upgrades this bounded window to a complete index on demand.
type callLoad struct {
	done     chan struct{}
	inserted []*Event
	removed  map[string]bool
}

// The detail fields can dwarf the actual summary. Avoid decoding the
// timeline and diagnostic strings just to discard them on every cold read.
type skipDetail struct{}

func (*skipDetail) UnmarshalJSON([]byte) error { return nil }

type callSummary struct {
	Event
	Timeline  skipDetail `json:"timeline"`
	Diagnosis skipDetail `json:"diagnosis"`
	Data      skipDetail `json:"data"`
}

func (s *Store) readCallIndex(since int64) (*eventIndex, error) {
	rs, err := s.reader.Query("SELECT id,stamp,payload FROM events WHERE kind='calls' ORDER BY stamp DESC,seq DESC")
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	idx := &eventIndex{}
	var newest []int64
	for rs.Next() {
		var key string
		var stamp int64
		var data sql.RawBytes
		if err := rs.Scan(&key, &stamp, &data); err != nil {
			return nil, err
		}
		// stamp is the latest attempt, so it's an upper bound on start
		// time. A very late completion must not hide a more recent call.
		if since != 0 && stamp < since && len(newest) == 10 && stamp < newest[0] {
			idx.partialFrom = since
			break
		}
		var row callSummary
		if err := s.open(key, data, &row); err != nil {
			idx.noteUnreadable("calls", key)
			continue
		}
		v := &row.Event
		v.normalizeThinkingLabel()
		v.ByteSize = len(data)
		idx.rows = append(idx.rows, v)
		if since != 0 && (len(newest) < 10 || v.Time > newest[0]) {
			pos, _ := slices.BinarySearch(newest, v.Time)
			newest = slices.Insert(newest, pos, v.Time)
			if len(newest) > 10 {
				newest = newest[1:]
			}
		}
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(idx.rows)
	if !slices.IsSortedFunc(idx.rows, order) {
		slices.SortFunc(idx.rows, order)
	}
	return idx, nil
}

// Enter and return with mu locked. Keep the existing overview live during a
// full scan, and replay only writes made while the WAL snapshot was open.
func (s *Store) callIndexLocked(since int64) (*eventIndex, error) {
	for {
		current := s.indexes["calls"]
		if current != nil && (current.partialFrom == 0 || since >= current.partialFrom) {
			return current, nil
		}
		if load := s.callLoad; load != nil {
			s.mu.Unlock()
			<-load.done
			s.mu.Lock()
			continue
		}
		load := &callLoad{done: make(chan struct{}), removed: map[string]bool{}}
		s.callLoad = load
		s.mu.Unlock()
		idx, err := s.readCallIndex(since)
		s.mu.Lock()
		s.callLoad = nil
		close(load.done)
		// clear installs an empty, complete index before accepting new calls.
		if s.indexes["calls"] != current {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, v := range load.inserted {
			if _, ok := slices.BinarySearchFunc(idx.rows, v, order); !ok {
				idx.add(v)
			}
		}
		if len(load.removed) > 0 {
			idx.discard(load.removed)
		}
		for _, v := range s.temporary["calls"] {
			idx.add(v)
		}
		if len(idx.unreadable) > 0 {
			s.updates.mark(runtimeChanged)
			if len(idx.rows) == 0 {
				return nil, errors.New("无法读取已保存的历史记录，请检查密钥或备份")
			}
		}
		s.indexes["calls"] = idx
		return idx, nil
	}
}
