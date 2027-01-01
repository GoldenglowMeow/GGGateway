package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"time"
)

// A second desktop launch asks the existing process to open its own console.
// A listener that merely occupied the port must never get the management key.
const activatePath = "/_desktop/open"

func activationProof(key, port, stamp string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte("GGGateway desktop open\n" + port + "\n" + stamp))
	return hex.EncodeToString(h.Sum(nil))
}

func desktopHandler(next http.Handler, password func() string, open func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != activatePath {
			next.ServeHTTP(w, r)
			return
		}
		key := password()
		addr, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		stamp := r.Header.Get("X-GG-Time")
		ts, err := strconv.ParseInt(stamp, 10, 64)
		now := time.Now().Unix()
		if addr == nil || !net.ParseIP(host).IsLoopback() || r.Method != http.MethodPost || r.Header.Get("Origin") != "" ||
			err != nil || ts < now-10 || ts > now+10 ||
			!hmac.Equal([]byte(r.Header.Get("X-GG-Open")), []byte(activationProof(key, strconv.Itoa(addr.Port), stamp))) {
			http.NotFound(w, r)
			return
		}
		open()
		w.Header().Set("X-GG-Opened", activationProof(key, strconv.Itoa(addr.Port), "ok/"+stamp))
		w.WriteHeader(http.StatusNoContent)
	})
}

func activateDesktop(base, key string) bool {
	req, err := http.NewRequest(http.MethodPost, base+activatePath, nil)
	if err != nil {
		return false
	}
	if host := req.URL.Hostname(); host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return false
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("X-GG-Time", stamp)
	req.Header.Set("X-GG-Open", activationProof(key, req.URL.Port(), stamp))
	client := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusNoContent && hmac.Equal([]byte(res.Header.Get("X-GG-Opened")), []byte(activationProof(key, req.URL.Port(), "ok/"+stamp)))
}
