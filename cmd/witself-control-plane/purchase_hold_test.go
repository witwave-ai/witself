package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/billing/lifecycle"
)

const newPurchasesHeldEnv = "WITSELF_CP_BILLING_NEW_PURCHASES_HELD"

// setProviderlessStartupEnv is the smallest configuration with which the plan
// lifecycle starts hermetically: manual (providerless) mode, no network.
func setProviderlessStartupEnv(t *testing.T) {
	t.Helper()
	t.Setenv("WITSELF_CP_PLAN_LIFECYCLE_ENABLED", "true")
	t.Setenv("WITSELF_CP_BRIDGE_URL", "https://bridge.example.invalid")
	t.Setenv("WITSELF_CP_BRIDGE_TOKEN", "hold-fixture")
	t.Setenv("WITSELF_CP_BILLING_PROVIDER", "")
	t.Setenv("WITSELF_CP_R2_ENDPOINT", "https://example.invalid")
	t.Setenv("WITSELF_CP_R2_BUCKET", "b")
	t.Setenv("WITSELF_CP_R2_ACCESS_KEY", "k")
	t.Setenv("WITSELF_CP_R2_SECRET_KEY", "s")
}

// Absent and false keep purchases open, true holds them, and any other
// value fails startup naming the variable.
func TestNewPurchasesHeldStartupSwitch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		set   bool
		want  bool
	}{
		{name: "absent", want: false},
		{name: "false", value: "false", set: true, want: false},
		{name: "true", value: "true", set: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setProviderlessStartupEnv(t)
			t.Setenv(newPurchasesHeldEnv, tc.value)
			if !tc.set {
				if err := os.Unsetenv(newPurchasesHeldEnv); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := lifecycleConfigFromEnv(lifecycle.Config{Default: "kept"})
			if err != nil {
				t.Fatalf("%s: lifecycle configuration error = %v; want none", tc.name, err)
			}
			if cfg.NewPurchasesHeld != tc.want {
				t.Fatalf("%s: NewPurchasesHeld = %t; want %t", tc.name, cfg.NewPurchasesHeld, tc.want)
			}
			if cfg.Default != "kept" {
				t.Fatalf("%s: assembled configuration was not carried through: %+v", tc.name, cfg)
			}
			if err := setupBilling(context.Background(), http.NewServeMux()); err != nil {
				t.Fatalf("%s: startup = %v; want success", tc.name, err)
			}
		})
	}

	t.Run("maybe", func(t *testing.T) {
		setProviderlessStartupEnv(t)
		t.Setenv(newPurchasesHeldEnv, "maybe")
		if _, err := lifecycleConfigFromEnv(lifecycle.Config{}); err == nil ||
			!strings.Contains(err.Error(), newPurchasesHeldEnv) {
			t.Fatalf("lifecycle configuration error = %v; want a refusal naming %s", err, newPurchasesHeldEnv)
		}
		err := setupBilling(context.Background(), http.NewServeMux())
		if err == nil || !strings.Contains(err.Error(), newPurchasesHeldEnv) {
			t.Fatalf("startup error = %v; want a refusal naming %s", err, newPurchasesHeldEnv)
		}
	})
}
