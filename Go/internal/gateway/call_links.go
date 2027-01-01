package gateway

import (
	"context"
	"strings"
)

// Capture bodies and calls have independent retention. Resolve only the IDs
// needed for a page, using the unique index instead of decrypting bodies.
func (s *Store) availableCaptures(ctx context.Context, rows []*Event) (recordSelection, error) {
	var ids []any
	for _, row := range rows {
		if row.Capture != "" {
			ids = append(ids, "captures:"+row.Capture)
			if len(ids) > recentPageSize {
				break
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var query string
	if len(ids) > recentPageSize {
		// A full export keeps the same view of the associations for all rows.
		query = "SELECT id FROM events WHERE kind='captures'"
		ids = nil
	} else {
		query = "SELECT id FROM events WHERE id IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
	}
	rs, err := s.reader.QueryContext(ctx, query, ids...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	available := make(recordSelection, len(ids))
	for rs.Next() {
		var key string
		if e := rs.Scan(&key); e != nil {
			return nil, e
		}
		available[strings.TrimPrefix(key, "captures:")] = true
	}
	return available, rs.Err()
}

func (v *Event) clearCapture() {
	v.Capture = ""
	if v.ResponseSaved {
		v.ResponseSaved = false
		v.Message = "客户端已断开，原响应已过期或不存在"
	}
}

// Ordinary additions cannot invalidate a completed detail. Only deletions
// make a linked call stale on another console.
func (s *Store) captureLinksChanged() {
	if s.revisions == nil {
		s.revisions = map[string]uint64{}
	}
	s.revisions["links"]++
	s.recordChange("calls")
}
