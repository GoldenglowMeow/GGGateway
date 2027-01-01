package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Part zero is the client's request. Parts 1..n are the redacted upstream
// requests, in the same order as the rounds in the capture.
const requestPreviewBytes = 15 << 10
const archiveChunkBytes = 256 << 10

type captureArchive struct {
	store         *Store
	id            string
	clientPreview string
	budget, size  int
	file          *os.File
	chunks        []stagedChunk
	counts        map[int]int
	err           error
}
type stagedChunk struct{ part, seq, size int }

// Only the slice of chunk descriptors and per-round counts are retained
// alongside the file handle. Account conservatively for 64-bit integers.
func (a *captureArchive) indexBytes() int {
	return cap(a.chunks)*24 + len(a.counts)*64
}

func (a *captureArchive) close() {
	if a.file != nil {
		a.file.Close()
		os.Remove(a.file.Name())
	}
}
func partAAD(id string, part, seq int) []byte {
	return []byte(fmt.Sprintf("captures:%s:request:%d:%d", id, part, seq))
}

// Keep only previews in the event JSON. Stage larger requests directly from
// the existing wire slices. The temporary file only ever contains ciphertext.
func (a *captureArchive) record(part int, pieces ...[]byte) string {
	var n int
	for _, p := range pieces {
		n += len(p)
	}
	if n <= requestPreviewBytes {
		return strings.ToValidUTF8(string(bytes.Join(pieces, nil)), "�")
	}
	if a.err != nil {
		return ""
	}
	if n > a.budget-a.size {
		a.err = errors.New("单条记录超过存储上限")
		return ""
	}
	if a.file == nil {
		a.file, a.err = os.CreateTemp("", "gggateway-capture-*")
		if a.err != nil {
			a.err = errors.New("无法暂存请求与响应")
			return ""
		}
		a.counts = make(map[int]int)
	}
	preview := make([]byte, 0, requestPreviewBytes)
	// Write consumes each sealed chunk synchronously. A single scratch
	// buffer suffices for the whole part, including multi-megabyte images.
	sealed := make([]byte, 0, min(n, archiveChunkBytes)+a.store.aead.Overhead())
	for _, p := range pieces {
		preview = append(preview, p[:min(len(p), requestPreviewBytes-len(preview))]...)
		for len(p) > 0 {
			end := min(len(p), archiveChunkBytes)
			if end < len(p) {
				for end > archiveChunkBytes-utf8.UTFMax && !utf8.RuneStart(p[end]) {
					end--
				}
			}
			seq := a.counts[part]
			sealed = a.store.aead.Seal(sealed[:0], nil, p[:end], partAAD(a.id, part, seq))
			if a.size+len(sealed) > a.budget {
				a.err = errors.New("单条记录超过存储上限")
				return ""
			}
			if _, err := a.file.Write(sealed); err != nil {
				a.err = errors.New("无法暂存请求与响应")
				return ""
			}
			a.size += len(sealed)
			a.chunks = append(a.chunks, stagedChunk{part, seq, len(sealed)})
			a.counts[part]++
			p = p[end:]
		}
	}
	return strings.ToValidUTF8(string(preview), "") + requestPreviewSuffix
}

const requestPreviewSuffix = "\n…（仅显示预览，可导出完整请求）"

// Publish the encrypted chunks, summary and event in one transaction.
func (a *captureArchive) persist(tx *sql.Tx, key string) error {
	if a == nil || a.file == nil {
		return nil
	}
	if _, err := a.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO capture_parts(id,part,seq,payload) VALUES(?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	buf := make([]byte, archiveChunkBytes+a.store.aead.Overhead())
	for _, c := range a.chunks {
		if _, err := io.ReadFull(a.file, buf[:c.size]); err != nil {
			return err
		}
		if _, err := stmt.Exec(key, c.part, c.seq, buf[:c.size]); err != nil {
			return err
		}
	}
	return nil
}

// Do not hold a database connection while the browser is downloading a file.
func (s *Store) writePart(ctx context.Context, w io.Writer, v Event, part int, quoted bool) error {
	if v.RequestParts[part] == 0 {
		return errors.New("完整请求已过期或不存在")
	}
	plain := make([]byte, 0, archiveChunkBytes)
	for seq := 0; seq < v.RequestParts[part]; seq++ {
		var p []byte
		if err := s.reader.QueryRowContext(ctx, "SELECT payload FROM capture_parts WHERE id=? AND part=? AND seq=?", "captures:"+v.ID, part, seq).Scan(&p); err != nil {
			return err
		}
		data, err := s.aead.Open(plain[:0], nil, p, partAAD(v.ID, part, seq))
		if err != nil {
			return err
		}
		plain = data
		out := data
		if quoted {
			encoded, _ := json.Marshal(string(data))
			out = encoded[1 : len(encoded)-1]
		}
		if _, err = w.Write(out); err != nil {
			return err
		}
	}
	return nil
}

// The export has the same structure as the browser's regular JSON export.
// Only request strings need streaming. Responses have their own bounded buffer.
func (s *Store) exportCapture(ctx context.Context, w io.Writer, v Event) error {
	fields := obj(v.Data)
	if fields == nil {
		return errors.New("无效的请求与响应")
	}
	fields["id"], fields["model"], fields["method"], fields["path"], fields["status"] = v.ID, v.Model, v.Method, v.Path, v.Status
	var writeObject func(M, int) error
	writeObject = func(row M, round int) error {
		if _, err := io.WriteString(w, "{"); err != nil {
			return err
		}
		separator := ""
		for key, val := range row {
			k, _ := json.Marshal(key)
			if _, err := fmt.Fprintf(w, "%s%s:", separator, k); err != nil {
				return err
			}
			separator = ","
			if key == "upstreamRounds" && round == 0 {
				if _, err := io.WriteString(w, "["); err != nil {
					return err
				}
				for i, x := range arr(val) {
					if i > 0 {
						if _, err := io.WriteString(w, ","); err != nil {
							return err
						}
					}
					if err := writeObject(obj(x), i+1); err != nil {
						return err
					}
				}
				if _, err := io.WriteString(w, "]"); err != nil {
					return err
				}
				continue
			}
			part := -1
			if key == "request" && round == 0 {
				part = 0
			} else if key == "sent" {
				part = max(1, round)
			}
			if v.RequestParts[part] > 0 {
				if _, err := io.WriteString(w, "\""); err != nil {
					return err
				}
				if err := s.writePart(ctx, w, v, part, true); err != nil {
					return err
				}
				if _, err := io.WriteString(w, "\""); err != nil {
					return err
				}
			} else if err := json.NewEncoder(w).Encode(val); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "}")
		return err
	}
	return writeObject(fields, 0)
}
