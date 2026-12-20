package client

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBootstrapLoginRefusesRedirects(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var initial, foreign atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				foreign.Add(1)
			}))
			defer target.Close()
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				initial.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/auth/bootstrap" {
					t.Error("unexpected bootstrap request")
				}
				http.Redirect(w, r, target.URL, status)
			}))
			defer issuer.Close()

			result, err := BootstrapLogin(t.Context(), issuer.URL, rand.Text())
			if initial.Load() != 1 || foreign.Load() != 0 {
				t.Errorf("requests to issuer and target = %d, %d, want 1, 0", initial.Load(), foreign.Load())
			}
			if result != nil || err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) {
				t.Error("expected a login error naming the redirect status")
			}
		})
	}
}
