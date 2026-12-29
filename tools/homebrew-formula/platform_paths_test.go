package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/trust/testdata/platformpaths"
	homebrewtemplate "github.com/witwave-ai/witself/packaging/homebrew"
)

// rubyPlatformPathTimeout bounds one rendered verifier run for one case.
const rubyPlatformPathTimeout = 2 * time.Minute

var rubyPlatformPathCaseNames = []string{
	"Base", "Siblings", "Neighbor", "TwoPlatforms",
	"PrivateParent", "PrivateChild", "AppParent", "AppChild", "Separated", "Collision", "Within",
}

// rubyPlatformPathFixture is the frozen positive-base case whose TEST-ONLY
// root, release signer and delegation setup authenticate every shared case.
type rubyPlatformPathFixture struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Document string   `json:"document"`
	Envelope string   `json:"envelope"`
	Positive bool     `json:"positive"`
	Signers  []string `json:"signers"`
	Roots    []string `json:"roots"`
	Setup    []struct {
		Kind     string `json:"kind"`
		Document string `json:"document"`
		Envelope string `json:"envelope"`
	} `json:"setup"`
}

// TestRenderedFormulaInventoryPaths runs the shared document bytes through the
// verifier class of the actual opted-in rendered formula.
func TestRenderedFormulaInventoryPaths(t *testing.T) {
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		if os.Getenv("WITSELF_TEST_REQUIRE_BOOTSTRAP_PARITY") == "1" {
			t.Fatal("NOT_RUN ruby_unavailable (bootstrap parity required)")
		}
		t.Skip("NOT_RUN ruby_unavailable")
	}
	trustData, err := filepath.Abs("../../internal/localcell/trust/testdata")
	if err != nil {
		t.Fatal(err)
	}
	vectors, keys := filepath.Join(trustData, "vectors"), filepath.Join(trustData, "keys")
	base, arm64 := rubyPlatformPathFixtures(t, vectors)
	cases, err := platformpaths.Cases(readRubyPlatformPathFile(t, vectors, base.Document), readRubyPlatformPathFile(t, vectors, arm64.Document))
	if err != nil {
		t.Fatalf("shared documents: %v", err)
	}
	if len(cases) != len(rubyPlatformPathCaseNames) {
		t.Fatal("shared documents do not form the fixed case list")
	}
	key := rubyPlatformPathReleaseKey(t, keys, base.Signers[0])
	envelopes := make([][]byte, len(cases))
	for i, c := range cases {
		if c.Name != rubyPlatformPathCaseNames[i] {
			t.Fatalf("shared document %d is not the fixed case %s", i, rubyPlatformPathCaseNames[i])
		}
		if envelopes[i], err = trust.SignDocument(c.Document, base.Kind, key); err != nil {
			t.Fatalf("%s: TEST-ONLY envelope failed", c.Name)
		}
	}
	if !bytes.Equal(cases[0].Document, readRubyPlatformPathFile(t, vectors, base.Document)) ||
		!bytes.Equal(envelopes[0], readRubyPlatformPathFile(t, vectors, base.Envelope)) {
		t.Fatal("Base differs from the frozen positive-base document or envelope")
	}
	formulaPath := renderRubyPlatformPathFormula(t)
	root := filepath.Join(keys, "TEST-ONLY-"+base.Roots[0]+".public.pem")
	setupDocument := filepath.Join(vectors, base.Setup[0].Document)
	setupEnvelope := filepath.Join(vectors, base.Setup[0].Envelope)
	for i, c := range cases {
		envelope := envelopes[i]
		t.Run(c.Name, func(t *testing.T) {
			dir := t.TempDir()
			document := writeRubyPlatformPathFile(t, dir, "component-set.json", c.Document)
			envelopePath := writeRubyPlatformPathFile(t, dir, "component-set.json.sig.json", envelope)
			spill := filepath.Join(dir, "spill")
			if err := os.Mkdir(spill, 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), rubyPlatformPathTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, ruby, "testdata/platform_paths.rb", formulaPath, root, setupDocument, setupEnvelope,
				document, envelopePath, platformpaths.Now, platformpaths.Tag, platformpaths.OS, platformpaths.Arch)
			cmd.Env = append(os.Environ(), "TMPDIR="+spill)
			cmd.WaitDelay = 10 * time.Second
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if ctx.Err() != nil {
				t.Fatalf("rendered verifier timed out after %s", rubyPlatformPathTimeout)
			}
			status := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatalf("rendered verifier did not run: %v", err)
				}
				status = exit.ExitCode()
			}
			wantStatus := 0
			if c.Want != platformpaths.Accepted {
				wantStatus = 3
			}
			if status != wantStatus || stdout.String() != c.Want+"\n" {
				t.Fatalf("rendered verifier got status=%d output=%q, want status=%d output=%q; stderr: %s",
					status, redactRubyPlatformPathOutput(stdout.String()), wantStatus, c.Want+"\n", redactRubyPlatformPathOutput(stderr.String()))
			}
		})
	}
}

func rubyPlatformPathFixtures(t *testing.T, vectors string) (base, arm64 rubyPlatformPathFixture) {
	t.Helper()
	var index struct {
		FormatVersion int                       `json:"format_version"`
		Cases         []rubyPlatformPathFixture `json:"cases"`
	}
	if err := json.Unmarshal(readRubyPlatformPathFile(t, vectors, "index.json"), &index); err != nil || index.FormatVersion != 1 {
		t.Fatal("invalid vector index")
	}
	for _, c := range index.Cases {
		switch c.Name {
		case "positive-base":
			base = c
		case "positive-arm64":
			arm64 = c
		}
	}
	if base.Kind != "component_set" || !base.Positive || len(base.Roots) != 1 || len(base.Signers) != 1 ||
		len(base.Setup) != 1 || base.Setup[0].Kind != "delegation" || arm64.Document == "" {
		t.Fatal("positive-base or positive-arm64 fixture no longer has the expected shape")
	}
	return base, arm64
}

func rubyPlatformPathReleaseKey(t *testing.T, keys, name string) *rsa.PrivateKey {
	t.Helper()
	block, rest := pem.Decode(readRubyPlatformPathFile(t, keys, "TEST-ONLY-"+name+".private.pem"))
	if block == nil || block.Type != "TEST-ONLY PRIVATE KEY" || len(rest) != 0 {
		t.Fatal("fixture PEM invalid")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal("fixture DER invalid")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		t.Fatal("fixture not RSA")
	}
	return key
}

// renderRubyPlatformPathFormula renders the actual opted-in formula exactly as
// the Ruby vector parity test does.
func renderRubyPlatformPathFormula(t *testing.T) string {
	t.Helper()
	dist := t.TempDir()
	writeFixtureArchives(t, dist, "1.2.3", "")
	candidate := products[0]
	candidate.LocalCell = true
	data, err := loadFormulaData("1.2.3", dist, candidate)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := template.New("formula").Option("missingkey=error").Parse(homebrewtemplate.FormulaTemplate)
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		t.Fatal(err)
	}
	if strings.Count(rendered.String(), `depends_on "openssl@3"`) != 1 ||
		!strings.Contains(rendered.String(), "def verify_component_set!(dir, root_pem = nil)") ||
		!strings.Contains(rendered.String(), strings.TrimSpace(homebrewtemplate.BootstrapVerifier)) {
		t.Fatal("opted-in formula missing trusted verifier dependency, private helper or verifier class")
	}
	formulaPath := filepath.Join(t.TempDir(), "witself.rb")
	if err := os.WriteFile(formulaPath, rendered.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return formulaPath
}

func readRubyPlatformPathFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("fixture %s unavailable", name)
	}
	return raw
}

// writeRubyPlatformPathFile writes below the case directory and proves the
// rendered verifier reads exactly the shared bytes.
func writeRubyPlatformPathFile(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("%s bytes differ from the shared fixture", name)
	}
	return path
}

// Diagnostics never carry key identifiers, digests or signature material.
func redactRubyPlatformPathOutput(s string) string {
	s = regexp.MustCompile(`(?i)[0-9a-f]{40,}`).ReplaceAllString(s, "[redacted]")
	return regexp.MustCompile(`[A-Za-z0-9+/=]{64,}`).ReplaceAllString(s, "[redacted]")
}
