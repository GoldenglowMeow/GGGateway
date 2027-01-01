package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestInstanceActivationResult(t *testing.T) {
	failure := errors.New("connection failed")
	if err := checkInstanceActivation(nil, failure); !errors.Is(err, failure) {
		t.Fatal("lost the activation request failure", err)
	}
	timeout := &url.Error{Op: "Post", URL: "http://local/admin/open", Err: context.DeadlineExceeded}
	if err := checkInstanceActivation(nil, timeout); err == nil || !strings.Contains(err.Error(), "超时") || strings.Contains(err.Error(), timeout.URL) {
		t.Fatal("expected a local timeout message", err)
	}
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		err := checkInstanceActivation(&http.Response{StatusCode: status, Body: http.NoBody}, nil)
		if (err == nil) != (status == http.StatusOK) {
			t.Fatalf("unexpected activation result for HTTP %d: %v", status, err)
		}
	}
}
