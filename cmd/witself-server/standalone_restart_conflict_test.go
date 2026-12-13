package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
)

func matchesStandaloneRestartConflict(err error, message string) bool {
	return err != nil && errors.Is(err, client.ErrConflict) && err.Error() == message
}

func TestStandaloneRestartConflict(t *testing.T) {
	const (
		changedFence   = "memory changed since deletion preview"
		changedRequest = "idempotency key was reused for a different memory deletion"
	)
	cases := []struct {
		name    string
		message string
		swapped string
	}{
		{name: "changed fence", message: changedFence, swapped: changedRequest},
		{name: "changed request", message: changedRequest, swapped: changedFence},
	}

	t.Run("uncoded_409", func(t *testing.T) {
		for _, tc := range cases {
			err := standaloneRestartConflictInput(t, tc.name, http.StatusConflict, tc.message, client.ErrConflict)
			var apiErr *client.APIError
			if errors.As(err, &apiErr) {
				t.Errorf("%s fixture response decoded as a coded API error", tc.name)
			}
			if !matchesStandaloneRestartConflict(err, tc.message) {
				t.Errorf("%s uncoded conflict with the exact message must match", tc.name)
			}
		}
	})
	t.Run("swapped_messages", func(t *testing.T) {
		for _, tc := range cases {
			err := standaloneRestartConflictInput(t, tc.name, http.StatusConflict, tc.swapped, client.ErrConflict)
			if matchesStandaloneRestartConflict(err, tc.message) {
				t.Errorf("%s conflict with the other case's message must fail", tc.name)
			}
		}
	})
	t.Run("wrong_status", func(t *testing.T) {
		for _, tc := range cases {
			err := standaloneRestartConflictInput(t, tc.name, http.StatusBadRequest, tc.message, client.ErrBadRequest)
			if matchesStandaloneRestartConflict(err, tc.message) {
				t.Errorf("%s bad request with the exact message must fail", tc.name)
			}
		}
	})
	t.Run("generic_conflict", func(t *testing.T) {
		for _, tc := range cases {
			err := standaloneRestartConflictInput(t, tc.name, http.StatusConflict, "conflict", client.ErrConflict)
			if matchesStandaloneRestartConflict(err, tc.message) {
				t.Errorf("%s conflict with a generic message must fail", tc.name)
			}
		}
	})
	t.Run("nil", func(t *testing.T) {
		for _, tc := range cases {
			if matchesStandaloneRestartConflict(nil, tc.message) {
				t.Errorf("%s nil error must fail", tc.name)
			}
		}
	})
}

func standaloneRestartConflictInput(t *testing.T, name string, status int, message string, wantClass error) error {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("%s fixture listener could not bind", name)
	}
	fixture := &httptest.Server{
		Listener: listener,
		Config: &http.Server{
			ReadHeaderTimeout: 5 * time.Second,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("%s fixture received a request other than GET", name)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
					t.Errorf("%s fixture response could not be written", name)
				}
			}),
		},
	}
	fixture.Start()
	defer fixture.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = client.GetMemory(ctx, fixture.URL, "", "synthetic")
	if err == nil || err.Error() != message {
		t.Fatalf("%s fixture response did not preserve the exact public message", name)
	}
	if !errors.Is(err, wantClass) || errors.Is(err, client.ErrConflict) != (wantClass == client.ErrConflict) {
		t.Fatalf("%s fixture response did not have the expected error identity", name)
	}
	return err
}
