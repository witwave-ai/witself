package trust_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/trust/testdata/platformpaths"
)

// platformPathTimeout bounds one external verifier run for one case.
const platformPathTimeout = 3 * time.Minute

// Document mode of the sourced installer's own strict parser, the call the
// installer makes once a signature verifies, at the fixed clock, tag and
// target. Success prints nothing; a refusal prints one closed reason.
const platformPathBash = `WS_BOOTSTRAP_LIBRARY=1 source "$1" || exit 90
WS_CS_NOW=$4; WS_CS_TAG=$5; WS_CS_OS=$6; WS_CS_ARCH=$7
ws_cs_json "$2" document "$3" component_set
`

// The installer's real verifier entry and reason extraction, after the frozen
// delegation setup. Exit 0 prints accepted and exit 3 prints the closed
// refusal; a setup refusal or any other failure is never an outcome.
const platformPathPowerShell = `param(
    [Parameter(Mandatory)][string]$Installer,
    [Parameter(Mandatory)][string]$Root,
    [Parameter(Mandatory)][string]$SetupDocument,
    [Parameter(Mandatory)][string]$SetupEnvelope,
    [Parameter(Mandatory)][string]$Document,
    [Parameter(Mandatory)][string]$Envelope,
    [Parameter(Mandatory)][string]$Now,
    [Parameter(Mandatory)][string]$Tag,
    [Parameter(Mandatory)][string]$TargetOS,
    [Parameter(Mandatory)][string]$TargetArch
)
Set-StrictMode -Version 2.0
$ErrorActionPreference = 'Stop'
. $Installer -VerifierOnly
Initialize-WSComponentVerifier
$roots = [string[]]@($Root)
$verifier = New-Object WSB2Verifier -ArgumentList (,$roots)
$clock = [DateTime]::Parse($Now).ToUniversalTime()
try {
    $null = $verifier.Verify($SetupDocument, $SetupEnvelope, 'delegation', $clock, $true, '', '', '', $false)
} catch {
    [Console]::Error.WriteLine("setup refused: $(Get-WSComponentRefusal $_)")
    exit 4
}
$reason = 'accepted'
try {
    $null = $verifier.Verify($Document, $Envelope, 'component_set', $clock, $true, $Tag, $TargetOS, $TargetArch, $false)
} catch { $reason = Get-WSComponentRefusal $_ }
[Console]::Out.WriteLine($reason)
if ($reason -ceq 'accepted') { exit 0 }
exit 3
`

var platformPathCaseNames = []string{
	"Base", "Siblings", "Neighbor", "TwoPlatforms",
	"PrivateParent", "PrivateChild", "AppParent", "AppChild", "Separated", "Collision", "Within",
}

type platformPathCase struct {
	platformpaths.Case
	Envelope []byte
}

// TestPlatformInventoryPaths sends identical shared document bytes through the
// Go parser, the sourced shell installer and the PowerShell installer. Each
// interpreter is a direct child, so an absent one stays visible, and it skips
// before starting any case.
func TestPlatformInventoryPaths(t *testing.T) {
	fixture := platformPathFixture(t)
	cases := platformPathCases(t, fixture)
	t.Run("Go", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.Name, func(t *testing.T) {
				_, err := trust.ParseComponentSet(c.Document)
				got := platformpaths.Accepted
				if err != nil {
					var reason trust.Reason
					if !errors.As(err, &reason) {
						t.Fatal("ParseComponentSet returned an unclassified error")
					}
					got = string(reason)
				}
				if got != c.Want {
					t.Fatalf("ParseComponentSet got %s, want %s", got, c.Want)
				}
				// The same bytes authenticate through the frozen setup chain, so
				// a refusal is the document's and never the setup's or signature's.
				if o := acceptPlatformPathCase(t, fixture, c); o.Accepted != (c.Want == platformpaths.Accepted) || string(o.Reason) != c.Want {
					t.Fatalf("authenticated acceptance got accepted=%t reason=%s, want %s", o.Accepted, o.Reason, c.Want)
				}
			})
		}
	})
	t.Run("Bash", func(t *testing.T) {
		requirePlatformPathInterpreter(t, "bash")
		installer := platformPathRepositoryFile(t, "install.sh")
		for _, c := range cases {
			t.Run(c.Name, func(t *testing.T) {
				dir := t.TempDir()
				document := writePlatformPathFile(t, dir, "component-set.json", c.Document)
				output := filepath.Join(dir, "verified")
				if err := os.Mkdir(output, 0o700); err != nil {
					t.Fatal(err)
				}
				status, stdout, stderr := runPlatformPathVerifier(t, dir, nil, "bash", "-c", platformPathBash, "platform-paths",
					filepath.ToSlash(installer), filepath.ToSlash(document), filepath.ToSlash(output),
					platformpaths.Now, platformpaths.Tag, platformpaths.OS, platformpaths.Arch)
				wantStatus, wantOutput := 0, ""
				if c.Want != platformpaths.Accepted {
					wantStatus, wantOutput = 1, c.Want+"\n"
				}
				if status != wantStatus || stdout != wantOutput {
					t.Fatalf("shell installer got status=%d output=%q, want status=%d output=%q; stderr: %s", status, redactPlatformPathOutput(stdout), wantStatus, wantOutput, stderr)
				}
			})
		}
	})
	t.Run("PowerShell", func(t *testing.T) {
		requirePlatformPathInterpreter(t, "pwsh")
		installer := platformPathRepositoryFile(t, "install.ps1")
		root := platformPathRepositoryFile(t, filepath.Join("internal", "localcell", "trust", "testdata", "keys", "TEST-ONLY-"+fixture.Roots[0]+".public.pem"))
		setupDocument := platformPathRepositoryFile(t, filepath.Join("internal", "localcell", "trust", "testdata", "vectors", fixture.Setup[0].Document))
		setupEnvelope := platformPathRepositoryFile(t, filepath.Join("internal", "localcell", "trust", "testdata", "vectors", fixture.Setup[0].Envelope))
		for _, c := range cases {
			t.Run(c.Name, func(t *testing.T) {
				dir := t.TempDir()
				script := writePlatformPathFile(t, dir, "verify.ps1", []byte(platformPathPowerShell))
				document := writePlatformPathFile(t, dir, "component-set.json", c.Document)
				envelope := writePlatformPathFile(t, dir, "component-set.json.sig.json", c.Envelope)
				state := filepath.Join(dir, "state")
				for _, sub := range []string{"", "cache", "data", "config"} {
					if err := os.MkdirAll(filepath.Join(state, sub), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				// Keep PowerShell's own caches below this case and off the network.
				env := []string{
					"HOME=" + state,
					"XDG_CACHE_HOME=" + filepath.Join(state, "cache"),
					"XDG_DATA_HOME=" + filepath.Join(state, "data"),
					"XDG_CONFIG_HOME=" + filepath.Join(state, "config"),
					"PSModuleAnalysisCachePath=" + filepath.Join(state, "cache", "ModuleAnalysisCache"),
					"POWERSHELL_TELEMETRY_OPTOUT=1",
					"POWERSHELL_UPDATECHECK=Off",
				}
				status, stdout, stderr := runPlatformPathVerifier(t, dir, env, "pwsh", "-NoLogo", "-NoProfile", "-NonInteractive", "-File", script,
					"-Installer", installer, "-Root", root, "-SetupDocument", setupDocument, "-SetupEnvelope", setupEnvelope,
					"-Document", document, "-Envelope", envelope, "-Now", platformpaths.Now, "-Tag", platformpaths.Tag,
					"-TargetOS", platformpaths.OS, "-TargetArch", platformpaths.Arch)
				wantStatus := 0
				if c.Want != platformpaths.Accepted {
					wantStatus = 3
				}
				got := strings.TrimSuffix(strings.TrimSuffix(stdout, "\n"), "\r")
				if status != wantStatus || got != c.Want {
					t.Fatalf("PowerShell installer got status=%d output=%q, want status=%d output=%q; stderr: %s", status, redactPlatformPathOutput(stdout), wantStatus, c.Want, stderr)
				}
			})
		}
	})
}

// platformPathFixture is the frozen positive-base case. Its TEST-ONLY root,
// release signer and delegation setup authenticate every shared document.
func platformPathFixture(t *testing.T) vectorCase {
	t.Helper()
	for _, c := range frozenIndex(t).Cases {
		if c.Name != "positive-base" {
			continue
		}
		if c.Kind != "component_set" || !c.Positive || len(c.Roots) != 1 || len(c.Signers) != 1 || len(c.Setup) != 1 || c.Setup[0].Kind != "delegation" {
			t.Fatal("positive-base fixture no longer has one root, one signer and one delegation setup")
		}
		return c
	}
	t.Fatal("positive-base fixture is missing")
	return vectorCase{}
}

func platformPathCases(t *testing.T, fixture vectorCase) []platformPathCase {
	t.Helper()
	var arm64 []byte
	for _, c := range frozenIndex(t).Cases {
		if c.Name == "positive-arm64" {
			arm64 = vectorBytes(t, c.Document)
		}
	}
	if arm64 == nil {
		t.Fatal("positive-arm64 fixture is missing")
	}
	base := vectorBytes(t, fixture.Document)
	cases, err := platformpaths.Cases(base, arm64)
	if err != nil {
		t.Fatalf("shared documents: %v", err)
	}
	again, err := platformpaths.Cases(base, arm64)
	if err != nil || len(cases) != len(platformPathCaseNames) || len(again) != len(cases) {
		t.Fatal("shared documents do not form the fixed case list")
	}
	key := fixturePrivate(t, fixture.Signers[0])
	signed := make([]platformPathCase, 0, len(cases))
	for i, c := range cases {
		if c.Name != platformPathCaseNames[i] || again[i].Name != c.Name || !bytes.Equal(again[i].Document, c.Document) {
			t.Fatalf("shared document %d is not the fixed deterministic case %s", i, platformPathCaseNames[i])
		}
		envelope, err := trust.SignDocument(c.Document, fixture.Kind, key)
		if err != nil {
			t.Fatalf("%s: TEST-ONLY envelope failed", c.Name)
		}
		signed = append(signed, platformPathCase{Case: c, Envelope: envelope})
	}
	if !bytes.Equal(signed[0].Document, base) || !bytes.Equal(signed[0].Envelope, vectorBytes(t, fixture.Envelope)) {
		t.Fatal("Base differs from the frozen positive-base document or envelope")
	}
	t.Logf("shared documents: %d deterministic cases; Base equals the frozen document and envelope", len(signed))
	return signed
}

func acceptPlatformPathCase(t *testing.T, fixture vectorCase, c platformPathCase) trust.Outcome {
	t.Helper()
	now, err := time.Parse(time.RFC3339, platformpaths.Now)
	if err != nil {
		t.Fatal("fixture clock is invalid")
	}
	opts := trust.Options{Clock: trust.Clock{Now: now, Trusted: true}, State: trust.NewMemoryState(),
		ExpectedTag: platformpaths.Tag, OS: platformpaths.OS, Arch: platformpaths.Arch}
	for _, name := range fixture.Roots {
		opts.Roots = append(opts.Roots, fixturePublic(t, name))
	}
	v := trust.NewVerifier(opts)
	for _, s := range fixture.Setup {
		if o := applyVector(v, s.Kind, vectorBytes(t, s.Document), vectorBytes(t, s.Envelope)); !o.Accepted {
			t.Fatalf("setup refused: %s", o.Reason)
		}
	}
	return trust.NewVerifier(opts).AcceptForAcquisition(c.Document, c.Envelope)
}

func requirePlatformPathInterpreter(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		if os.Getenv("WITSELF_TEST_REQUIRE_BOOTSTRAP_PARITY") == "1" {
			t.Fatalf("NOT_RUN %s_unavailable (bootstrap parity required)", name)
		}
		t.Skipf("NOT_RUN %s_unavailable", name)
	}
}

func platformPathRepositoryFile(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s is not a regular repository file", filepath.ToSlash(name))
	}
	return path
}

// writePlatformPathFile writes below the case directory and proves the
// subprocess reads exactly the bytes the other routes receive.
func writePlatformPathFile(t *testing.T, dir, name string, content []byte) string {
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

// runPlatformPathVerifier runs one bounded verifier process whose temporary
// files stay below the case directory, and returns its direct exit status.
func runPlatformPathVerifier(t *testing.T, dir string, env []string, name string, args ...string) (int, string, string) {
	t.Helper()
	spill := filepath.Join(dir, "spill")
	if err := os.Mkdir(spill, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), platformPathTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(),
		"TMPDIR="+spill, "TMP="+spill, "TEMP="+spill,
		"WITSELF_HOME="+filepath.Join(spill, "witself"), "DSH_HOME="+filepath.Join(spill, "dsh")), env...)
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%s verifier timed out after %s", name, platformPathTimeout)
	}
	status := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("%s verifier did not run: %v", name, err)
		}
		status = exit.ExitCode()
	}
	return status, stdout.String(), redactPlatformPathOutput(stderr.String())
}

// Diagnostics never carry key identifiers, digests or signature material.
func redactPlatformPathOutput(s string) string {
	s = regexp.MustCompile(`(?i)[0-9a-f]{40,}`).ReplaceAllString(s, "[redacted]")
	return regexp.MustCompile(`[A-Za-z0-9+/=]{64,}`).ReplaceAllString(s, "[redacted]")
}
