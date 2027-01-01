package tunnel

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/cloudflare/cloudflared/tlsconfig"
	"github.com/cloudflare/cloudflared/tunnelrpc/proto"
	"github.com/quic-go/quic-go"
	"zombiezen.com/go/capnproto2/rpc"
)

// cloudflared's QUIC transport is a bidirectional stream protocol, not HTTP/3.
// See cloudflared/connection/quic_connection.go and tunnelrpc/quic/protocol.go.
const (
	quicSNI     = "quic.cftunnel.com"
	quicALPN    = "argotunnel"
	dataPrefix  = "\x0a\x36\xcd\x12\xa1\x3e"
	rpcPrefix   = "\x52\xbb\x82\x5c\xdb\x65"
	dataVersion = "01"
)

func quicConfig(ipv6 bool) *quic.Config {
	size := uint16(1232)
	if ipv6 {
		size = 1252
	}
	return &quic.Config{
		HandshakeIdleTimeout: 5 * time.Second, MaxIdleTimeout: 5 * time.Second, KeepAlivePeriod: time.Second,
		InitialPacketSize: size, EnableDatagrams: true,
		MaxIncomingStreams: 64, MaxIncomingUniStreams: -1,
		InitialStreamReceiveWindow: 256 << 10, MaxStreamReceiveWindow: 512 << 10,
		InitialConnectionReceiveWindow: 2 << 20, MaxConnectionReceiveWindow: 4 << 20,
	}
}

func dialQUICEdge(ctx context.Context, index, attempt int) (*quic.Conn, string) {
	host, offset := edgeTarget(edgeHosts(ctx), index, attempt)
	return dialQUICHost(ctx, host, offset, nil)
}

func dialQUICHost(ctx context.Context, host string, offset int, info map[string]string) (*quic.Conn, string) {
	// Bound the entire attempt, including DNS and a second address family.
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	endpoints := edgeAddresses(ctx, host, offset, nil)
	if len(endpoints) == 0 {
		return nil, "无法解析 Cloudflare 边缘节点，请检查 DNS"
	}
	cfg, err := tlsconfig.CreateTunnelConfig("", quicSNI)
	if err != nil {
		return nil, "无法加载边缘节点证书"
	}
	cfg.MinVersion = tls.VersionTLS13
	cfg.NextProtos = []string{quicALPN}
	message := "握手失败，请检查网络和代理是否允许 UDP 7844"
	for i, addr := range endpoints {
		if ctx.Err() != nil {
			break
		}
		ip, _, _ := net.SplitHostPort(addr)
		if info != nil {
			if i != 0 {
				info["QUIC 目标 IP"] += "、"
			}
			info["QUIC 目标 IP"] += ip
		}
		try, stop := context.WithTimeout(ctx, 6*time.Second/time.Duration(len(endpoints)-i))
		conn, err := quic.DialAddr(try, addr, cfg, quicConfig(strings.Contains(ip, ":")))
		stop()
		if err == nil {
			return conn, ""
		}
		var verify *tls.CertificateVerificationError
		var timeout net.Error
		if errors.As(err, &verify) {
			message = "边缘证书校验失败，请检查系统时间和代理设置"
		} else if errors.As(err, &timeout) && timeout.Timeout() {
			message = "握手超时，请检查网络和代理是否允许 UDP 7844"
		}
	}
	return nil, message
}

// A QUIC FIN only closes the sender. RPC transport shutdown must also
// interrupt its receive loop without racing an in-flight write.
type rpcStream struct {
	*quic.Stream
	mu     sync.Mutex
	closed bool
}

func (s *rpcStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, io.ErrClosedPipe
	}
	_ = s.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return s.Stream.Write(p)
}

func (s *rpcStream) Close() error {
	s.CancelRead(0)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.Stream.Close()
}

func (s *edgeSession) serveQUIC(ctx context.Context) {
	// Only the connector opens stream zero. The edge initiates all subsequent
	// request/configuration streams, even during registration.
	conn := s.quicConn
	control, err := conn.OpenStreamSync(ctx)
	if err != nil {
		return
	}
	s.serving.Go(func() {
		defer s.close()
		s.runControl(control.Context(), &rpcStream{Stream: control})
	})
	for {
		stream, err := conn.AcceptStream(ctx)
		if err != nil {
			return
		}
		s.serving.Add(1)
		go s.handleQUICStream(stream)
	}
}

func (s *edgeSession) handleQUICStream(stream *quic.Stream) {
	group := &s.serving
	defer func() { group.Done() }()
	complete := false
	defer func() {
		// Isolate a handler abort just as net/http does for HTTP/2 streams.
		if recovered := recover(); recovered != nil {
			complete = false
			s.client.log("WARN", "QUIC 请求已中断")
		}
		stream.CancelRead(0)
		if complete {
			_ = stream.Close()
		} else {
			stream.CancelWrite(0)
		}
	}()
	_ = stream.SetReadDeadline(time.Now().Add(15 * time.Second))
	var prefix [len(dataPrefix)]byte
	if _, err := io.ReadFull(stream, prefix[:]); err != nil {
		return
	}
	switch string(prefix[:]) {
	case rpcPrefix:
		s.serveConfig(stream)
		complete = true
	case dataPrefix:
		// Transfer ownership before letting the session finish. The worker
		// can reconnect while this request drains into the local archive.
		s.client.requests.Add(1)
		group.Done()
		group = &s.client.requests
		complete = s.serveQUICRequest(stream)
	}
}

// Only configuration RPCs are supported. No private-network / UDP proxy is
// registered on this endpoint.
func (s *edgeSession) serveConfig(stream *quic.Stream) {
	ctx, cancel := context.WithTimeout(stream.Context(), 15*time.Second)
	defer cancel()
	peer := proto.ConfigurationManager_ServerToClient(s)
	conn := rpc.NewConn(rpc.StreamTransport(&rpcStream{Stream: stream}), rpc.MainInterface(peer.Client), rpc.ConnLog(quietLog{}))
	defer conn.Close()
	select {
	case <-ctx.Done():
	case <-s.client.ctx.Done():
	case <-conn.Done():
	}
}

func (s *edgeSession) UpdateConfiguration(call proto.ConfigurationManager_updateConfiguration) error {
	config, err := call.Params.Config()
	if err != nil {
		return err
	}
	result, err := call.Results.NewResult()
	if err != nil {
		return err
	}
	before := s.client.Status().Version
	if len(config) > 1<<20 {
		config = nil
	}
	reply := s.client.applyVersion(int64(call.Params.Version()), config)
	s.client.reportRoutes(before, reply)
	result.SetLatestAppliedVersion(int32(reply.Version))
	if reply.Error != "" {
		return result.SetErr(reply.Error)
	}
	return nil
}
