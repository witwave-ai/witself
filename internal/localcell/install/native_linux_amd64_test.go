package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func requireRefusal(t *testing.T, got Result, err error, reason Reason, detail trust.Reason) {
	t.Helper()
	var refusal *Error
	if got != (Result{}) || !errors.As(err, &refusal) || refusal.Reason != reason || refusal.SetReason != detail {
		t.Fatalf("expected %s %s, got %v or nonempty result", reason, detail, err)
	}
}

func checkStopped(t *testing.T, cell *localcell.Cell) {
	t.Helper()
	state, err := cell.Inspect(t.Context())
	if err != nil {
		t.Fatal("cannot inspect stopped cell")
	}
	for _, p := range state.Processes {
		if p.Alive {
			t.Fatal("live process after return")
		}
	}
}

func checkBearer(t *testing.T, port int, path string, token Token) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	if err != nil || token.Reveal() == "" {
		t.Fatal("missing bearer or request")
	}
	req.Header.Set("Authorization", "Bearer "+token.Reveal())
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("local authentication call failed")
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("local authentication refused on %s (%d)", path, resp.StatusCode)
	}
}

func noLeaks(t *testing.T, root string, got Result) {
	t.Helper()
	values := []string{got.OperatorToken.Reveal(), got.AgentToken.Reveal()}
	for _, value := range values[:2] {
		sum := sha256.Sum256([]byte(value))
		values = append(values, hex.EncodeToString(sum[:]))
	}
	for _, dir := range []string{"manifest.json", "journal", "logs"} {
		if err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data := fixtureBytes(t, path)
			for _, value := range values {
				if value != "" && bytes.Contains(data, []byte(value)) {
					t.Fatal("private material in diagnostic output")
				}
			}
			return nil
		}); err != nil {
			t.Fatal("cannot inspect diagnostics")
		}
	}
}

func installJournal(t *testing.T, root string, managed bool) {
	t.Helper()
	want := strings.Fields("manifest password initdb configure postgres database")
	if managed {
		want = append(want, strings.Fields("principal_credentials principals principal_migrations principal_grants principal_verified first_owner")...)
	}
	want = append(want, "stop")
	var lines []string
	input := json.NewDecoder(bytes.NewReader(fixtureBytes(t, filepath.Join(root, "journal", "operations.jsonl"))))
	for {
		var entry struct{ Operation, Step, State string }
		err := input.Decode(&entry)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || entry.Operation != "install" {
			t.Fatal("invalid installation journal")
		}
		lines = append(lines, entry.Step+" "+entry.State)
	}
	events := []string{"operation started"}
	for _, step := range want {
		events = append(events, step+" started", step+" done")
	}
	if !slices.Equal(lines, append(events, "operation done")) {
		t.Fatal("incorrect journal order")
	}
}

func TestManagedInstall(t *testing.T) {
	if attachObserver != nil {
		runInstrumented(t)
		return
	}
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	r, set := fixture(t, pg)
	t.Run("command_in_root", func(t *testing.T) {
		req := r
		req.Root = filepath.Join(t.TempDir(), "$(echo ran >ran)")
		got, err := Install(t.Context(), req)
		if _, statErr := os.Lstat(filepath.Join(req.Root, "ran")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatal("command in directory name ran")
		}
		requireRefusal(t, got, err, RequestInvalid, "")
		if _, statErr := os.Lstat(req.Root); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatal("created a root containing a command")
		}
	})
	physical := r.Root
	alias := filepath.Join(t.TempDir(), "alias")
	if os.Symlink(filepath.Dir(physical), alias) != nil {
		t.Fatal("cannot link parent")
	}
	r.Root = filepath.Join(alias, "cell")
	got, err := Install(t.Context(), r)
	if err != nil {
		var step struct{ Step string }
		if raw, readErr := os.ReadFile(filepath.Join(physical, "journal", "operations.jsonl")); readErr == nil {
			parts := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
			_ = json.Unmarshal(parts[len(parts)-1], &step)
		}
		t.Fatalf("installation refused %v at %s", err, step.Step)
	}
	if !strings.HasPrefix(got.InstallationID, "lc_") || got.AccountID == "" || got.RealmID == "" || got.OperatorID == "" || got.AgentID == "" || got.Window.Deadline != got.Window.Admission.Add(24*time.Hour) {
		t.Fatal("incomplete result")
	}
	receipt, err := trust.ReadChannelReceipt(physical)
	sum := sha256.Sum256(fixtureBytes(t, filepath.Join(r.SetDir, "component-set.json")))
	want := trust.ComponentSetIdentity{ManifestDigest: hex.EncodeToString(sum[:]), Channel: set.Channel, Sequence: set.ReleaseSequence, Tag: set.ReleaseTag}
	if err != nil || receipt.Channel != "unmanaged" || receipt.InstallingIdentity != strconv.Itoa(os.Geteuid()) || receipt.DeclaredAt != r.Clock.Now || receipt.Revision != 1 || len(receipt.OwnedPaths) != 0 || receipt.ComponentSet == nil || *receipt.ComponentSet != want {
		t.Fatal("invalid channel receipt")
	}
	journal, err := trust.InspectHandoff(t.Context(), physical)
	if err != nil || len(journal.Generations) != 1 {
		t.Fatal("missing active generation")
	}
	var generation trust.Generation
	for name, record := range journal.Generations {
		generation, err = trust.LoadGeneration(physical, name)
		if err != nil || record.State != "activated" || record.Receipt == nil {
			t.Fatal("unverified activation")
		}
	}
	cfg, err := configuration(physical, generation)
	if err != nil || cfg.Timeout != time.Minute || len(cfg.Jobs) != 0 {
		t.Fatal("invalid mapping")
	}
	cell, err := localcell.New(cfg)
	if err != nil {
		t.Fatal("cannot open cell")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := cell.Stop(ctx); err != nil {
			t.Errorf("cannot stop the installed cell: %v", err)
		}
	})
	state, err := cell.Inspect(t.Context())
	if err != nil || state.Manifest == nil || !state.Manifest.Installed || state.Manifest.InstallationID != got.InstallationID || state.Interrupted != nil {
		t.Fatal("incomplete installation")
	}
	checkStopped(t, cell)
	installJournal(t, physical, true)
	again, err := Install(t.Context(), r)
	requireRefusal(t, again, err, AlreadyInstalled, "")
	for range 2 {
		if err := cell.Start(t.Context()); err != nil {
			t.Fatalf("cannot start installed cell: %v", err)
		}
		state, err := cell.Inspect(t.Context())
		if err != nil || state.Manifest.AccountID != got.AccountID {
			t.Fatal("start changed account")
		}
		checkBearer(t, state.Manifest.Ports.ServerAPI, "/v1/auth/whoami", got.OperatorToken)
		checkBearer(t, state.Manifest.Ports.ServerAPI, "/v1/self", got.AgentToken)
		if cell.Stop(t.Context()) != nil {
			t.Fatal("cannot stop installed cell")
		}
		checkStopped(t, cell)
	}
	noLeaks(t, physical, got)
	r.Root = physical
	ordinaryInstall(t, cfg)
	nativeProof(t, r)
}

func ordinaryInstall(t *testing.T, cfg localcell.Config) {
	t.Helper()
	cfg.Root = filepath.Join(t.TempDir(), "ordinary")
	c, err := localcell.New(cfg)
	if err != nil || c.Install(t.Context(), localcell.InstallOptions{}) != nil {
		t.Fatal("ordinary install failed")
	}
	checkStopped(t, c)
	installJournal(t, cfg.Root, false)
	var fields map[string]json.RawMessage
	if json.Unmarshal(fixtureBytes(t, filepath.Join(cfg.Root, "manifest.json")), &fields) != nil {
		t.Fatal("cannot decode ordinary manifest")
	}
	want := strings.Fields("layout_version installation_id created_at postgresql_version server_version worker_version ports database role last_verified_schema_version last_operation installed migration_wait job_restart_policy")
	if len(fields) != len(want) {
		t.Fatal("ordinary manifest field count changed")
	}
	for _, field := range want {
		if _, ok := fields[field]; !ok {
			t.Fatal("missing " + field)
		}
	}
}
