package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDesktopActivation(t *testing.T) {
	var activated atomic.Int32
	const key = "local-only-management-key"
	var password atomic.Value
	password.Store(key)
	s := httptest.NewServer(desktopHandler(http.NotFoundHandler(), func() string { return password.Load().(string) }, func() { activated.Add(1) }))
	defer s.Close()
	if activateDesktop(s.URL, "wrong-key") || activated.Load() != 0 {
		t.Fatal("unverified client activated the console")
	}
	if !activateDesktop(s.URL, key) || activated.Load() != 1 {
		t.Fatal("could not reopen the console")
	}
	password.Store("replacement-management-password")
	if activateDesktop(s.URL, key) || !activateDesktop(s.URL, password.Load().(string)) || activated.Load() != 2 {
		t.Fatal("desktop activation kept the old password")
	}
	wrong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.String(), key) || r.Header.Get("Authorization") != "" || strings.Contains(r.Header.Get("X-GG-Open"), key) {
			t.Error("management key sent to unverified server")
		}
		http.Redirect(w, r, s.URL+activatePath, http.StatusTemporaryRedirect)
	}))
	defer wrong.Close()
	if activateDesktop(wrong.URL, key) || activated.Load() != 2 {
		t.Fatal("followed a redirect to another process")
	}
}
