package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"
)

// A write failure after starting a file must abort the transfer. Sending
// an ordinary API error at that point would leave a truncated download.
func exportRecordList(ctx context.Context, w http.ResponseWriter, rows []*Event, summary func(*Event) Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if len(rows) == 0 {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	b := bufio.NewWriterSize(w, 64<<10)
	b.WriteString("[\n")
	encoder := json.NewEncoder(b)
	for i, row := range rows {
		if i != 0 {
			b.WriteByte(',')
		}
		if ctx.Err() != nil || encoder.Encode(summary(row)) != nil {
			panic(http.ErrAbortHandler)
		}
	}
	b.WriteString("]")
	if b.Flush() != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}

func (s *Store) exportLogs(ctx context.Context, w http.ResponseWriter, f recordFilter, match func(*logRecord) bool) error {
	s.mu.Lock()
	idx, err := s.logIndexLocked()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	rows := slices.Clone(idx.logRows)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	b := bufio.NewWriterSize(w, 64<<10)
	first := true
	for _, row := range slices.Backward(rows) {
		if ctx.Err() != nil {
			panic(http.ErrAbortHandler)
		}
		if f.launch != "" && row.Launch != f.launch || match != nil && !match(row) {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		stamp := time.UnixMilli(row.Time).In(f.zone).Format("2006/1/2 15:04:05")
		if _, err := fmt.Fprintf(b, "%s [%s] [%s] %s", stamp, row.Protocol, row.source(), row.Message); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	if first {
		w.WriteHeader(http.StatusOK)
	}
	if b.Flush() != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}
