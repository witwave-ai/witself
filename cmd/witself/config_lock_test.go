package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigLockRouteCommands(t *testing.T) {
	for _, tc := range []struct {
		verb, name string
		code       int
	}{
		{"show", "local-test", 0},
		{"clear", "missing", 1},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			p, _ := routeCLIConfig(t)
			_, _, code := capturePlanCLI(t, func() int {
				return accountCmd([]string{"route", tc.verb, tc.name})
			})
			if code != tc.code {
				t.Fatalf("route %s returned %d, want %d", tc.verb, code, tc.code)
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(p), "config.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("route %s created config.lock", tc.verb)
			}
		})
	}
}
