package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/GoldenglowMeow/GGGateway/Go/internal/browser"
)

const interpreterDiskLimit = 16

// Cache only hash-verified interpreter code. Challenge bodies, program state
// and per-account snapshots are never persisted here.
func (s *Store) interpreter(ctx context.Context, hash string) string {
	var p []byte
	var source string
	if s.db.QueryRowContext(ctx, "SELECT payload FROM interpreters WHERE hash=?", hash).Scan(&p) != nil ||
		s.open("interpreter:"+hash, p, &source) != nil {
		return ""
	}
	return source
}

func (s *Store) saveInterpreter(ctx context.Context, hash, source string) error {
	data, err := s.seal("interpreter:"+hash, source)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO interpreters(hash,payload) VALUES(?,?)", hash, data); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM interpreters WHERE rowid NOT IN (SELECT rowid FROM interpreters ORDER BY rowid DESC LIMIT ?)", interpreterDiskLimit); err != nil {
		return err
	}
	return tx.Commit()
}

type renewal struct{ hash, snapshot string }

func (s *session) challenge(ctx context.Context, cache *scriptCache, old *renewal) (M, error) {
	payload := A{"lmnUSbltwc5ULv48iKLX"}
	if old != nil {
		payload = append(payload, old.hash, old.snapshot)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	data, err := s.fetch(ctx, challengeURL, raw, "AIzaSyBGb5fGAyC-pRcRU6MUHb__b_vKha71HRE", nil)
	if err != nil {
		return nil, err
	}
	fields, err := challengeFields(data)
	if err != nil {
		return nil, err
	}
	return cache.params(ctx, s, fields)
}

func (s *session) renew(ctx context.Context) *renewal {
	if s.scriptHash == "" || !s.slot.Ready() {
		return nil
	}
	// Eviction can race Ready. In that case the next regular Sign creates a fresh slot.
	snapshot, err := s.pool.Sign(ctx, &s.slot, "", "", func() (M, error) { return nil, errors.New("原签名环境已释放") })
	if err != nil || snapshot == "" {
		if !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(err, context.Canceled) {
			detail := browser.FailureDiagnostic(err)
			if detail == "" {
				detail = "WAA 续签快照不可用"
			}
			s.warn(ctx, detail+"，回退全量拉取 Challenge")
		}
		return nil
	}
	return &renewal{s.scriptHash, snapshot}
}

func (s *session) signDigest(ctx context.Context, cache *scriptCache, digest, sample string, reload bool) (string, bool, error) {
	var old *renewal
	if !reload && !s.expires.IsZero() && !time.Now().Before(s.expires) {
		old = s.renew(ctx)
		s.slot.Release()
	}
	s.slot.AuthUser = s.auth
	diag := diagnosticsFor(ctx)
	// A renderer failure can be retried locally once before contacting GenerateContent.
	// Transport, login and quota errors stay with the outer account scheduler.
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		var challengeErr error
		var hash string
		var programLen int
		if diag != nil {
			diag.localStage("本地签名")
		}
		proof, err := s.pool.Sign(ctx, &s.slot, digest, sample, func() (M, error) {
			data, e := s.challenge(ctx, cache, old)
			if e != nil && old != nil && !requiredFailure(ctx, e) {
				s.warn(ctx, "WAA 增量续签失败，重新获取完整会话")
				data, e = s.challenge(ctx, cache, nil)
			}
			challengeErr = e
			if e == nil {
				hash = str(data["scriptDigest"])
				programLen = len(str(data["bytecode"]))
				if diag != nil {
					diag.localStage("本地签名")
				}
			}
			return data, e
		})
		if err == nil {
			if hash != "" {
				s.scriptHash = hash
				s.programLen = programLen
				s.expires = time.Now().Add(12 * time.Hour)
				s.report(ctx, "Session", "INFO", fmt.Sprintf("WAA 桥接已就绪（解释器 %s，progLen=%d）", interpreterID(hash), programLen))
			}
			return proof, hash != "", nil
		}
		if !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
			if detail := browser.FailureDiagnostic(err); detail != "" {
				s.warn(ctx, detail)
			}
		}
		var upstream *problem
		if attempt > 0 || challengeErr != nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &upstream) {
			return "", false, err
		}
		s.slot.Release()
		s.scriptHash = ""
		old = nil
		s.warn(ctx, "WAA 签名异常，重建签名页后重试")
	}
}

func (s *session) sign(ctx context.Context, cache *scriptCache, digest, sample string, reload bool) (signed, error) {
	ctx, cancel := context.WithTimeout(ctx, 65*time.Second)
	defer cancel()
	if err := s.lock(ctx); err != nil {
		return signed{}, err
	}
	defer s.unlock()
	if _, err := s.pool.UserAgent(ctx); err != nil {
		return signed{}, err
	}
	// Keep the previous visit until metadata can replace it or invalidate it
	// on an identity change or explicit refusal.
	if reload {
		s.slot.Release()
		s.scriptHash = ""
	}
	termsCreatedNew := false
	if reload || s.visit == "" || !s.retryMetadataAt.IsZero() && !time.Now().Before(s.retryMetadataAt) {
		var err error
		termsCreatedNew, err = s.metadata(ctx, cache)
		if err != nil {
			return signed{}, err
		}
	}
	proof, createdNew, err := s.signDigest(ctx, cache, digest, sample, reload)
	if err != nil {
		return signed{}, err
	}
	if diag := diagnosticsFor(ctx); diag != nil {
		diag.didSign(s.scriptHash, s.programLen, createdNew || termsCreatedNew, proof, sample, s.auth)
		diag.layout = s.slot.LayoutSummary()
		diag.localStage("准备生成请求")
	}
	return signed{proof, s.site, s.visit, s.extension, s.email, s.auth}, nil
}
