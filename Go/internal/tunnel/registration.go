package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cloudflare/cloudflared/tunnelrpc/proto"
	"zombiezen.com/go/capnproto2/rpc"
)

// The control stream is a full duplex Cap'n Proto RPC connection. Keep its
// writer alive until RPC teardown completes, including cancellation.
type controlStream struct {
	io.ReadCloser
	writer http.ResponseWriter
	mu     sync.Mutex
	closed bool
}

func (s *controlStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, io.ErrClosedPipe
	}
	rc := http.NewResponseController(s.writer)
	_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	defer rc.SetWriteDeadline(time.Time{})
	n, err := s.writer.Write(p)
	if err == nil {
		err = rc.Flush()
	}
	return n, err
}
func (s *controlStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.ReadCloser.Close()
}

// RPC internals may include payloads. Only report our own stage descriptions.
type quietLog struct{}

func (quietLog) Infof(context.Context, string, ...any)  {}
func (quietLog) Errorf(context.Context, string, ...any) {}

type registrationFailure struct {
	reason    string
	permanent bool
	after     time.Duration
}

func (e *registrationFailure) Error() string { return e.reason }

func (s *edgeSession) register(ctx context.Context, peer proto.RegistrationServer) (string, error) {
	c := s.client
	response, err := peer.RegisterConnection(ctx, func(p proto.RegistrationServer_registerConnection_Params) error {
		auth, err := p.NewAuth()
		if err != nil {
			return err
		}
		if err = auth.SetAccountTag(c.token.Account); err != nil {
			return err
		}
		secret, err := decode(c.token.Secret)
		if err != nil {
			return err
		}
		if err = auth.SetTunnelSecret(secret); err != nil {
			return err
		}
		if err = p.SetTunnelId(c.token.ID[:]); err != nil {
			return err
		}
		p.SetConnIndex(uint8(s.index))
		opts, err := p.NewOptions()
		if err != nil {
			return err
		}
		opts.SetNumPreviousAttempts(uint8(min(s.attempts, 255)))
		var ip net.IP
		if s.quicConn != nil {
			if addr, ok := s.quicConn.LocalAddr().(*net.UDPAddr); ok {
				ip = addr.IP
			}
		} else if addr, ok := s.conn.LocalAddr().(*net.TCPAddr); ok {
			ip = addr.IP
		}
		if ip != nil && !ip.IsUnspecified() {
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			if err = opts.SetOriginLocalIp(ip); err != nil {
				return err
			}
		}
		info, err := opts.NewClient()
		if err != nil {
			return err
		}
		if err = info.SetClientId(c.id[:]); err != nil {
			return err
		}
		if err = info.SetVersion("2026.12.0"); err != nil {
			return err
		}
		if err = info.SetArch(runtime.GOOS + "_" + runtime.GOARCH); err != nil {
			return err
		}
		list, err := info.NewFeatures(2)
		if err != nil {
			return err
		}
		if err = list.Set(0, "serialized_headers"); err != nil {
			return err
		}
		return list.Set(1, "allow_remote_config")
	}).Result().Struct()
	if err != nil {
		return "", err
	}
	result := response.Result()
	if result.HasError() {
		e, err := result.Error()
		if err != nil {
			return "", err
		}
		cause, _ := e.Cause()
		reason := "边缘节点拒绝注册，请检查 Tunnel Token 和隧道状态"
		duplicate := strings.Contains(strings.ToLower(cause), "duplicate") || strings.Contains(strings.ToLower(cause), "already connected")
		if duplicate {
			reason = "该边缘节点已有连接，正在切换节点"
		}
		return "", &registrationFailure{reason: reason, permanent: !duplicate && !e.ShouldRetry(), after: time.Duration(e.RetryAfter())}
	}
	if !result.HasConnectionDetails() {
		return "", errors.New("注册响应无连接信息")
	}
	details, err := result.ConnectionDetails()
	if err != nil {
		return "", err
	}
	id, err := details.Uuid()
	if err != nil || len(id) != 16 {
		return "", errors.New("无效的连接 ID")
	}
	if !details.TunnelIsRemotelyManaged() {
		return "", &registrationFailure{reason: "仅支持由 Cloudflare 远程管理的 Named Tunnel", permanent: true}
	}
	location, err := details.LocationName()
	if err != nil || len(location) > 40 {
		return "", errors.New("无效的边缘节点信息")
	}
	if location == "" {
		location = "Cloudflare"
	}
	return location, nil
}

func (s *edgeSession) control(w http.ResponseWriter, r *http.Request) {
	if !s.claimed.CompareAndSwap(false, true) {
		http.Error(w, "duplicate control stream", 409)
		return
	}
	defer s.conn.Close()
	w.Header().Set(metaHeader, originMeta)
	w.WriteHeader(http.StatusOK)
	if err := http.NewResponseController(w).Flush(); err != nil {
		return
	}
	stream := &controlStream{ReadCloser: r.Body, writer: w}
	s.runControl(r.Context(), stream)
}

func (s *edgeSession) runControl(ctx context.Context, stream io.ReadWriteCloser) {
	defer stream.Close()
	conn := rpc.NewConn(rpc.StreamTransport(stream), rpc.ConnLog(quietLog{}))
	defer conn.Close()
	peer := proto.RegistrationServer{Client: conn.Bootstrap(ctx)}
	location, err := s.register(ctx, peer)
	if err != nil {
		var failure *registrationFailure
		if errors.As(err, &failure) {
			s.failure = failure
		}
		return
	}
	s.registered.Store(true)
	s.client.connected(s.index, location, s.protocol)
	select {
	case <-s.client.ctx.Done():
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = peer.UnregisterConnection(ctx, func(p proto.RegistrationServer_unregisterConnection_Params) error { return nil }).Struct()
	case <-ctx.Done():
	case <-conn.Done():
	}
}
