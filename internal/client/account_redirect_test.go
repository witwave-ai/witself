package client

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A redirect must not carry the operator token to another address.
func TestResendVerificationRedirect(t *testing.T) {
	var foreign atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreign.Add(1) }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	if _, err := ResendVerification(t.Context(), server.URL, "acc_redirect", "synthetic-operator"); err == nil {
		t.Error("a redirect counted as a success")
	}
	if foreign.Load() != 0 {
		t.Error("the request followed the redirect")
	}
}
