package main

import (
	"context"
	"database/sql"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/internal/testenv"
)

const standaloneRestartSelection = "WITSELF_TEST_STANDALONE_RESTART"

type standaloneRestartFixture struct {
	root, spool, dsn, service, cli, credential, narrowed string
	identity                                             client.SelfIdentity
}

type standaloneGeneration struct {
	process *standaloneProcess
	api     string
}

func TestStandaloneDataProcessRestart(t *testing.T) {
	if os.Getenv(standaloneRestartSelection) != "1" {
		t.Skip("NOT RUN TestStandaloneDataProcessRestart: dedicated Linux owner selection absent")
	}
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN TestStandaloneDataProcessRestart: dedicated owner proof requires Linux")
	}

	base := standaloneRestartDatabase(t)
	service, cli := standaloneRestartBinaries(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	f := newStandaloneRestartFixture(ctx, t, base, service, cli)
	first := f.start(ctx, t)
	transcript, facts := f.writeTranscriptFacts(ctx, t, first.api)
	memories := f.writeMemories(ctx, t, first.api, transcript)

	state, err := first.process.stop(true)
	if err != nil || state == nil || !state.Success() || state.Pid() != first.process.process.Pid {
		t.Fatal("first server has no acknowledged clean exit")
	}
	second := f.start(ctx, t)
	if second.process.process.Pid == state.Pid() {
		t.Fatal("restart has no distinct process generation")
	}
	var transcriptFactVerified, memoryDeleteVerified, narrowedVisibilityVerified bool
	t.Run("transcript-fact", func(t *testing.T) {
		f.verifyTranscriptFacts(ctx, t, second.api, transcript, facts)
		transcriptFactVerified = true
	})
	t.Run("memory-delete", func(t *testing.T) {
		f.verifyMemories(ctx, t, second.api, memories)
		memoryDeleteVerified = true
	})
	t.Run("narrowed-visibility", func(t *testing.T) {
		self, err := client.GetSelf(ctx, second.api, f.narrowed, client.SelfOptions{})
		if err != nil || self.Identity != f.identity {
			t.Fatal("narrow credential lost its admitted identity")
		}
		if _, err := client.GetTranscript(ctx, second.api, f.narrowed, transcript.TranscriptID); !errors.Is(err, client.ErrForbidden) {
			t.Fatal("narrow credential reached committed transcript content")
		}
		if _, err := client.GetFact(ctx, second.api, f.narrowed, "self", standaloneFactPredicate); !errors.Is(err, client.ErrForbidden) {
			t.Fatal("narrow credential reached committed fact content")
		}
		narrowedVisibilityVerified = true
	})
	state, err = second.process.stop(true)
	if err != nil || state == nil || !state.Success() || state.Pid() != second.process.process.Pid {
		t.Fatal("second server has no acknowledged clean exit")
	}
	if !transcriptFactVerified {
		t.Error("required restart verification did not complete: transcript-fact")
	}
	if !memoryDeleteVerified {
		t.Error("required restart verification did not complete: memory-delete")
	}
	if !narrowedVisibilityVerified {
		t.Error("required restart verification did not complete: narrowed-visibility")
	}
	if t.Failed() {
		return
	}
	f.verifyStoreCounts(ctx, t)
	t.Log("restart owner receipt: two authenticated generations, two acknowledged exits, transcript/fact/memory continuity and store counts")
}

var standaloneDatabaseName = regexp.MustCompile(`^/codex_[a-z0-9_]+$`)

func standaloneRestartDatabase(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("WITSELF_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("owner store prerequisite missing: explicit test database input")
	}
	target, err := url.Parse(raw)
	if err != nil || target.Scheme != "postgres" || target.Host != "127.0.0.1:5599" ||
		target.User == nil || target.User.Username() != "postgres" || !standaloneDatabaseName.MatchString(target.EscapedPath()) ||
		target.Fragment != "" || target.Opaque != "" || target.ForceQuery || target.RawQuery != "" {
		t.Fatal("owner store prerequisite missing: dedicated named IPv4 lane database required")
	}
	if _, supplied := target.User.Password(); !supplied {
		t.Fatal("owner store prerequisite missing: explicit synthetic database authentication")
	}
	for _, variable := range []string{"PGHOST", "PGHOSTADDR", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGSERVICE", "PGSERVICEFILE", "PGOPTIONS"} {
		if _, set := os.LookupEnv(variable); set {
			t.Fatal("owner store prerequisite missing: ambient PostgreSQL overrides must be absent")
		}
	}
	target.RawQuery = "sslmode=disable&connect_timeout=5"
	return target.String()
}

func standaloneRestartBinaries(t *testing.T) (string, string) {
	t.Helper()
	dir := os.Getenv("WITSELF_TEST_STANDALONE_RESTART_BIN_DIR")
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		t.Fatal("owner executable prerequisite missing: absolute prepared directory")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		t.Fatal("owner executable prerequisite missing: resolve prepared directory without symlinks")
	}
	paths := [2]string{}
	revision := ""
	for i, name := range []string{"witself-server", "witself"} {
		path := filepath.Join(dir, name)
		file, err := os.Lstat(path)
		if err != nil || !file.Mode().IsRegular() || file.Mode().Perm()&0o100 == 0 || file.Mode().Perm()&0o022 != 0 {
			t.Fatal("owner executable prerequisite missing: regular protected executable")
		}
		info, err := buildinfo.ReadFile(path)
		if err != nil || info.Path != "github.com/witwave-ai/witself/cmd/"+name {
			t.Fatal("owner executable prerequisite missing: expected Go command provenance")
		}
		settings := map[string]string{}
		for _, setting := range info.Settings {
			settings[setting.Key] = setting.Value
		}
		built := settings["vcs.revision"]
		if built == "" || settings["vcs.modified"] != "false" || settings["GOOS"] != "linux" ||
			settings["GOARCH"] != runtime.GOARCH || (revision != "" && built != revision) {
			t.Fatal("owner executable prerequisite missing: same clean native build revision")
		}
		paths[i], revision = path, built
	}
	return paths[0], paths[1]
}

type standaloneSchemaReporter struct{ *testing.T }

func (r standaloneSchemaReporter) Errorf(string, ...any) {
	r.Error("owner store fixture cleanup failed")
}

func newStandaloneRestartFixture(ctx context.Context, t *testing.T, base, service, cli string) standaloneRestartFixture {
	t.Helper()
	schema := testenv.NewPostgresSchema(standaloneSchemaReporter{t}, base)
	f := standaloneRestartFixture{root: t.TempDir(), dsn: schema.DSN(), service: service, cli: cli}
	f.spool = standaloneMust[string](t, "create private local spool")(os.MkdirTemp(f.root, "spool-"))
	st := standaloneMust[*store.Store](t, "open scoped owner store")(store.Open(ctx, f.dsn))
	defer st.Close()
	if st.MigrateContext(ctx) != nil {
		t.Fatal("prepare synthetic core schema")
	}
	account := standaloneMust[string](t, "admit synthetic account")(st.EnsureDefaultAccount(ctx))
	operator := standaloneMust[string](t, "admit synthetic operator")(st.EnsureRootOperator(ctx, account))
	realm := standaloneMust[store.Realm](t, "admit synthetic realm")(st.CreateRealm(ctx, account, "restart-fixture"))
	agent := standaloneMust[store.Agent](t, "admit synthetic agent")(st.CreateAgent(ctx, account, realm.ID, "restart-agent"))
	f.identity = client.SelfIdentity{
		AccountID: account, RealmID: realm.ID, RealmName: realm.Name, AgentID: agent.ID, AgentName: agent.Name,
	}
	credential, _, _, err := st.CreateAgentToken(ctx, account, operator, agent.ID)
	if err != nil || credential == "" {
		t.Fatal("admit full synthetic credential")
	}
	narrow, _, _, _, err := st.CreateCuratorToken(ctx, account, operator, agent.ID, store.AccessProfileCuratorPreview, "restart-preview", time.Hour)
	if err != nil || narrow == "" || narrow == credential {
		t.Fatal("admit distinct narrow synthetic credential")
	}
	f.credential, f.narrowed = credential, narrow
	return f
}

func (f standaloneRestartFixture) start(parent context.Context, t *testing.T) standaloneGeneration {
	t.Helper()
	cmd := exec.Command(f.service, "serve")
	cmd.Dir = f.root
	cmd.Env = append(standaloneChildEnv(f.root),
		"WITSELF_RUNTIME=local", "WITSELF_LOCAL_ACCOUNT_ID="+f.identity.AccountID, "WITSELF_LOCAL_SPOOL_DIR="+f.spool,
		"WITSELF_DATABASE_URL="+f.dsn, "WITSELF_FACT_DELETION_ENABLED=1",
		"WITSELF_API_ADDR=127.0.0.1:0", "WITSELF_HEALTH_ADDR=127.0.0.1:0", "WITSELF_METRICS_ADDR=127.0.0.1:0")
	var diagnostic standaloneRestartDiagnostic
	p := startStandaloneProcess(t, cmd, func(line string) string {
		if strings.HasPrefix(line, "witself-server: api listening on ") || strings.HasPrefix(line, "witself-server: health listening on ") {
			return line
		}
		diagnostic.observeLine(line)
		return ""
	})
	gen := standaloneGeneration{process: p}
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	var stage string
	_, err := p.awaitStartup(ctx, func(ctx context.Context, lines <-chan string) error {
		addresses := map[string]string{}
		for i := range 2 {
			line, err := standalonePublication(ctx, lines)
			if err != nil {
				publication := "first listener publication"
				if i == 1 {
					publication = "second listener publication"
				}
				switch {
				case errors.Is(err, errStandaloneNoPublication):
					diagnostic.observeClosure(p, time.Now())
					stage = publication + " closed"
				case errors.Is(err, context.DeadlineExceeded):
					stage = publication + " deadline exceeded"
				case errors.Is(err, context.Canceled):
					stage = publication + " canceled"
				}
				return err
			}
			kind, address, _ := strings.Cut(strings.TrimPrefix(line, "witself-server: "), " listening on ")
			host, port, err := net.SplitHostPort(address)
			if err != nil || host != "127.0.0.1" || port == "0" {
				stage = "malformed listener publication"
				return errors.New("invalid child listener publication")
			}
			if addresses[kind] != "" {
				stage = "duplicate listener publication"
				return errors.New("invalid child listener publication")
			}
			addresses[kind] = "http://" + address
		}
		if addresses["api"] == addresses["health"] || addresses["api"] == "" || addresses["health"] == "" {
			stage = "incomplete or conflicting listener pair"
			return errors.New("incomplete child listener publication")
		}
		if readinessStage, err := standaloneReady(ctx, p, addresses["health"]); err != nil {
			stage = readinessStage
			return err
		}
		self, err := client.GetSelf(ctx, addresses["api"], f.credential, client.SelfOptions{})
		if err != nil {
			stage = "self request failed"
			return errors.New("ready child did not authenticate the admitted identity")
		}
		if self.Identity != f.identity {
			stage = "self identity mismatch"
			return errors.New("ready child did not authenticate the admitted identity")
		}
		select {
		case <-p.done:
			stage = "child exited before generation acknowledgement"
			return errors.New("authenticated child exited before generation acknowledgement")
		default:
			gen.api = addresses["api"]
			return nil
		}
	})
	if err != nil {
		if stage == "" {
			stage = "unknown startup stage"
		}
		t.Fatal("no authenticated readiness publication from the owned process: " + stage + diagnostic.suffix(p.naturalExit))
	}
	return gen
}

func standaloneReady(ctx context.Context, p *standaloneProcess, health string) (string, error) {
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	probe := &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, health+"/readyz", nil)
	if err != nil {
		return "readiness request construction failed", err
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if res, err := probe.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return "", nil
			}
		}
		select {
		case <-ctx.Done():
			err := ctx.Err()
			switch err {
			case context.DeadlineExceeded:
				return "readiness deadline exceeded", err
			case context.Canceled:
				return "readiness canceled", err
			default:
				return "", err
			}
		case <-p.done:
			return "child exited during readiness", errors.New("child exited during readiness")
		case <-tick.C:
		}
	}
}

// The credential is supplied through an anonymous pipe. The CLI opens the
// inherited descriptor through its explicit input flag and has no ambient home.
func (f standaloneRestartFixture) cliAppend(ctx context.Context, t *testing.T, api, transcriptID string) client.TranscriptEntry {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.cli, "transcript", "append", "--endpoint", api,
		"--token-file", "/dev/stdin", "--json", "--external-id", "restart-entry",
		"--role", "user", "--body", "Synthetic restart transcript", transcriptID)
	cmd.Env, cmd.Dir, cmd.Stdin = standaloneChildEnv(f.root), f.root, strings.NewReader(f.credential)
	cmd.WaitDelay = standaloneExitBudget
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("CLI did not acknowledge transcript append")
	}
	var result struct {
		Entry client.TranscriptEntry `json:"entry"`
	}
	if json.Unmarshal(out, &result) != nil {
		t.Fatal("decode CLI transcript append acknowledgement")
	}
	return result.Entry
}

const standaloneFactPredicate = "preferences/restart-fixture"

type standaloneFactBaseline struct {
	first, corrected client.Fact
	deletion         client.DeleteFactInput
	receipt          *client.FactDeletionReceipt
}

func (f standaloneRestartFixture) writeTranscriptFacts(ctx context.Context, t *testing.T, api string) (client.TranscriptEntry, standaloneFactBaseline) {
	t.Helper()
	tr := standaloneMust[client.Transcript](t, "create transcript")(client.CreateTranscript(ctx, api, f.credential, client.CreateTranscriptInput{ExternalID: "restart-transcript"}))
	entry := f.cliAppend(ctx, t, api, tr.ID)
	if entry.ID == "" || entry.TranscriptID != tr.ID || entry.Sequence != 1 || entry.RecordedByAgentID != f.identity.AgentID {
		t.Fatal("first transcript append has no committed identity")
	}
	write := func(predicate, key, value string) client.Fact {
		return *standaloneMust[*client.Fact](t, "write synthetic fact")(client.SetFact(ctx, api, f.credential, client.SetFactInput{
			Predicate: predicate, ValueType: "string", Value: []byte(value), IdempotencyKey: key,
		}))
	}
	first := write(standaloneFactPredicate, "restart-fact-first", `"cerulean"`)
	corrected := write(standaloneFactPredicate, "restart-fact-corrected", `"magenta"`)
	if first.ID == "" || corrected.ID != first.ID || first.ResolvedAssertionID == corrected.ResolvedAssertionID || corrected.ResolvedAssertionID == "" {
		t.Fatal("fact correction did not advance the same fact")
	}
	deleted := write("preferences/restart-scrub", "restart-fact-scrub", `"amber"`)
	preview := standaloneMust[*client.FactDeletionReceipt](t, "preview fact deletion")(client.PreviewDeleteFact(ctx, api, f.credential, deleted.ID))
	request := client.DeleteFactInput{FactID: deleted.ID, ExpectedResolvedAssertionID: preview.ResolvedAssertionID,
		ExpectedCandidateRevision: preview.CandidateRevision, IdempotencyKey: "restart-delete-fact"}
	receipt := standaloneMust[*client.FactDeletionReceipt](t, "apply fact deletion")(client.DeleteFact(ctx, api, f.credential, request))
	if !receipt.Applied || receipt.Replayed || receipt.ReceiptID == "" || receipt.FactID != deleted.ID ||
		receipt.AssertionCount != 1 || receipt.DeletedAt == nil {
		t.Fatal("initial fact deletion receipt is incomplete")
	}
	return entry, standaloneFactBaseline{first: first, corrected: corrected, deletion: request, receipt: receipt}
}

func (f standaloneRestartFixture) verifyTranscriptFacts(ctx context.Context, t *testing.T, api string, entry client.TranscriptEntry, facts standaloneFactBaseline) {
	t.Helper()
	detail, err := client.GetTranscript(ctx, api, f.credential, entry.TranscriptID)
	if err != nil || detail.Transcript.OwnerAgentID != f.identity.AgentID || detail.Transcript.AccountID != f.identity.AccountID ||
		detail.Transcript.RealmID != f.identity.RealmID || len(detail.Entries) != 1 || !reflect.DeepEqual(detail.Entries[0], entry) {
		t.Fatal("reopened transcript lost its committed entry or identity")
	}
	if replay := f.cliAppend(ctx, t, api, entry.TranscriptID); !reflect.DeepEqual(replay, entry) {
		t.Fatal("transcript append replay did not return the committed entry")
	}
	fact := standaloneMust[*client.Fact](t, "read corrected fact")(client.GetFact(ctx, api, f.credential, "self", standaloneFactPredicate))
	if fact.ID != facts.corrected.ID || fact.ResolvedAssertionID != facts.corrected.ResolvedAssertionID || string(fact.Value) != `"magenta"` {
		t.Fatal("reopened fact lost its corrected assertion")
	}
	history := standaloneMust[client.FactHistoryPage](t, "read fact history")(client.GetFactHistoryPage(ctx, api, f.credential, fact.ID))
	if len(history.Assertions) != 2 || history.Truncated || history.Assertions[0].ID != facts.corrected.ResolvedAssertionID ||
		history.Assertions[0].SupersedesID != facts.first.ResolvedAssertionID || history.Assertions[1].ID != facts.first.ResolvedAssertionID ||
		string(history.Assertions[0].Value) != `"magenta"` || string(history.Assertions[1].Value) != `"cerulean"` {
		t.Fatal("reopened fact lost ordered correction history")
	}
	replayed := standaloneMust[*client.FactDeletionReceipt](t, "replay fact deletion")(client.DeleteFact(ctx, api, f.credential, facts.deletion))
	want := *facts.receipt
	want.Replayed = true
	if !reflect.DeepEqual(*replayed, want) {
		t.Fatal("reopened fact deletion did not exactly replay the committed receipt")
	}
}

type standaloneMemoryBaseline struct {
	live     client.Memory
	deletion client.DeleteMemoryInput
	receipt  *client.MemoryDeletionReceipt
}

func (f standaloneRestartFixture) writeMemories(ctx context.Context, t *testing.T, api string, entry client.TranscriptEntry) standaloneMemoryBaseline {
	t.Helper()
	capture := func(content, key string) client.Memory {
		result := standaloneMust[*client.MemoryMutationResult](t, "capture synthetic memory")(client.CaptureMemory(ctx, api, f.credential, client.CaptureMemoryInput{
			Content: content, Kind: "lesson", Tags: []string{"restart-fixture"}, CaptureReason: "explicit", IdempotencyKey: key,
			Evidence: []client.MemoryEvidenceInput{{State: "resolved", Type: "conversation", Role: "supports",
				TranscriptID: entry.TranscriptID, EntryFromSequence: &entry.Sequence, EntryUntilSequence: &entry.Sequence}},
		}))
		if result.Memory.ID == "" || result.Memory.Content != content || result.Memory.Version != 1 || len(result.Memory.Evidence) != 1 {
			t.Fatal("memory capture did not acknowledge its content and evidence")
		}
		return result.Memory
	}
	live := capture("Synthetic zircon memory", "restart-live-memory")
	deleted := capture("Synthetic quartz memory", "restart-scrub-memory")
	preview := standaloneMust[*client.MemoryDeletionReceipt](t, "preview memory deletion")(client.PreviewDeleteMemory(ctx, api, f.credential, deleted.ID))
	request := client.DeleteMemoryInput{MemoryID: deleted.ID, ExpectedVersion: preview.PriorVersion, ScrubSetRevision: preview.ScrubSetRevision,
		IdempotencyKey: "restart-delete-memory", DirectUserAuthorized: true}
	stale := request
	stale.ExpectedVersion++
	stale.IdempotencyKey = "restart-stale-memory-fence"
	_, err := client.DeleteMemory(ctx, api, f.credential, stale)
	standaloneMemoryRefused(t, err, "memory changed since deletion preview", "changed memory fence did not refuse")
	receipt := standaloneMust[*client.MemoryDeletionReceipt](t, "apply memory deletion")(client.DeleteMemory(ctx, api, f.credential, request))
	if !receipt.Applied || receipt.Replayed || receipt.ReceiptID == "" || receipt.MemoryID != deleted.ID ||
		receipt.VersionCount != 1 || receipt.EvidenceCount != 1 || receipt.DeletedAt == nil {
		t.Fatal("initial memory deletion receipt is incomplete")
	}
	return standaloneMemoryBaseline{live: live, deletion: request, receipt: receipt}
}

func (f standaloneRestartFixture) verifyMemories(ctx context.Context, t *testing.T, api string, mem standaloneMemoryBaseline) {
	t.Helper()
	live := standaloneMust[*client.Memory](t, "read committed memory")(client.GetMemory(ctx, api, f.credential, mem.live.ID))
	if live.Version != mem.live.Version || live.Content != mem.live.Content || live.Owner.AgentID != f.identity.AgentID ||
		!reflect.DeepEqual(live.Evidence, mem.live.Evidence) {
		t.Fatal("reopened memory lost committed content or evidence")
	}
	recall := standaloneMust[*client.MemoryRecallPage](t, "recall committed memory")(client.RecallMemories(ctx, api, f.credential, client.MemoryRecallInput{Tags: []string{"restart-fixture"}}))
	if len(recall.Hits) != 1 || recall.Hits[0].Memory.ID != live.ID || recall.Hits[0].Memory.Content != live.Content {
		t.Fatal("reopened recall did not return exactly the surviving memory")
	}
	replayed := standaloneMust[*client.MemoryDeletionReceipt](t, "replay memory deletion")(client.DeleteMemory(ctx, api, f.credential, mem.deletion))
	want := *mem.receipt
	want.Replayed = true
	if !reflect.DeepEqual(*replayed, want) {
		t.Fatal("reopened memory deletion did not exactly replay the committed receipt")
	}
	changed := mem.deletion
	changed.MemoryID = live.ID
	_, err := client.DeleteMemory(ctx, api, f.credential, changed)
	standaloneMemoryRefused(t, err, "idempotency key was reused for a different memory deletion", "changed memory request did not refuse")
}

func standaloneMemoryRefused(t *testing.T, err error, message, failure string) {
	t.Helper()
	var apiErr *client.APIError
	if !errors.Is(err, client.ErrConflict) || !errors.As(err, &apiErr) || apiErr.Message != message {
		t.Fatal(failure)
	}
}

func (f standaloneRestartFixture) verifyStoreCounts(ctx context.Context, t *testing.T) {
	t.Helper()
	db := standaloneMust[*sql.DB](t, "open scoped store observer")(sql.Open("pgx", f.dsn))
	defer func() { _ = db.Close() }()
	var entries, assertions, versions, evidence int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM transcript_entries),
		(SELECT count(*) FROM fact_assertions), (SELECT count(*) FROM memory_versions),
		(SELECT count(*) FROM memory_evidence)`).Scan(&entries, &assertions, &versions, &evidence); err != nil ||
		entries != 1 || assertions != 2 || versions != 1 || evidence != 1 {
		t.Fatal("scoped store counts differ after both server exits")
	}
}

func standaloneMust[T any](t *testing.T, step string) func(T, error) T {
	t.Helper()
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(step)
		}
		return value
	}
}
