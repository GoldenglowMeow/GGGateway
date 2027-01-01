package gateway

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"modernc.org/sqlite"
)

type pragmaConnector struct {
	base   driver.Connector
	pragma string
}

func (c pragmaConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if execer, ok := conn.(driver.ExecerContext); ok {
		if _, err := execer.ExecContext(ctx, c.pragma, nil); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return conn, nil
}

func (c pragmaConnector) Driver() driver.Driver { return c.base.Driver() }

// Database rows containing credentials, messages or diagnostics are
// authenticated independently. The row ID is part of the authenticated data.
type Store struct {
	updates     consoleUpdates
	revisions   map[string]uint64 // guarded by mu, scoped to this process
	diskSizes   M
	retention   map[string]Limits // changes since launch, serialized with append and prune by mu
	shrinkAfter time.Time         // guarded by mu; zero until a large capture is committed

	db        *sql.DB
	reader    *sql.DB
	aead      cipher.AEAD
	mu        sync.Mutex
	indexes   map[string]*eventIndex
	logLoad   *logLoad
	callLoad  *callLoad
	archives  archiveWriter
	temporary map[string][]*Event
	bytes     map[string]int
}

func secret(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func NewKey() string {
	const chars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	b := make([]byte, 32)
	for {
		var l, u, d bool
		for i := range b {
			var x [1]byte
			for {
				rand.Read(x[:])
				if x[0] < 248 {
					break
				}
			}
			b[i] = chars[int(x[0])%62]
			l = l || b[i] >= 'a'
			u = u || b[i] >= 'A' && b[i] <= 'Z'
			d = d || b[i] <= '9'
		}
		if l && u && d {
			return "gemini-" + string(b)
		}
	}
}
func ensureFile(path string, generate func() ([]byte, error)) ([]byte, error) {
	b, err := os.ReadFile(path)
	if !os.IsNotExist(err) {
		return b, err
	}
	b, err = generate()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return b, errors.Join(err, f.Close())
}
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "gateway.db")
	keyfile := filepath.Join(dir, "master.key")
	var key []byte
	var err error
	if env := os.Getenv("GG_MASTER_KEY"); env != "" {
		key, err = base64.StdEncoding.DecodeString(env)
	} else {
		var buf []byte
		buf, err = ensureFile(keyfile, func() ([]byte, error) {
			if info, e := os.Stat(path); e == nil && info.Size() > 0 {
				return nil, errors.New("找不到原有加密密钥，请恢复 master.key 或设置原 GG_MASTER_KEY")
			}
			k := make([]byte, 32)
			rand.Read(k)
			return protect(k)
		})
		if err == nil {
			key, err = unprotect(buf)
		}
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("加密密钥无效，GG_MASTER_KEY 应为 32 字节密钥的 Base64 编码")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	writerConn, err := sqlite.NewConnector(path)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(pragmaConnector{
		base:   writerConn,
		pragma: "PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA temp_store=MEMORY; PRAGMA cache_size=-8192;",
	})
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY, payload BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS settings_revision(id INTEGER PRIMARY KEY, revision INTEGER NOT NULL);
 INSERT OR IGNORE INTO settings_revision SELECT 1, COUNT(*) FROM settings WHERE id=1;
 CREATE TRIGGER IF NOT EXISTS settings_written AFTER INSERT ON settings
 BEGIN UPDATE settings_revision SET revision=revision+1 WHERE id=1; END;
 CREATE TRIGGER IF NOT EXISTS settings_updated AFTER UPDATE OF payload ON settings
 BEGIN UPDATE settings_revision SET revision=revision+1 WHERE id=1; END;
 CREATE TABLE IF NOT EXISTS interpreters(hash TEXT PRIMARY KEY, payload BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS events(seq INTEGER PRIMARY KEY, kind TEXT NOT NULL, id TEXT UNIQUE NOT NULL, stamp INTEGER NOT NULL, payload BLOB NOT NULL);
 CREATE INDEX IF NOT EXISTS events_kind ON events(kind,stamp DESC,seq DESC);
 CREATE INDEX IF NOT EXISTS events_page ON events(kind,seq DESC);
 CREATE TABLE IF NOT EXISTS capture_index(id TEXT PRIMARY KEY, summary BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS capture_parts(id TEXT NOT NULL,part INTEGER NOT NULL,seq INTEGER NOT NULL,payload BLOB NOT NULL, PRIMARY KEY(id,part,seq)) WITHOUT ROWID;
 CREATE TRIGGER IF NOT EXISTS discard_capture_parts AFTER DELETE ON events WHEN OLD.kind='captures'
 BEGIN DELETE FROM capture_parts WHERE id=OLD.id; END;
 CREATE TRIGGER IF NOT EXISTS discard_capture_index AFTER DELETE ON events WHEN OLD.kind='captures'
 BEGIN DELETE FROM capture_index WHERE id=OLD.id; END;
 `)
	if err != nil {
		db.Close()
		return nil, err
	}
	// A large attachment can take several hundred ms to commit. Use a bounded
	// WAL reader pool for details/exports so concurrent reads never queue behind
	// each other or behind writes.
	readerConn, err := sqlite.NewConnector(path)
	if err != nil {
		db.Close()
		return nil, err
	}
	reader := sql.OpenDB(pragmaConnector{
		base:   readerConn,
		pragma: "PRAGMA busy_timeout=5000; PRAGMA query_only=ON; PRAGMA temp_store=MEMORY; PRAGMA cache_size=-16000;",
	})
	reader.SetMaxOpenConns(4)
	reader.SetMaxIdleConns(4)
	if err = reader.Ping(); err != nil {
		reader.Close()
		db.Close()
		return nil, err
	}
	return &Store{db: db, reader: reader, aead: aead, indexes: map[string]*eventIndex{}, temporary: map[string][]*Event{}, bytes: map[string]int{}}, nil
}
func (s *Store) Close() error {
	s.archives.close()
	return errors.Join(s.reader.Close(), s.db.Close())
}
func (s *Store) seal(id string, v any) ([]byte, error) {
	p, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	return s.aead.Seal(nil, nil, p, []byte(id)), nil
}
func (s *Store) open(id string, p []byte, v any) error {
	data, e := s.aead.Open(nil, nil, p, []byte(id))
	if e != nil {
		return errors.New("无法解密数据，请检查密钥或备份")
	}
	return json.Unmarshal(data, v)
}

var errConfigConflict = errors.New("其他实例已更改配置，本次未保存。请关闭多余实例并重新启动当前实例以载入最新配置。")

// The comparison and update share a single SQLite statement. The counter
// also advances on writes by older builds that use INSERT OR REPLACE.
func writeConfig(db interface {
	Exec(string, ...any) (sql.Result, error)
}, revision int64, payload []byte) error {
	res, err := db.Exec(`INSERT OR REPLACE INTO settings (id,payload)
		SELECT 1,? FROM settings_revision WHERE id=1 AND revision=?`, payload, revision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errConfigConflict
	}
	return err
}

func (s *Store) saveConfig(c *Config) error {
	p, err := s.seal("settings", c)
	if err != nil {
		return err
	}
	if err = writeConfig(s.db, c.diskRevision, p); err == nil {
		c.diskRevision++
	}
	return err
}

func (s *Store) Save(c Config) error { return s.saveConfig(&c) }

func (s *Store) Load() (Config, error) {
	c, err := s.loadConfig()
	if errors.Is(err, errConfigConflict) {
		// Concurrent first launch or migration. Read the winner's settings.
		return s.loadConfig()
	}
	return c, err
}

func (s *Store) loadConfig() (Config, error) {
	c := defaults()
	var p []byte
	err := s.db.QueryRow("SELECT payload,revision FROM settings JOIN settings_revision USING(id) WHERE id=1").Scan(&p, &c.diskRevision)
	if errors.Is(err, sql.ErrNoRows) {
		c.ShowStartup, c.SetupPending = true, true
		err = s.saveConfig(&c)
		return c, err
	}
	if err != nil {
		return c, err
	}
	defaultPort := c.Options.Port
	c.MDNSDefault = ""
	err = s.open("settings", p, &c)
	// Keep older settings editable when a bound changes.
	if err == nil {
		// Normalize saved overrides as well as future imports. Do not lose a
		// user's existing rules if two aliases carry conflicting values.
		if normalized := maps.Clone(c.Quota); len(normalized) > 0 && normalizeQuota(normalized) == nil {
			c.Quota = normalized
		}
		c.Options.Retries = min(10, max(1, c.Options.Retries))
		if !validMDNSName.MatchString(c.MDNSDefault) {
			c.MDNSDefault = newMDNSName()
			err = s.saveConfig(&c)
		}
		if c.Options.Port == 1024 {
			c.Options.Port = defaultPort
		}
	}
	return c, err
}

var pacific = func() *time.Location {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		panic(err)
	}
	return loc
}()

func midnight(t time.Time) time.Time {
	y, m, d := t.In(pacific).Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, pacific)
}

type Event struct {
	started      time.Time // Monotonic origin for live calls only.
	archive      *captureArchive
	RequestParts map[int]int `json:"requestParts,omitempty"`
	Details
	Source   string `json:"source,omitempty"`
	ByteSize int    `json:"bytes,omitempty"`

	ID        string `json:"id"`
	Time      int64  `json:"time"`
	Status    int    `json:"status,omitempty"`
	Duration  int64  `json:"duration,omitempty"`
	First     int64  `json:"first,omitempty"`
	Account   string `json:"account,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Key       string `json:"key,omitempty"`
	KeyID     string `json:"keyId,omitempty"`
	Model     string `json:"model,omitempty"`
	Protocol  string `json:"protocol,omitempty"`
	Stream    bool   `json:"stream,omitempty"`
	Usage     Usage  `json:"usage,omitzero"`
	Attempts  int    `json:"attempts,omitempty"`
	Rounds    int    `json:"rounds,omitempty"`
	Message   string `json:"message,omitempty"`
	Capture   string `json:"capture,omitempty"`
	Data      any    `json:"data,omitempty"`
	Launch    string `json:"launch,omitempty"`
}
type Limits struct {
	Days    int  `json:"days"`
	Hours   int  `json:"hours,omitempty"`
	MB      int  `json:"mb"`
	Enabled bool `json:"enabled"`
}

// A patch that selects days replaces an hourly policy. An unrelated edit
// (e.g. MB only) must leave the current unit alone.
func (l *Limits) UnmarshalJSON(data []byte) error {
	type limits Limits
	next := struct {
		limits
		Days  *int `json:"days"`
		Hours *int `json:"hours"`
	}{limits: limits(*l)}
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	*l = Limits(next.limits)
	if next.Days != nil {
		l.Days, l.Hours = *next.Days, 0
	}
	if next.Hours != nil {
		l.Hours = *next.Hours
	}
	return nil
}

// Publish a retention change at the same boundary as its durable write.
// Long-running requests and queued jobs can hold older snapshots. Ordinary
// config writes never need to wait for the history lock.
func (s *Store) saveGatewayConfig(old Config, next *Config) error {
	if old.Options.Calls == next.Options.Calls && old.Options.Logs == next.Options.Logs && old.Options.Captures == next.Options.Captures {
		return s.saveConfig(next)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveConfig(next); err != nil {
		return err
	}
	if s.retention == nil {
		s.retention = make(map[string]Limits, 3)
	}
	for _, k := range []string{"calls", "logs", "captures"} {
		if l := next.limits(k); l != old.limits(k) {
			s.retention[k] = l
		}
	}
	return nil
}

func (s *Store) append(kind string, r Event, lim Limits) error {
	_, err := s.appendVersion(kind, r, lim, historyGeneration{})
	return err
}

func (s *Store) appendVersion(kind string, r Event, lim Limits, generation historyGeneration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if generation.cleared() {
		return false, errHistoryCleared
	}
	if current, ok := s.retention[kind]; ok {
		// Neither enabling collection later nor an old in-flight job can
		// make a request persistent against the user's choice.
		current.Enabled = current.Enabled && lim.Enabled
		lim = current
	}
	if !lim.Enabled {
		if kind == "captures" {
			return false, nil
		}
		data, e := json.Marshal(r)
		if e != nil {
			return false, e
		}
		// A single oversized entry cannot fit even in an empty queue. Skip
		// it before evicting other entries or publishing a summary.
		budget := min(lim.MB, 8) << 20
		if len(data) > budget {
			return false, nil
		}
		r.ByteSize = len(data)
		s.temporary[kind] = append(s.temporary[kind], &r)
		s.bytes[kind] += len(data)
		for len(s.temporary[kind]) > 5000 || s.bytes[kind] > budget {
			if idx := s.indexes[kind]; idx != nil {
				idx.remove(s.temporary[kind][0])
			}
			s.bytes[kind] -= s.temporary[kind][0].ByteSize
			s.temporary[kind][0] = nil
			s.temporary[kind] = s.temporary[kind][1:]
		}
	} else {
		retained, e := s.persist(kind, &r, lim)
		if e != nil {
			return false, e
		}
		if !retained {
			// A late completion can itself be the oldest record.
			s.recordChange(kind)
			return false, nil
		}
	}
	if idx := s.indexes[kind]; idx != nil {
		idx.add(&r)
	} else if kind == "logs" && lim.Enabled && s.logLoad != nil {
		s.logLoad.inserted = append(s.logLoad.inserted, asLog(&r))
	}
	if kind == "calls" && lim.Enabled && s.callLoad != nil {
		s.callLoad.inserted = append(s.callLoad.inserted, r.historyRow())
	}
	s.recordChange(kind)
	return true, nil
}
func (s *Store) recordChange(kind string) {
	if s.revisions == nil {
		s.revisions = map[string]uint64{}
	}
	s.revisions[kind]++
	mask := storageChanged
	if kind == "calls" {
		mask |= callsChanged
	}
	s.updates.mark(mask)
}
func (s *Store) persist(kind string, r *Event, lim Limits) (bool, error) {
	key := kind + ":" + r.ID
	archive := r.archive
	extra := 0
	if archive != nil {
		if archive.err != nil {
			return false, archive.err
		}
		extra = archive.size
		r.RequestParts = archive.counts
		r.archive = nil
	}
	p, e := s.seal(key, r)
	if e != nil {
		return false, e
	}
	if len(p)+extra > lim.MB<<20 {
		return false, fmt.Errorf("单条记录超过存储上限")
	}
	r.ByteSize = len(p) + extra
	storedBytes := r.ByteSize
	stamp := r.retentionStamp(kind)
	const insert = "INSERT INTO events(kind,id,stamp,payload) VALUES(?,?,?,?)"
	var summary []byte
	if kind == "captures" {
		r.Data = nil
		r.RequestParts = nil
		summary, e = s.seal(key, r)
		if e != nil {
			return false, e
		}
		storedBytes += len(summary)
		if storedBytes > lim.MB<<20 {
			return false, fmt.Errorf("单条记录超过存储上限")
		}
	}
	usage, e := s.usageLocked(kind)
	if e != nil {
		return false, e
	}
	usage.count++
	usage.bytes += int64(storedBytes)
	excess := usage.bytes - (int64(lim.MB) << 20)
	// Ordinary log and call appends still need only a single INSERT.
	if kind != "captures" && excess <= 0 {
		if _, e = s.db.Exec(insert, kind, key, stamp, p); e != nil {
			return false, e
		}
	} else {
		tx, err := s.db.Begin()
		if err != nil {
			return false, err
		}
		defer tx.Rollback()
		if _, err = tx.Exec(insert, kind, key, stamp, p); err != nil {
			return false, err
		}
		if kind == "captures" {
			if _, err = tx.Exec("INSERT INTO capture_index(id,summary) VALUES(?,?)", key, summary); err != nil {
				return false, err
			}
			if err = archive.persist(tx, key); err != nil {
				return false, err
			}
		}
		if excess > 0 {
			if err = usage.trim(tx, kind, excess, 0); err != nil {
				return false, err
			}
		}
		if err = tx.Commit(); err != nil {
			return false, err
		}
	}
	s.publishUsage(kind, usage)
	largeCapture := kind == "captures" && storedBytes >= 1<<20
	moreActivity := !s.shrinkAfter.IsZero() && (kind == "calls" || kind == "captures")
	if largeCapture || moreActivity {
		s.shrinkAfter = time.Now().Add(time.Minute)
	}
	return !usage.removed[r.ID], nil
}

// Reclaim the SQLite page cache once after a burst. This is best effort:
// never wait for a busy database, force a Go GC or shrink on the request path.
func (s *Store) shrinkIdleCache(now time.Time) {
	if !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()
	if s.shrinkAfter.IsZero() || now.Before(s.shrinkAfter) || !s.archives.idle() ||
		s.db.Stats().InUse != 0 || s.reader.Stats().InUse != 0 {
		return
	}
	if _, err := s.db.Exec("PRAGMA shrink_memory"); err == nil {
		s.shrinkAfter = time.Time{}
	}
}

const payloadBytes = "length(payload) + CASE WHEN kind='captures' THEN coalesce((SELECT sum(length(payload)) FROM capture_parts WHERE capture_parts.id=events.id),0) ELSE 0 END"
const eventBytes = payloadBytes + " + CASE WHEN kind='captures' THEN coalesce((SELECT length(summary) FROM capture_index WHERE capture_index.id=events.id),0) ELSE 0 END"

type diskUsage struct {
	count, bytes int64
	removed      map[string]bool
}

// The budget includes summaries and all encrypted capture parts. Read the
// total once, then only visit the oldest rows needed to restore the budget.
func (s *Store) usageLocked(kind string) (diskUsage, error) {
	if err := s.loadSizesLocked(); err != nil {
		return diskUsage{}, err
	}
	v, _ := s.diskSizes[kind].(M)
	return diskUsage{count: number(v["count"]), bytes: number(v["bytes"])}, nil
}

func (u *diskUsage) trim(tx *sql.Tx, kind string, excess, cutoff int64) error {
	query := "SELECT id,stamp,seq," + eventBytes + " FROM events WHERE kind=?"
	args := []any{kind}
	if excess <= 0 {
		query += " AND stamp<?"
		args = append(args, cutoff)
	}
	rows, err := tx.Query(query+" ORDER BY stamp,seq", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var stamp, seq int64
	for rows.Next() {
		var key string
		var t, n, size int64
		if err = rows.Scan(&key, &t, &n, &size); err != nil {
			return err
		}
		if excess <= 0 && t >= cutoff {
			break
		}
		if u.removed == nil {
			u.removed = make(map[string]bool)
		}
		u.removed[strings.TrimPrefix(key, kind+":")] = true
		u.count--
		u.bytes -= size
		excess -= size
		stamp, seq = t, n
		if excess <= 0 && cutoff == 0 {
			break
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil || len(u.removed) == 0 {
		return err
	}
	_, err = tx.Exec("DELETE FROM events WHERE kind=? AND (stamp,seq)<=(?,?)", kind, stamp, seq)
	return err
}

// Publish only after COMMIT. Never mutate an object handed to a reader.
func (s *Store) publishUsage(kind string, usage diskUsage) {
	if usage.count == 0 {
		delete(s.diskSizes, kind)
	} else {
		s.diskSizes[kind] = M{"count": usage.count, "bytes": usage.bytes}
	}
	if kind == "captures" && len(usage.removed) > 0 {
		s.captureLinksChanged()
	}
	if kind == "calls" && s.callLoad != nil {
		maps.Copy(s.callLoad.removed, usage.removed)
	}
	if idx := s.indexes[kind]; idx != nil && len(usage.removed) > 0 {
		before := len(idx.unreadable)
		idx.discard(usage.removed)
		if len(idx.unreadable) != before {
			s.updates.mark(runtimeChanged)
		}
	} else if kind == "logs" && s.logLoad != nil {
		maps.Copy(s.logLoad.removed, usage.removed)
	}
}

func (v *Event) retentionStamp(kind string) int64 {
	t := v.Time
	if kind == "calls" {
		for _, a := range v.Charges {
			t = max(t, a.Time)
		}
	}
	return t
}

func (s *Store) prune(kind string, l Limits) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.retention[kind]; ok {
		l = current
	}
	var cutoff int64
	if l.Hours > 0 {
		cutoff = time.Now().Add(-time.Duration(l.Hours) * time.Hour).UnixMilli()
	} else if l.Days > 0 {
		now := time.Now()
		if kind == "calls" {
			now = midnight(now)
		}
		cutoff = now.AddDate(0, 0, -l.Days).UnixMilli()
	}
	usage, err := s.usageLocked(kind)
	if err != nil {
		return err
	}
	excess := usage.bytes - (int64(l.MB) << 20)
	if usage.count > 0 && (excess > 0 || cutoff != 0) {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = usage.trim(tx, kind, excess, cutoff); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		s.publishUsage(kind, usage)
	}
	expired := map[string]bool{}
	if len(s.temporary[kind]) > 0 {
		s.temporary[kind] = slices.DeleteFunc(s.temporary[kind], func(v *Event) bool {
			if cutoff != 0 && v.retentionStamp(kind) < cutoff {
				s.bytes[kind] -= v.ByteSize
				expired[v.ID] = true
				return true
			}
			return false
		})
		// Lowering the limit takes effect without waiting for the next append.
		budget := min(l.MB, 8) << 20
		for len(s.temporary[kind]) > 0 && s.bytes[kind] > budget {
			old := s.temporary[kind][0]
			expired[old.ID] = true
			s.bytes[kind] -= old.ByteSize
			s.temporary[kind][0] = nil
			s.temporary[kind] = s.temporary[kind][1:]
		}
		if idx := s.indexes[kind]; idx != nil && len(expired) != 0 {
			idx.discard(expired)
		}
	}
	if len(usage.removed) > 0 || len(expired) > 0 {
		s.recordChange(kind)
	}
	return nil
}

func (s *Store) list(kind string, before int64, limit int) ([]Event, int64, error) {
	_ = s.archives.wait(context.Background(), kind, "")
	if before == 0 {
		before = 1<<63 - 1
	}
	field := "payload"
	if kind == "captures" {
		field = "coalesce((SELECT summary FROM capture_index WHERE capture_index.id=events.id),payload)"
	}
	rows, e := s.db.Query("SELECT id,seq,"+field+" FROM events WHERE kind=? AND seq<? ORDER BY seq DESC LIMIT ?", kind, before, limit)
	if e != nil {
		return nil, 0, e
	}
	defer rows.Close()
	list := []Event{}
	var cursor int64
	for rows.Next() {
		var key string
		var p []byte
		if e = rows.Scan(&key, &cursor, &p); e != nil {
			return nil, 0, e
		}
		var v Event
		if e = s.open(key, p, &v); e != nil {
			return nil, 0, e
		}
		v.Data = nil
		v.normalizeThinkingLabel()
		list = append(list, v)
	}
	if len(list) < limit {
		cursor = 0
	}
	return list, cursor, rows.Err()
}
func (s *Store) detail(kind, id string) (Event, error) {
	return s.detailContext(context.Background(), kind, id)
}

func (s *Store) detailContext(ctx context.Context, kind, id string) (Event, error) {
	if err := s.archives.wait(ctx, kind, id); err != nil {
		return Event{}, err
	}
	record, err := s.readEvent(ctx, kind, id)
	if err == nil && kind == "calls" && record.Capture != "" {
		// Captures have their own retention policy. Check the index only,
		// without decrypting a potentially large request or response.
		var found int
		if s.reader.QueryRowContext(ctx, "SELECT 1 FROM events WHERE id=?", "captures:"+record.Capture).Scan(&found) == sql.ErrNoRows {
			record.clearCapture()
		}
	}
	return record, err
}

func (s *Store) readEvent(ctx context.Context, kind, id string) (Event, error) {
	var p, summary []byte
	var v Event
	k := kind + ":" + id
	// The encrypted summary already contains the size of all archived parts.
	// Read both rows in one snapshot, even during concurrent retention cleanup.
	err := s.reader.QueryRowContext(ctx, "SELECT payload,summary FROM events LEFT JOIN capture_index USING(id) WHERE id=?", k).Scan(&p, &summary)
	if err == sql.ErrNoRows && kind != "captures" {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, row := range s.temporary[kind] {
			if row.ID == id {
				return *row, nil
			}
		}
	}
	if err != nil {
		return v, err
	}
	if err = s.open(k, p, &v); err != nil {
		return Event{}, err
	}
	v.normalizeThinkingLabel()
	v.ByteSize = len(p)
	if len(v.RequestParts) > 0 {
		var index Event
		if len(summary) > 0 && s.open(k, summary, &index) == nil && index.ByteSize >= len(p) {
			v.ByteSize = index.ByteSize
		} else {
			err = s.reader.QueryRowContext(ctx, "SELECT "+payloadBytes+" FROM events WHERE id=?", k).Scan(&v.ByteSize)
		}
	}
	return v, err
}

func (s *Store) sizes() M {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadSizesLocked() != nil {
		return M{}
	}
	return maps.Clone(s.diskSizes)
}

func (s *Store) loadSizesLocked() error {
	if s.diskSizes != nil {
		return nil
	}
	m := M{}
	rows, err := s.db.Query("SELECT kind, count(*),sum(" + eventBytes + ") FROM events GROUP BY kind")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var n, b int64
		if err := rows.Scan(&kind, &n, &b); err != nil {
			return err
		}
		m[kind] = M{"count": n, "bytes": b}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.diskSizes = m
	return nil
}
func (s *Store) clear(kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, e := s.db.Exec("DELETE FROM events WHERE kind=?", kind)
	if e == nil {
		s.archives.generation(kind).source.Add(1)
		if idx := s.indexes[kind]; idx != nil && len(idx.unreadable) != 0 {
			s.updates.mark(runtimeChanged)
		}
		delete(s.diskSizes, kind)
		if kind == "captures" {
			s.captureLinksChanged()
		}
		delete(s.temporary, kind)
		delete(s.indexes, kind)
		if kind == "calls" && s.callLoad != nil {
			s.indexes[kind] = &eventIndex{}
		}
		if kind == "logs" && s.logLoad != nil {
			s.indexes[kind] = &eventIndex{logRows: make([]*logRecord, 0)}
		}
		delete(s.bytes, kind)
		s.recordChange(kind)
	}
	return e
}

// Launch IDs are encrypted in the payload. Delete the matching indexed IDs in
// one transaction before changing either the memory queue or the shared index.
func (s *Store) clearLogLaunch(launch string) error {
	if launch == "" {
		return errors.New("请选择要清空的启动批次")
	}
	_ = s.archives.wait(context.Background(), "logs", "")
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.indexLocked("logs")
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("DELETE FROM events WHERE kind='logs' AND id=?")
	if err != nil {
		return err
	}
	defer stmt.Close()
	selected := func(v *Event) bool { return v.Launch == launch }
	for _, v := range idx.logRows {
		if v.Launch == launch {
			if _, err = stmt.Exec("logs:" + v.ID); err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	idx.logRows = slices.DeleteFunc(idx.logRows, func(v *logRecord) bool { return v.Launch == launch })
	idx.logCursor, idx.logSeen, idx.page = "", 0, nil
	s.temporary["logs"] = slices.DeleteFunc(s.temporary["logs"], selected)
	s.bytes["logs"] = 0
	for _, v := range s.temporary["logs"] {
		s.bytes["logs"] += v.ByteSize
	}
	s.diskSizes = nil
	s.recordChange("logs")
	return nil
}
