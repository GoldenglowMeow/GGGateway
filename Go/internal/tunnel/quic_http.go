package tunnel

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cloudflare/cloudflared/tunnelrpc/proto"
	"github.com/quic-go/quic-go"
	"golang.org/x/net/http/httpguts"
	capnp "zombiezen.com/go/capnproto2"
)

// The HTTP body shares the request stream with the response. A body close
// interrupts pending reads, without sending a FIN on the response side.
type requestStream struct{ stream *quic.Stream }

func (r requestStream) Read(p []byte) (int, error) { return r.stream.Read(p) }
func (r requestStream) Close() error               { r.stream.CancelRead(0); return nil }

// A peer can leave the send side open while it waits for the response.
// For fixed-size uploads the last byte, not FIN, completes the HTTP body.
type fixedRequestBody struct {
	io.ReadCloser
	remaining int64
}

func (b *fixedRequestBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	if err == io.EOF && b.remaining != 0 {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func (s *edgeSession) serveQUICRequest(stream *quic.Stream) bool {
	var version [len(dataVersion)]byte
	if _, err := io.ReadFull(stream, version[:]); err != nil || string(version[:]) != dataVersion {
		return false
	}
	decoder := capnp.NewDecoder(stream)
	decoder.MaxMessageSize = 192 << 10
	msg, err := decoder.Decode()
	if err != nil {
		return false
	}
	request, err := proto.ReadRootConnectRequest(msg)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	stop := context.AfterFunc(s.client.ctx, cancel)
	defer stop()
	interrupt := context.AfterFunc(ctx, func() { stream.CancelRead(0) })
	defer interrupt()
	w := &quicResponse{stream: stream, header: make(http.Header)}
	r, err := quicRequest(ctx, request, requestStream{stream})
	if err != nil {
		http.Error(w, "invalid tunnel request", http.StatusBadRequest)
	} else {
		r.RemoteAddr = s.quicConn.RemoteAddr().String()
		s.client.forward(w, r, s.registered.Load())
	}
	if ctx.Err() != nil {
		return false
	}
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return w.err == nil
}

var invalidRequest = errors.New("invalid tunnel request")

func quicRequest(ctx context.Context, request proto.ConnectRequest, body io.ReadCloser) (*http.Request, error) {
	dest, err := request.Dest()
	if err != nil || dest == "" || len(dest) > 65536 || request.Type() != proto.ConnectionType_http {
		return nil, invalidRequest
	}
	metadata, err := request.Metadata()
	if err != nil || metadata.Len() > 1024 {
		return nil, invalidRequest
	}
	var method, host string
	headers := make(http.Header)
	var length string
	for i := 0; i < metadata.Len(); i++ {
		field := metadata.At(i)
		key, err := field.Key()
		if err != nil {
			return nil, err
		}
		value, err := field.Val()
		if err != nil {
			return nil, err
		}
		switch key {
		case "HttpMethod":
			method = value
		case "HttpHost":
			host = value
		default:
			name, ok := strings.CutPrefix(key, "HttpHeader:")
			if !ok {
				continue
			}
			// QUIC headers are already unpacked. In particular a public
			// Cf-Cloudflared-Request-Headers must never be unpacked again.
			if internalHeader(name) {
				continue
			}
			if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
				return nil, invalidRequest
			}
			if strings.EqualFold(name, "Content-Length") {
				if length != "" || value == "" {
					return nil, invalidRequest
				}
				length = value
			}
			headers.Add(name, value)
		}
	}
	if method == "" || host == "" || !httpguts.ValidHostHeader(host) {
		return nil, invalidRequest
	}
	r, err := http.NewRequestWithContext(ctx, method, dest, body)
	if err != nil || r.URL.User != nil || r.URL.Opaque != "" || r.URL.Fragment != "" || (r.URL.Scheme != "" && r.URL.Scheme != "https" && r.URL.Scheme != "http") {
		return nil, invalidRequest
	}
	if r.URL.Path == "" && r.URL.Host != "" {
		r.URL.Path = "/"
	}
	r.Host, r.Header, r.RequestURI = host, headers, r.URL.RequestURI()
	r.ContentLength = -1
	if length != "" {
		n, e := strconv.ParseInt(length, 10, 64)
		if e != nil || n < 0 {
			return nil, invalidRequest
		}
		r.ContentLength = n
	}
	if r.ContentLength == 0 || (r.ContentLength < 0 && (method == "GET" || method == "HEAD" || method == "OPTIONS")) {
		r.ContentLength = 0
		r.Body = http.NoBody
	} else if r.ContentLength > 0 {
		r.Body = &fixedRequestBody{ReadCloser: body, remaining: r.ContentLength}
	}
	return r, nil
}

type quicResponse struct {
	stream *quic.Stream
	header http.Header
	sent   bool
	err    error
}

func (w *quicResponse) Header() http.Header                { return w.header }
func (w *quicResponse) SetReadDeadline(t time.Time) error  { return w.stream.SetReadDeadline(t) }
func (w *quicResponse) SetWriteDeadline(t time.Time) error { return w.stream.SetWriteDeadline(t) }

func (w *quicResponse) WriteHeader(status int) {
	if w.sent {
		return
	}
	w.sent = true
	_ = w.stream.SetWriteDeadline(time.Now().Add(60 * time.Second))
	w.err = writeConnectResponse(w.stream, status, w.header)
}

func (w *quicResponse) Write(p []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.stream.Write(p)
	w.err = err
	return n, err
}

// Stream.Write queues bytes directly in quic-go. No intermediate buffered writer.
func (w *quicResponse) FlushError() error {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return w.err
}
func (w *quicResponse) Flush() { _ = w.FlushError() }

func writeConnectResponse(w io.Writer, status int, headers http.Header) error {
	msg, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
	if err != nil {
		return err
	}
	response, err := proto.NewRootConnectResponse(seg)
	if err != nil {
		return err
	}
	count := 1
	for name, values := range headers {
		if !internalHeader(name) {
			count += len(values)
		}
	}
	fields, err := response.NewMetadata(int32(count))
	if err != nil {
		return err
	}
	i := 0
	add := func(key, value string) error {
		field := fields.At(i)
		i++
		if err := field.SetKey(key); err != nil {
			return err
		}
		return field.SetVal(value)
	}
	if err := add("HttpStatus", strconv.Itoa(status)); err != nil {
		return err
	}
	for name, values := range headers {
		if internalHeader(name) {
			continue
		}
		for _, value := range values {
			if err := add("HttpHeader:"+name, value); err != nil {
				return err
			}
		}
	}
	if _, err = io.WriteString(w, dataPrefix+dataVersion); err != nil {
		return err
	}
	return capnp.NewEncoder(w).Encode(msg)
}
