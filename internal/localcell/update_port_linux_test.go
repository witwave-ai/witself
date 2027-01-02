//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
	"golang.org/x/sys/unix"
)

func newCommandUpdateTestFixture(t *testing.T, id string) (*Cell, *trust.InstallationHold, *UpdateHold) {
	t.Helper()
	c := newCommandUpdateTestCell(t, id)
	marker, pair := commandUpdateTestHolds(t, c)
	return c, marker, pair
}

// needManagedInstallation skips a test whose rows need a whole managed
// generation: the product refuses one on every other processor.
func needManagedInstallation(t *testing.T) {
	t.Helper()
	if runtime.GOARCH != "amd64" {
		t.Skip("a managed installation exists on Linux amd64 only")
	}
}

func newCommandUpdateTestCell(t *testing.T, id string) *Cell {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("installation records require a non-root user")
	}
	c, err := New(Config{Root: filepath.Join(testPrivateRoot(t), "cell")})
	updateHoldCheck(t, err)
	updateHoldCheck(t, trust.CreateInstallation(t.Context(), c.cfg.Root, id))
	writeUpdateStoreFixtureOwner(t, c, id)
	updateHoldCheck(t, os.Mkdir(c.path("journal"), 0o700))
	updateHoldCheck(t, os.Mkdir(c.path("run"), 0o700))
	updateHoldCheck(t, os.WriteFile(c.path(updateHoldOwnerFile), nil, 0o600))
	updateHoldCheck(t, os.WriteFile(c.path(updateHoldRunFile), nil, 0o600))
	return c
}

func commandUpdateTestHolds(t *testing.T, c *Cell) (*trust.InstallationHold, *UpdateHold) {
	t.Helper()
	marker, err := trust.HoldInstallation(t.Context(), c.cfg.Root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, marker.Close()) })
	pair, err := c.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
	return marker, pair
}

func readSignedUpdateStage(t *testing.T, session trust.UpdateSession, directory string, input signedUpdateSwitchFixture, clock trust.Clock, operation string, maintenance uint64) run.StageTargetRequest {
	t.Helper()
	target, err := trust.ParseComponentSet(input.target.Document)
	updateHoldCheck(t, err)
	bundle, err := session.ReadUpdateInput(directory, input.roots, clock, target.ReleaseTag, "linux", "amd64")
	updateHoldCheck(t, err)
	first, err := session.Observe()
	updateHoldCheck(t, err)
	updateHoldCheck(t, session.RestoreIdleNames(first.Journal))
	first, err = session.Observe()
	updateHoldCheck(t, err)
	selection, err := session.ReadUpdateSelection(first)
	updateHoldCheck(t, err)
	if selection.TargetAnchor == nil {
		t.Fatal("accepted update input has no target anchor")
	}
	settled := session.SettleHandoff(first)
	updateHoldCheck(t, settled.FirstError)

	archives := make(map[string]*os.File, len(bundle.Platform.Components))
	for _, component := range bundle.Platform.Components {
		file, err := os.Open(filepath.Join(directory, bundle.Archives[component.Archive.Name]))
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, file.Close()) })
		archives[component.Role] = file
	}
	return run.StageTargetRequest{
		First: first, Settled: settled, Anchor: *selection.TargetAnchor,
		Stage: trust.UpdateStageRequest{
			Operation: operation, Maintenance: maintenance, Verifier: bundle.Verifier,
			Set: bundle.Set, Components: bundle.Platform.Components, Archives: archives,
			Budget: trust.DefaultPayloadBudget, CheckRoom: func() error { return nil },
		},
	}
}

func TestStageTargetAlreadyStaged(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	const (
		installation = "lc_abcdefghijklmnop"
		operation    = "update_aaaaaaaaaaaaaaaa"
		issuer       = "update_bbbbbbbbbbbbbbbb"
	)
	c := newCommandUpdateTestCell(t, installation)
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	input := newSignedUpdateSwitchFixture(t)
	_, target := stageSignedUpdateSwitch(t, c.cfg.Root, clock, input, true)
	dir := writeSignedUpdateTarget(t, input)

	tickets := c.path("journal", "updates", "tickets")
	pending := filepath.Join(tickets, ".pending-7")
	updateHoldCheck(t, os.MkdirAll(tickets, 0o700))
	updateHoldCheck(t, os.Mkdir(c.path("journal", "updates", issuer), 0o700))
	updateHoldCheck(t, os.WriteFile(pending, nil, 0o600))
	seedClaim := func(operation, sequence string, write bool) (update.StageClaim, string) {
		document := update.Digest([]byte(sequence))
		claim := update.StageClaim{Installation: installation, Operation: operation, Maintenance: 7,
			Generation: "stable-" + sequence + "-" + document[:16], Document: document, Location: update.StageBuilder}
		file := c.path("journal", "updates", operation, "claims", "builder.json")
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(file), 0o700))
		if write {
			stageClaimTestWriteJSON(t, file, claim)
		}
		return claim, file
	}
	lone, loneFile := seedClaim("update_cccccccccccccccc", "3", true)
	claimed, claimedFile := seedClaim("update_dddddddddddddddd", "4", true)
	consumed, _ := seedClaim("update_eeeeeeeeeeeeeeee", "5", false)
	beforeConsume := update.StageTicket{ID: "update_ffffffffffffffff", Operation: issuer,
		Digest: update.Digest([]byte("before consume")), Claims: []update.StageClaim{claimed}}
	afterConsume := update.StageTicket{ID: "update_gggggggggggggggg", Operation: issuer,
		Digest: update.Digest([]byte("after consume")), Claims: []update.StageClaim{consumed}}
	removed := []string{pending, loneFile, claimedFile}
	seedTicket := func(ticket update.StageTicket, prefix string) {
		file := filepath.Join(tickets, prefix+"-"+ticket.ID+".json")
		stageClaimTestWriteJSON(t, file, ticket)
		removed = append(removed, file)
	}
	seedTicket(beforeConsume, "ticket")
	for _, prefix := range []string{"ticket", "absent", "consumed"} {
		seedTicket(afterConsume, prefix)
	}

	marker, pair := commandUpdateTestHolds(t, c)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, installation, func(session trust.UpdateSession, _ trust.TrustState) error {
		request := readSignedUpdateStage(t, session, dir, input, clock, operation, 8)
		if row := request.First.Journal.Generations[target]; row.State != "staged" {
			t.Fatal("fixture target did not have a staged row")
		}
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			before := updateHoldTree(t, c)
			type retainedRecord struct {
				path string
				info os.FileInfo
				data []byte
			}
			var records []retainedRecord
			for _, path := range []string{c.path("payload", "handoff.json"), c.path("trust", "trust-state.json")} {
				info, err := os.Stat(path)
				updateHoldCheck(t, err)
				data, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				records = append(records, retainedRecord{path, info, data})
			}

			var calls []stageTargetCall
			wrapped := recordRealStageTarget(local, &calls)
			publish := session.PublishStage
			publications := 0
			session.PublishStage = func(first trust.UpdateObservation, anchor trust.HandoffAnchor, read func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
				publications++
				return publish(first, anchor, read)
			}
			result, err := run.StageTarget(ctx, session, wrapped, request)
			if err != nil {
				t.Fatalf("staging a target with an existing row returned %v", err)
			}
			if !result.AlreadyStaged || result.Generation.Name != target || !reflect.DeepEqual(result.Publication, trust.UpdateSwitchResult{}) ||
				publications != 0 || pair.PublicationAttempted() {
				t.Fatal("existing target did not return its staged generation without a publication attempt")
			}
			byObject := make(map[string][]stageTargetCall)
			for _, call := range calls {
				if call.kind != "read" {
					byObject[call.name] = append(byObject[call.name], call)
				}
			}
			want := map[string][]stageTargetCall{
				pending:       {{kind: "sweep", name: pending}},
				lone.Object(): {{kind: "consume", name: lone.Object(), claim: lone}},
				claimed.Object(): {
					{kind: "settle", name: claimed.Object()},
					{kind: "advance", name: claimed.Object(), ticket: beforeConsume.ID},
					{kind: "settle", name: claimed.Object()},
					{kind: "advance", name: claimed.Object(), ticket: beforeConsume.ID},
				},
				consumed.Object(): {
					{kind: "settle", name: consumed.Object()},
					{kind: "advance", name: consumed.Object(), ticket: afterConsume.ID},
				},
			}
			if !reflect.DeepEqual(byObject, want) {
				t.Fatal("staging did not make the exact sweep, consume, settle and advance calls per old object")
			}
			members, err := local.ReadClaims(ctx)
			updateHoldCheck(t, err)
			if len(members) != 0 {
				t.Fatal("staging left a claim, ticket, or temporary in the record census")
			}
			for _, record := range records {
				info, err := os.Stat(record.path)
				updateHoldCheck(t, err)
				data, err := os.ReadFile(record.path)
				updateHoldCheck(t, err)
				if !os.SameFile(info, record.info) || !bytes.Equal(data, record.data) {
					t.Fatal("staging replaced or changed a retained handoff or trust record")
				}
			}
			assertCommandStageTree(t, c, before, removed, nil)
			return nil
		})
	}))
}

func startingUpdateTestCommand(ctx context.Context, c *Cell, pair *UpdateHold, installation port.Installation, host port.HostSession, use func(port.Local) error) error {
	return c.WithCommandUpdate(ctx, pair, installation, host, use)
}

func TestCommandUpdateUseTarget(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			if local.UseTarget == nil {
				t.Fatal("command port has no target setter")
			}
			first := commandTargetTestValues()
			updateHoldCheck(t, local.UseTarget(ctx, first))
			second := first
			second.Control = update.Digest([]byte("another target control"))
			if err := local.UseTarget(ctx, second); err != errUpdateStoreScope {
				t.Fatalf("command port accepted a second target digest: %v", err)
			}
			return nil
		})
	}))
}

func TestCommandUpdateClosesPrivatePGHandle(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	child := keepUpdatePGDirectionChild(t, c.cfg.Root, filepath.Join(t.TempDir(), "signals"), false)
	before := attemptProcessHandles(t, child.pid)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		// Seed the retained handle under the same scope entrance used by WithCommandUpdate.
		return c.withUpdateStore(ctx, pair, marker, session.HostSession, "", func(scope *updateCommandScope) error {
			fd, err := unix.PidfdOpen(child.pid, 0)
			updateHoldCheck(t, err)
			handle := os.NewFile(uintptr(fd), "private-postgres")
			t.Cleanup(func() { _ = handle.Close() })
			scope.candidate.process = updateLaunchedProcess{Handle: handle, PID: child.pid, Identity: child.birth}
			if attemptProcessHandles(t, child.pid) != before+1 {
				t.Fatal("fixture did not add precisely one private PostgreSQL handle")
			}
			return nil
		})
	}))
	if attemptProcessHandles(t, child.pid) != before {
		t.Fatal("scope exit retained the private PostgreSQL handle")
	}
	birth, alive, err := processIdentity(child.pid)
	updateHoldCheck(t, err)
	if !alive || birth != child.birth {
		t.Fatal("closing the scope ended the private PostgreSQL process")
	}
}

func TestCommandUpdateReadSource(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, coldAdmissionInstallation)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			if local.ReadSource == nil {
				t.Fatal("command port has no source reader")
			}
			if local.AdmitCold == nil {
				t.Fatal("command port has no cold admission reader")
			}
			if local.Reap == nil {
				t.Fatal("command port has no preparation reaper")
			}
			before := updateHoldTree(t, c)
			got, err := local.ReadSource(ctx, updateAdmissionTestSource())
			checkUpdateAdmissionRefusal(t, got, err, update.ResultRefused, "cell_never_started")
			err = local.AdmitCold(ctx, func(context.Context) (string, string, error) {
				t.Fatal("command port read the registration without successful source evidence")
				return "", "", nil
			})
			checkAdmitUpdateColdRefusal(t, err, update.ResultUnfinished, "state_unclear", nil)
			err = local.Reap(ctx)
			checkCommandReapRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear, nil)
			updateHoldUnchanged(t, c, before)
			return nil
		})
	}))
}

func emptyUpdatePreparation() port.Preparation { return port.Preparation{} }

func TestCommandUpdatePreparationMembers(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, coldAdmissionInstallation)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		checkRefusal := func(t *testing.T, err error, want update.ResultReason) {
			t.Helper()
			refusal, ok := err.(*update.Refusal)
			if !ok || refusal == nil || refusal.Token != update.ResultUnfinished || refusal.Reason != want || refusal.Object != "" {
				t.Fatalf("returned %v, want *update.Refusal (unfinished, %s) and an empty object", err, want)
			}
		}
		check := func(t *testing.T, local port.Local, want update.ResultReason) {
			t.Helper()
			t.Run("Prepare", func(t *testing.T) {
				if local.Prepare == nil {
					t.Fatal("command port omitted Prepare")
				}
				before := updateHoldTree(t, c)
				prepared, err := local.Prepare(ctx, emptyUpdatePreparation())
				checkRefusal(t, err, want)
				if prepared != (port.Prepared{}) {
					t.Fatal("refused Prepare returned an update ID or generation")
				}
				updateHoldUnchanged(t, c, before)
			})
			t.Run("Room", func(t *testing.T) {
				if local.Room == nil {
					t.Fatal("command port omitted Room")
				}
				before := updateHoldTree(t, c)
				room, err := local.Room(ctx, emptyUpdatePreparation(), func(context.Context, uint64, map[string]update.StageMember) (port.StageRoom, error) {
					t.Error("Room measured the staging without an admission")
					return port.StageRoom{}, nil
				})
				checkRefusal(t, err, want)
				if room != (port.Room{}) {
					t.Fatal("refused Room returned amounts")
				}
				updateHoldUnchanged(t, c, before)
			})
			for _, member := range []struct {
				name, method string
				call         func(context.Context) error
			}{
				{"Open", "openCommandUpdate", local.Open},
				{"Begin", "beginCommandUpdate", local.Begin},
				{"Quiesce", "quiesceCommandUpdate", local.Quiesce},
			} {
				t.Run(member.name, func(t *testing.T) {
					if member.call == nil {
						t.Fatal("command port omitted the member")
					}
					fn := runtime.FuncForPC(reflect.ValueOf(member.call).Pointer())
					if fn == nil || !strings.HasSuffix(fn.Name(), "(*updateCommandScope)."+member.method+"-fm") {
						t.Fatalf("port member does not bind directly to %s", member.method)
					}
					before := updateHoldTree(t, c)
					checkRefusal(t, member.call(ctx), want)
					updateHoldUnchanged(t, c, before)
				})
			}
		}
		var saved port.Local
		updateHoldCheck(t, c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			saved = local
			t.Run("within_callback", func(t *testing.T) { check(t, local, update.ReasonStateUnclear) })
			return nil
		}))
		updateHoldCheck(t, marker.RevalidateInstallation(ctx, c.cfg.Root))
		updateHoldCheck(t, session.HostSession.RevalidateHostSession(ctx, c.cfg.Root))
		t.Run("after_callback", func(t *testing.T) { check(t, saved, update.ReasonLockLost) })
		return nil
	}))
}

// signedUpdateReleases signs count releases in order with one fresh authority.
func signedUpdateReleases(t *testing.T, count int) (signedUpdateSwitchFixture, []trust.VerifiedSet) {
	t.Helper()
	input := newSignedUpdateSwitchFixture(t)
	authority, err := rsa.GenerateKey(rand.Reader, 3072)
	updateHoldCheck(t, err)
	public, err := trust.PublicKeyFromRSA(&authority.PublicKey)
	updateHoldCheck(t, err)
	sign := func(value any, kind string) trust.VerifiedSet {
		data, err := json.Marshal(value)
		updateHoldCheck(t, err)
		envelope, err := trust.SignDocument(data, kind, authority)
		updateHoldCheck(t, err)
		return trust.VerifiedSet{Document: data, Envelope: envelope}
	}
	release, err := rsa.GenerateKey(rand.Reader, 3072)
	updateHoldCheck(t, err)
	delegated, err := trust.PublicKeyFromRSA(&release.PublicKey)
	updateHoldCheck(t, err)
	input.roots = []trust.PublicKey{public}
	input.delegation = sign(trust.Delegation{
		FormatVersion: 1, Kind: "delegation", Critical: []string{}, RootSequence: 1, DelegationSequence: 1,
		IssuedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2030-01-01T00:00:00Z",
		Keys: []trust.PublicKey{delegated}, RevokedKeyIDs: []string{},
	}, "delegation")
	authority = release
	set, err := trust.ParseComponentSet(input.source.Document)
	updateHoldCheck(t, err)
	var sets []trust.VerifiedSet
	for i := range count {
		set.ReleaseSequence, set.ReleaseTag = uint64(i+1), "v1.2."+strconv.Itoa(3+i)
		sets = append(sets, sign(set, "component_set"))
	}
	input.source, input.target = sets[0], sets[count-1]
	return input, sets
}

// stageUpdateReleases stages the sets as sealed trees and activates the first.
func stageUpdateReleases(t *testing.T, root string, clock trust.Clock, input signedUpdateSwitchFixture, sets []trust.VerifiedSet) []trust.Generation {
	t.Helper()
	state := trust.NewMemoryState()
	verifier := trust.NewVerifier(trust.Options{Roots: input.roots, State: state, Clock: clock, OS: "linux", Arch: "amd64"})
	if out := verifier.VerifyDelegation(input.delegation.Document, input.delegation.Envelope); !out.Accepted {
		t.Fatalf("fixture delegation refused: %s", out.Reason)
	}
	t.Cleanup(func() {
		updateHoldCheck(t, filepath.WalkDir(filepath.Join(root, "payload"), func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return err
		}))
	})
	var staged []trust.Generation
	for i, set := range sets {
		parsed, err := trust.ParseComponentSet(set.Document)
		updateHoldCheck(t, err)
		components := parsed.Platforms[0].Components
		if out := verifier.AcceptSet(set.Document, set.Envelope, components); !out.Accepted {
			t.Fatalf("fixture set refused: %s", out.Reason)
		}
		g, err := trust.StageGeneration(t.Context(), verifier, state, set, components, input.archives, root)
		updateHoldCheck(t, err)
		staged = append(staged, g)
		if i == 0 {
			_, _, err := trust.Activate(t.Context(), root, g.Name, clock)
			updateHoldCheck(t, err)
		}
	}
	return staged
}

// TestCommandUpdateRoomWithLeftovers joins the real session, port and stage
// measurement. An aborted update left a whole tree without a row.
func TestCommandUpdateRoomWithLeftovers(t *testing.T) {
	needManagedInstallation(t)
	const leftoverOperation = "update_cccccccccccccccc"
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	for _, row := range []struct {
		name, foreign string
	}{
		{name: "claimed_leftover"},
		{name: "foreign_name", foreign: "payload/foreign-entry"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, name := range []string{"WITSELF_HOME", "DSH_HOME", "HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR"} {
				t.Setenv(name, t.TempDir())
			}
			c := newCommandUpdateTestCell(t, commandAuthorityFirst)
			prepareCopyStageColdSource(t, c)
			input, sets := signedUpdateReleases(t, 5)
			rows := stageUpdateReleases(t, c.cfg.Root, clock, input, sets[:3])
			elsewhere := newCommandUpdateTestCell(t, commandAuthoritySecond)
			leftover := stageUpdateReleases(t, elsewhere.cfg.Root, clock, input, sets[3:4])[0]

			// Only a writable tree can change its parent.
			from, to := elsewhere.path("payload", leftover.Name), c.path("payload", leftover.Name)
			info, err := os.Stat(from)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.Chmod(from, 0o700))
			updateHoldCheck(t, os.Rename(from, to))
			updateHoldCheck(t, os.Chmod(to, info.Mode().Perm()))
			claim := update.StageClaim{Installation: commandAuthorityFirst, Operation: leftoverOperation, Maintenance: 2,
				Generation: leftover.Name, Document: leftover.ManifestDigest, Location: update.StageIntroduced}
			claimed := c.path("journal", "updates", leftoverOperation, "claims", "introduced.json")
			updateHoldCheck(t, os.MkdirAll(filepath.Dir(claimed), 0o700))
			stageClaimTestWriteJSON(t, claimed, claim)
			seedUpdateStoreCounter(t, updateStore{cell: c}, updateCounter{updateStoreScope{commandAuthorityFirst, c.cfg.Root, strconv.Itoa(os.Geteuid())}, 2})
			repairSeed(t, c, journalUpdateTestOpen(leftoverOperation)+journalUpdateTestStep("operation", "done"))
			if row.foreign != "" {
				updateHoldCheck(t, os.WriteFile(c.path(row.foreign), nil, 0o600))
			}
			directory := writeSignedUpdateTarget(t, input)

			marker, pair := commandUpdateTestHolds(t, c)
			ctx := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
					observed, err := session.Observe()
					updateHoldCheck(t, err)
					parsed, err := trust.ParseComponentSet(input.target.Document)
					updateHoldCheck(t, err)
					accepted, err := session.ReadUpdateInput(directory, input.roots, clock, parsed.ReleaseTag, "linux", "amd64")
					updateHoldCheck(t, err)
					target, err := accepted.GenerationMetadata()
					updateHoldCheck(t, err)
					selection, err := session.ReadUpdateSelection(observed)
					updateHoldCheck(t, err)
					host, err := trust.HandoffSignedHost(target)
					updateHoldCheck(t, err)
					others, err := trust.HandoffRemaining(selection.Canonical, rows[0].Name, target.Name)
					updateHoldCheck(t, err)
					source := selection.Rows[rows[0].Name]

					_, err = local.ReadSource(ctx, port.Source{
						Generation: source.Generation, Receipt: source.Receipt, Commitment: source.Binding, PostgreSQL: "16.7", Core: 100,
					})
					updateHoldCheck(t, err)
					updateHoldCheck(t, local.AdmitCold(ctx, absentUpdateColdRegistration))
					identity := func(g trust.Generation) update.Set {
						return update.Set{ManifestDigest: g.ManifestDigest, Channel: g.Channel, Sequence: g.Sequence, Tag: g.Tag}
					}
					values := port.Preparation{
						Journal: selection.Canonical, Source: identity(rows[0]), Target: identity(target),
						SchemaFrom: update.Schemas{Core: 100, Sync: 31}, SchemaTo: update.Schemas{Core: 101, Sync: 32},
						Migration: update.Digest([]byte("migration")), PostgreSQL: "16.10", Channel: "shell", ChannelAction: "none",
						SourceGeneration: source.Generation, SourceEntry: source.Entry, SourceReceipt: source.Receipt,
						TargetGeneration: target.Name, TargetDocument: selection.TargetAnchor.Document, TargetInstalled: selection.TargetAnchor.Installed,
						Host:      update.HostMember{Path: host.Path, Role: host.Role, Size: host.Size, Digest: host.Digest},
						OtherRows: update.Digest([]byte(others)),
					}

					calls := 0
					unchanged := commandRoomUntouched(t, c)
					got, err := local.Room(ctx, values, func(work context.Context, unit uint64, claims map[string]update.StageMember) (port.StageRoom, error) {
						calls++
						if len(claims) != 1 || len(claims[leftover.Name].Claims) != 1 {
							t.Error("the reading did not hand over exactly the claim of the leftover")
						}
						m, err := session.MeasureUpdateStage(work, observed, trust.UpdateStageMeasurementRequest{
							Unit: unit, Set: accepted.Set, Components: accepted.Platform.Components, Verifier: accepted.Verifier,
							Host: host, Anchor: *selection.TargetAnchor, Budget: trust.DefaultPayloadBudget, Members: claims, Binding: update.Digest(nil),
						})
						if err != nil {
							var leftover trust.UpdateStageLeftover
							if !errors.As(err, &leftover) {
								return port.StageRoom{}, err
							}
							return port.StageRoom{Object: leftover.Object}, nil
						}
						if m.Generations != 3 || m.Staged {
							t.Errorf("the measurement counts %d generations, staged %t, want the 3 with a row", m.Generations, m.Staged)
						}
						return port.StageRoom{
							Revision: m.Handoff.Revision, Rows: m.Handoff.Rows, TrustBytes: m.TrustBytes,
							Folders: uint64(m.Generations), FolderBytes: m.InventoryBytes, TargetBytes: m.NewInventoryBytes,
							BindingBasis: m.BindingBasis, BindingMovements: m.BindingMovements, Images: m.Handoff.Images,
							TreeBlocks: m.TreeBlocks, TreeNames: m.TreeInodes, Staged: m.Staged, Fits: m.Fits,
						}, nil
					})
					unchanged()
					if calls != 1 {
						t.Errorf("the trust side was measured %d times, want once", calls)
					}
					if row.foreign != "" {
						assertCommandRoomRefusal(t, got, err, update.ResultRefused, update.ReasonLeftoverUnexplained, row.foreign)
						return nil
					}
					if err != nil {
						t.Fatalf("three generations and an explained leftover were refused: %v", err)
					}
					if got.WorkingBytes == 0 || got.SettlementBytes == 0 || got.BlockSize == 0 || got.DueBlocks == 0 || got.DueNames == 0 || got.CopyNames == 0 {
						t.Fatalf("an approved room is not complete: %+v", got)
					}
					return nil
				})
			}))
		})
	}
}

func TestCommandUpdateReadTargetVersions(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			if local.ReadTargetVersions == nil {
				t.Fatal("command port has no target version reader")
			}
			if versions, err := local.ReadTargetVersions(ctx); err == nil || versions != (port.Versions{}) {
				t.Fatal("target version reader did not refuse an absent update with empty lines")
			}
			if prefix, err := local.ReadPrefix(ctx); err != nil || !prefix.Absent {
				t.Fatalf("prefix reader did not report absence after the target version refusal: %v", err)
			}
			return nil
		})
	}))
}

func TestCommandUpdateReadSwitch(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		var saved port.Recovery
		updateHoldCheck(t, c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			saved = local.Recovery
			checkAbsentUpdateReadSwitch(ctx, t, saved)
			return nil
		}))
		got, err := saved.ReadSwitch(ctx, port.Subject{})
		switchTestRefused(t, got, err, update.ReasonLockLost, errUpdateCommandUnavailable)
		return nil
	}))
}

func checkAbsentUpdateReadSwitch(ctx context.Context, t *testing.T, recovery port.Recovery) {
	t.Helper()
	if recovery.ReadSwitch == nil {
		t.Fatal("recovery port has no switch reader")
	}
	got, err := recovery.ReadSwitch(ctx, port.Subject{})
	switchTestRefused(t, got, err, update.ReasonRecordsNotReadable, errUpdatePartialState)
	if prefix, err := recovery.ReadPrefix(ctx); err != nil || !prefix.Absent {
		t.Fatalf("prefix reader did not report absence after the switch refusal: %v", err)
	}
}

func TestCommandUpdateNormalize(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, updateOpenTestInstallation)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		s, err := newUpdateStore(ctx, c, pair)
		updateHoldCheck(t, err)
		s.installation = marker
		s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: pair, installationID: marker.ID(), hostSession: session.HostSession})
		updateHoldCheck(t, err)
		seedUpdateReapIdleJournal(t, s)
		prep := updateStorePreparationFixture(t, &s)
		updateHoldCheck(t, s.publishUpdatePreparation(ctx, prep))
		_, err = s.openUpdateLog(ctx, prep, updateLogObserve(t, c))
		updateHoldCheck(t, err)
		normalizeTestPG(t, c)
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			if local.Normalize == nil {
				t.Fatal("command port has no normalization member")
			}
			got, err := local.Normalize(ctx, port.Subject{})
			updateHoldCheck(t, err)
			subject := port.Subject{ID: prep.OperationID, Generation: prep.Fence.Generation}
			if got.Subject != subject || got.Fence != update.NextFenceAbsent || got.Changed {
				t.Fatal("command port did not read the prepared opening")
			}
			for range 2 {
				got, err = local.Normalize(ctx, subject)
				updateHoldCheck(t, err)
				if got != (port.Opening{Subject: subject, Changed: true}) {
					t.Fatal("command port did not settle the prefix and then replay the fence")
				}
			}
			got, err = local.Normalize(ctx, subject)
			updateHoldCheck(t, err)
			if got.Changed || got.Fence != update.NextFenceExact || got.Prefix != update.NextExact {
				t.Fatal("command port did not report the exact settled opening")
			}
			raw, err := os.ReadFile(c.path("journal", "maintenance.json"))
			updateHoldCheck(t, err)
			if string(raw) != string(updateMaintenanceBytes(prep.Fence)) {
				t.Fatal("command port replayed different fence bytes")
			}
			if local.ReadFinal == nil {
				t.Fatal("command port has no final reader")
			}
			final, err := local.ReadFinal(ctx)
			updateHoldCheck(t, err)
			if final.Opening != got || final.Direction != "" || final.Switch != (port.Switch{}) {
				t.Fatalf("command final reading = %+v, want only the opening %+v", final, got)
			}
			if local.ReadPhysical == nil {
				t.Fatal("command port has no physical reader")
			}
			physical, err := local.ReadPhysical(ctx, subject, update.NextIntent, port.Shortage{Bytes: 1})
			updateHoldCheck(t, err)
			want := port.Physical{Facts: update.NextFacts{Mark: update.NextAbsent, Prefix: update.NextExact,
				Suffix: update.NextAbsent, Operation: update.NextOpen, Fence: update.NextFenceExact, Events: 1}}
			if physical != want {
				t.Fatalf("command physical reading = %+v, want %+v", physical, want)
			}
			if local.Settle == nil {
				t.Fatal("command port has no settlement member")
			}
			updateHoldCheck(t, os.Remove(c.path("pg", "PG_VERSION")))
			settled, err := local.Settle(ctx, subject, update.NextFacts{Selection: update.NextUntouched, Admission: update.NextExact,
				Entry: update.NextOriginal, Binding: update.NextNotApplicable, Asker: update.NextCommand})
			updateHoldCheck(t, err)
			if settled != (port.Settlement{Step: update.NextNotOurs, Reason: "removal mark"}) {
				t.Fatalf("command settlement = %+v, want a begun removal", settled)
			}
			if local.Forward == nil {
				t.Fatal("command port has no forward member")
			}
			committed := update.NextFacts{Selection: update.NextCommit, Admission: update.NextExact,
				Entry: update.NextOriginal, Binding: update.NextNotApplicable, Asker: update.NextCommand}
			if _, err := local.Forward(ctx, subject, committed, port.Shortage{}, nil); !errors.Is(err, errUpdateStoreScope) {
				t.Fatalf("forward step without a judge: %v, want %v", err, errUpdateStoreScope)
			}
			forwarded, err := local.Forward(ctx, subject, committed, port.Shortage{}, func(port.Switch) (update.HandoffSelection, error) {
				t.Error("a begun removal asked for a selection")
				return update.HandoffSelection{}, nil
			})
			updateHoldCheck(t, err)
			if forwarded != (port.Forwarded{Step: update.NextNotOurs, Reason: "removal mark"}) {
				t.Fatalf("command forward step = %+v, want a begun removal", forwarded)
			}
			return nil
		})
	}))
}

func (f commandSwitchTestFixture) withCommandAbortTestPort(ctx context.Context, pair *UpdateHold, marker *trust.InstallationHold,
	sessionPair trust.UpdateOperationPair, use func(port.Local, trust.UpdateSession) error,
) error {
	return trust.WithUpdateSession(ctx, marker, sessionPair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		return f.cell.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			return use(local, session)
		})
	})
}

func checkAbortRecoveryMembers(ctx context.Context, t *testing.T, recovery port.Recovery, subject port.Subject, want error) {
	t.Helper()
	for _, row := range []struct {
		name string
		step func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error
	}{
		{"DecideAbort", recovery.DecideAbort},
		{"BackOut", recovery.BackOut},
		{"DisposeAbortReserve", recovery.DisposeAbortReserve},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.step == nil {
				t.Fatal("recovery port has no member")
			}
			judge := func(port.Switch) (update.HandoffSelection, error) {
				t.Fatal("refused abort step asked for a selection")
				return update.HandoffSelection{}, nil
			}
			if err := row.step(ctx, subject, judge); err != want {
				t.Fatalf("abort step returned %v, want %v", err, want)
			}
		})
	}
}

func TestCommandUpdateAbortMembers(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	subject := port.Subject{ID: "absent_update", Generation: 1}
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		before := updateHoldTree(t, c)
		var saved port.Recovery
		updateHoldCheck(t, c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			saved = local.Recovery
			t.Run("absent", func(t *testing.T) {
				checkAbortRecoveryMembers(ctx, t, saved, subject, errUpdateReserveInvalid)
			})
			return nil
		}))
		t.Run("closed_callback", func(t *testing.T) {
			checkAbortRecoveryMembers(ctx, t, saved, subject, errUpdateCommandUnavailable)
		})
		updateHoldUnchanged(t, c, before)
		return nil
	}))
}

func TestCommandUpdateDecideAbort(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	ctx := t.Context()
	updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(f.preparation.Fence), 0o600))
	prep, plan, err := f.readUpdatePreparationSet(ctx, f.dir)
	updateHoldCheck(t, err)
	evidence := updateEvidenceFixture{updateProgressFixture: f.updateProgressFixture, plan: plan}
	selection := evidence.selection(update.HandoffPreStaged, false, updateProgressObservation{})
	updateHoldCheck(t, trust.WithUpdateSession(ctx, f.marker, f.hold, f.marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		return f.cell.WithCommandUpdate(ctx, f.hold, f.marker, session.HostSession, func(local port.Local) error {
			recovery := local.Recovery
			if recovery.DecideAbort == nil {
				t.Fatal("command port has no abort decision member")
			}
			if err := recovery.DecideAbort(ctx, f.want.Subject, func(image port.Switch) (update.HandoffSelection, error) {
				assertCommandSwitch(t, image, f.want, nil)
				return selection, nil
			}); err != nil {
				t.Fatalf("DecideAbort refused the zero-event update: %v", err)
			}
			want := updateAbortDecision{Operation: prep.OperationID, Generation: prep.Fence.Generation,
				Selected: plan.SourceGeneration, Revision: prep.StopEpoch, Reason: updateAbortFailedStep}
			var got updateAbortDecision
			present, err := readUpdateDisposalRecord(ctx, filepath.Join(f.dir, updateAbortName), &got)
			if !present || err != nil || got != want {
				t.Fatal("DecideAbort did not write the expected zero-event abort record")
			}
			return nil
		})
	}))
}

func TestCommandUpdateCopyMembers(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		var saved port.Local
		updateHoldCheck(t, c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			saved = local
			for _, member := range []struct {
				method string
				value  any
			}{
				{"startCommandCopy", local.StartCopy},
				{"checkCommandCopyRoom", local.CheckCopyRoom},
				{"copyCommandCold", local.CopyCold},
				{"checkCommandStageRoom", local.CheckStageRoom},
				{"checkCommandSweptRoom", local.CheckSweptRoom},
				{"finishCommandCopy", local.FinishCopy},
				{"checkCommandMigrationRoom", local.CheckMigrationRoom},
				{"recheckCommandSource", local.CheckColdSource},
			} {
				fn := runtime.FuncForPC(reflect.ValueOf(member.value).Pointer())
				if fn == nil || !strings.HasSuffix(fn.Name(), "(*updateCommandScope)."+member.method+"-fm") {
					t.Fatalf("copy port member does not bind directly to %s", member.method)
				}
			}
			before := updateHoldTree(t, c)
			if err := local.StartCopy(ctx); err != errUpdateStoreScope {
				t.Fatalf("unspent command StartCopy = %v, want store scope refusal", err)
			}
			if err := local.CopyCold(ctx); err != errUpdateColdChanged {
				t.Fatalf("unspent command CopyCold = %v, want cold admission refusal", err)
			}
			if err := local.FinishCopy(ctx, ""); err != errUpdateStoreScope {
				t.Fatalf("unspent command FinishCopy = %v, want store scope refusal", err)
			}
			if err := local.CheckColdSource(ctx); err != errUpdateColdChanged {
				t.Fatalf("unspent command CheckColdSource = %v, want cold admission refusal", err)
			}
			updateHoldUnchanged(t, c, before)
			return nil
		}))
		updateHoldCheck(t, marker.RevalidateInstallation(ctx, c.cfg.Root))
		updateHoldCheck(t, session.HostSession.RevalidateHostSession(ctx, c.cfg.Root))
		measure := func(context.Context, uint64, bool) (uint64, uint64, error) {
			t.Fatal("escaped member called the room measurement")
			return 0, 0, nil
		}
		measureSwept := func(context.Context, uint64) (uint64, uint64, error) {
			t.Fatal("escaped member called the swept room measurement")
			return 0, 0, nil
		}
		before := updateHoldTree(t, c)
		for _, member := range []struct {
			name string
			err  error
		}{
			{"StartCopy", saved.StartCopy(ctx)},
			{"CheckCopyRoom", saved.CheckCopyRoom(ctx, measure)},
			{"CopyCold", saved.CopyCold(ctx)},
			{"CheckStageRoom", saved.CheckStageRoom(ctx, measure)},
			{"CheckSweptRoom", saved.CheckSweptRoom(ctx, measureSwept)},
			{"FinishCopy", saved.FinishCopy(ctx, "")},
			{"CheckMigrationRoom", saved.CheckMigrationRoom(ctx)},
			{"CheckColdSource", saved.CheckColdSource(ctx)},
		} {
			if member.err != errUpdateCommandUnavailable {
				t.Fatalf("escaped %s = %v, want command unavailable", member.name, member.err)
			}
		}
		updateHoldUnchanged(t, c, before)
		return nil
	}))
}

func TestCommandUpdateCandidateMembers(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		members := []struct {
			method string
			value  func(port.Local) any
			call   func(port.Local) error
			want   error
		}{
			{"measureCommandTarget", func(l port.Local) any { return l.MeasureTarget }, func(l port.Local) error {
				versions, err := l.MeasureTarget(ctx, port.Programs{})
				if versions != (port.Versions{}) {
					t.Fatal("refused measurement returned version lines")
				}
				return err
			}, errUpdateTargetVersions},
			{"startCommandCandidate", func(l port.Local) any { return l.StartCandidate }, func(l port.Local) error {
				return l.StartCandidate(ctx, port.Program{})
			}, errUpdateColdChanged},
			{"migrateCommandCandidate", func(l port.Local) any { return l.MigrateCandidate }, func(l port.Local) error {
				return l.MigrateCandidate(ctx, update.Pair{}, port.Program{})
			}, errUpdateStoreScope},
			{"proveCommandCandidate", func(l port.Local) any { return l.ProveCandidate }, func(l port.Local) error {
				return l.ProveCandidate(ctx, port.Programs{}, func(port.Round) error {
					t.Fatal("unavailable candidate admitted a switch round")
					return nil
				})
			}, errUpdateStoreScope},
		}
		var saved port.Local
		before := updateHoldTree(t, c)
		updateHoldCheck(t, c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			saved = local
			for _, member := range members {
				fn := runtime.FuncForPC(reflect.ValueOf(member.value(local)).Pointer())
				if fn == nil || !strings.HasSuffix(fn.Name(), "(*updateCommandScope)."+member.method+"-fm") {
					t.Fatalf("candidate port member does not bind directly to %s", member.method)
				}
				if err := member.call(local); err != member.want {
					t.Fatalf("%s without an open update = %v, want %v", member.method, err, member.want)
				}
				if prefix, err := local.ReadPrefix(ctx); err != nil || !prefix.Absent {
					t.Fatalf("prefix reader failed after the refusal of %s: %v", member.method, err)
				}
			}
			return nil
		}))
		for _, member := range members {
			if err := member.call(saved); err != errUpdateCommandUnavailable {
				t.Fatalf("escaped %s = %v, want command unavailable", member.method, err)
			}
		}
		updateHoldUnchanged(t, c, before)
		return nil
	}))
}

func TestCommandUpdatePrefix(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	const installation = "lc_abcdefghijklmnop"
	open := journalUpdateTestOpen(journalUpdateTestID)
	start := journalUpdateTestStep("prepared", "started")
	done := journalUpdateTestStep("prepared", "done")
	closeLine := journalUpdateTestStep("operation", "done")
	ordinary := journalUpdateTestLine("start", "operation", "started", "") + journalUpdateTestLine("start", "postgres", "started", "")
	fence := updateMaintenanceBytes(maintenanceFence{Generation: 7, OperationID: journalUpdateTestID,
		Since: time.Date(2026, 6, 1, 1, 2, 3, 4, time.UTC)})
	for _, row := range []struct {
		name, log string
		fence     []byte
		present   bool
		cleanup   bool
		refuses   bool
	}{
		{name: "absent"},
		{name: "present_empty", present: true},
		{name: "zero_filled", log: "\x00"},
		{name: "ordinary_pending", log: ordinary},
		{name: "cleanup_only", cleanup: true},
		{name: "open_without_fence", log: open + start + done},
		{name: "open_with_fence", log: open + start + done, fence: fence},
		{name: "torn_opener", log: strings.TrimSuffix(open, "\n")},
		{name: "torn_progress", log: open + start + strings.TrimSuffix(done, "\n") + strings.Repeat("\x00", 9), fence: fence},
		{name: "closure_with_ordinary_pending", log: open + start + done + closeLine + ordinary},
		{name: "second_update_with_prior_closure", log: open + start + done + closeLine + journalUpdateTestOpen("later")},
		{name: "damaged_line", log: open + start + "{,}\n", fence: fence, refuses: true},
		{name: "damaged_fence", log: open + start, fence: []byte("{"), refuses: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, installation)
			if row.present || row.log != "" {
				repairSeed(t, c, row.log)
			}
			if row.fence != nil {
				updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), row.fence, 0o600))
			}
			if row.cleanup {
				m, err := readManifest(t.Context(), c.cfg.Root)
				updateHoldCheck(t, err)
				m.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: m.CreatedAt}
				raw, err := json.Marshal(m)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(c.path("manifest.json"), raw, 0o600))
			}
			owner, err := c.loadUpdateStableOwner(t.Context())
			updateHoldCheck(t, err)
			log, logErr := c.readUpdateLog(t.Context())
			fence, fenceErr := c.readMaintenanceFence(t.Context())
			if row.refuses != (logErr != nil || fenceErr != nil) {
				t.Fatal("fixture disagrees with the existing readers about whether it is damaged")
			}
			want := port.Prefix{
				InstallationID: owner.InstallationID, Owner: owner.Evidence(),
				Absent: log.absent, Competing: log.competing, CleanupOnly: log.cleanupOnly,
				TornOpener: log.tornOpener, TornTail: log.tornTail, UpdateComplete: log.updateComplete,
				UpdateID: log.updateID, ClosureID: log.closureID, ClosureLine: log.closureLine, Tail: log.tail,
				CompleteBytes: log.durableBytes, Length: log.length, Padding: log.padding,
				Digest: log.digest, Lines: log.lines,
			}
			if log.pending != nil {
				want.Operation, want.Step = log.pending.Operation, log.pending.Step
			}
			if fence != nil {
				want.Fence = &port.Fence{Generation: fence.Generation, OperationID: fence.OperationID, Since: fence.Since}
			}
			before := updateHoldTree(t, c)
			updateHoldCheck(t, trust.WithUpdateSession(t.Context(), marker, pair, installation, func(session trust.UpdateSession, _ trust.TrustState) error {
				return c.WithCommandUpdate(t.Context(), pair, marker, session.HostSession, func(local port.Local) error {
					got, err := local.ReadPrefix(t.Context())
					if row.refuses {
						if err == nil || !reflect.DeepEqual(got, port.Prefix{}) {
							t.Fatal("damaged record produced a result or had no error")
						}
						return nil
					}
					updateHoldCheck(t, err)
					assertCommandUpdatePrefix(t, got, want)
					fresh, err := local.ReadPrefix(t.Context())
					updateHoldCheck(t, err)
					if len(got.Lines) != 0 {
						got.Lines[0] = "changed"
					}
					if got.Fence != nil {
						*got.Fence = port.Fence{}
					}
					assertCommandUpdatePrefix(t, fresh, want)
					fresh, err = local.ReadPrefix(t.Context())
					updateHoldCheck(t, err)
					assertCommandUpdatePrefix(t, fresh, want)
					return nil
				})
			}))
			updateHoldUnchanged(t, c, before)
		})
	}
}

func assertCommandUpdatePrefix(t *testing.T, got, want port.Prefix) {
	t.Helper()
	observed, existing := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := range observed.NumField() {
		if !reflect.DeepEqual(observed.Field(i).Interface(), existing.Field(i).Interface()) {
			t.Errorf("prefix %s differs from the corresponding existing evidence", observed.Type().Field(i).Name)
		}
	}
}

func TestCommandUpdateClaimsAndVolume(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	const installation = "lc_abcdefghijklmnop"
	c, marker, pair := newCommandUpdateTestFixture(t, installation)
	const operation = "update_aaaaaaaaaaaaaaaa"
	document := update.Digest([]byte("claim document"))
	claim := update.StageClaim{Installation: installation, Operation: operation, Maintenance: 7,
		Generation: "stable-2-" + document[:16], Document: document, Location: update.StageBuilder}
	ticket := update.StageTicket{ID: "deletion", Operation: "update_bbbbbbbbbbbbbbbb",
		Digest: update.Digest([]byte("ticket object")), Claims: []update.StageClaim{claim}}
	claimDir := c.path("journal", "updates", operation, "claims")
	ticketDir := c.path("journal", "updates", "tickets")
	updateHoldCheck(t, os.MkdirAll(claimDir, 0o700))
	updateHoldCheck(t, os.Mkdir(ticketDir, 0o700))
	stageClaimTestWriteJSON(t, filepath.Join(claimDir, "builder.json"), claim)
	stageClaimTestWriteJSON(t, filepath.Join(ticketDir, "ticket-deletion.json"), ticket)
	temporary, invalid := filepath.Join(claimDir, ".pending-7"), filepath.Join(claimDir, "invalid.json")
	updateHoldCheck(t, os.WriteFile(temporary, []byte(`{"Installation":`), 0o600))
	updateHoldCheck(t, os.WriteFile(invalid, []byte("invalid"), 0o600))
	store, err := newUpdateStore(t.Context(), c, pair)
	updateHoldCheck(t, err)
	want, err := store.readUpdateStageClaims(t.Context())
	updateHoldCheck(t, err)
	key := claim.Object()
	if len(want) != 3 || want[key].Invalid || !reflect.DeepEqual(want[key].Claims, []update.StageClaim{claim}) ||
		!reflect.DeepEqual(want[key].Ticket, &ticket) || !want[temporary].Temporary || !want[invalid].Invalid {
		t.Fatal("existing reader did not observe the claim, ticket, temporary and invalid member")
	}
	before := updateHoldTree(t, c)
	updateHoldCheck(t, trust.WithUpdateSession(t.Context(), marker, pair, installation, func(session trust.UpdateSession, _ trust.TrustState) error {
		updateHoldCheck(t, c.WithCommandUpdate(t.Context(), pair, marker, session.HostSession, func(local port.Local) error {
			prefix, err := local.ReadPrefix(t.Context())
			updateHoldCheck(t, err)
			if !prefix.Absent || prefix.InstallationID != installation {
				t.Fatal("real session did not yield the requested installation prefix")
			}
			readClaims := func(t *testing.T) map[string]update.StageMember {
				t.Helper()
				got, err := local.ReadClaims(t.Context())
				updateHoldCheck(t, err)
				if !reflect.DeepEqual(got, want) {
					t.Fatal("claims answer differs from the fresh whole inventory")
				}
				return got
			}
			readClaims(t)
			for _, row := range []struct {
				name   string
				change func(map[string]update.StageMember)
			}{
				{"claim_slice", func(m map[string]update.StageMember) { m[key].Claims[0] = update.StageClaim{} }},
				{"ticket_claim_slice", func(m map[string]update.StageMember) { m[key].Ticket.Claims[0] = update.StageClaim{} }},
				{"ticket", func(m map[string]update.StageMember) { *m[key].Ticket = update.StageTicket{} }},
				{"map", func(m map[string]update.StageMember) { delete(m, temporary) }},
			} {
				t.Run(row.name, func(t *testing.T) {
					first, second := readClaims(t), readClaims(t)
					row.change(first)
					if !reflect.DeepEqual(second, want) {
						t.Fatal("changing an earlier claims answer changed the next answer")
					}
					readClaims(t)
				})
			}

			for range 10 {
				first, err := observeUpdateCapacityVolume(pair.directories[0])
				updateHoldCheck(t, err)
				got, err := local.ReadVolume(t.Context())
				updateHoldCheck(t, err)
				last, err := observeUpdateCapacityVolume(pair.directories[0])
				updateHoldCheck(t, err)
				// Other processes can allocate and free blocks or inodes between these observations.
				if got.BlockSize == first.blockSize && got.BlockSize == last.blockSize &&
					got.AvailableBlocks >= min(first.availableBlocks, last.availableBlocks) &&
					got.AvailableBlocks <= max(first.availableBlocks, last.availableBlocks) &&
					got.FreeInodes >= min(first.freeInodes, last.freeInodes) &&
					got.FreeInodes <= max(first.freeInodes, last.freeInodes) {
					return nil
				}
			}
			t.Fatal("volume projection differs from the observation of the held root")
			return nil
		}))
		if err := session.HostSession.RevalidateHostSession(t.Context(), c.cfg.Root); err != nil {
			t.Fatal("caller lost writer-session authority during the command callback")
		}
		return nil
	}))
	if err := marker.RevalidateInstallation(t.Context(), c.cfg.Root); err != nil {
		t.Error("caller lost the installation hold during the command callback")
	}
	if err := pair.RevalidatePair(t.Context(), c.cfg.Root); err != nil {
		t.Error("caller lost the operation pair during the command callback")
	}
	updateHoldUnchanged(t, c, before)
}

func TestCommandUpdateStageRecords(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Run("records", func(t *testing.T) {
		const installation = "lc_abcdefghijklmnop"
		c, marker, pair := newCommandUpdateTestFixture(t, installation)
		ctx := t.Context()
		makeClaim := func(operation, sequence string) update.StageClaim {
			document := update.Digest([]byte(sequence))
			return update.StageClaim{Installation: installation, Operation: operation, Maintenance: 7,
				Generation: "stable-" + sequence + "-" + document[:16], Document: document, Location: update.StageBuilder}
		}
		lone := makeClaim("update_aaaaaaaaaaaaaaaa", "2")
		claimed := makeClaim("update_bbbbbbbbbbbbbbbb", "3")
		unspent := makeClaim("update_cccccccccccccccc", "4")
		ticket := update.StageTicket{ID: "deletion", Operation: unspent.Operation,
			Digest: update.Digest([]byte("ticket object")), Claims: []update.StageClaim{claimed}}
		ticketDir := c.path("journal", "updates", "tickets")
		pending := filepath.Join(ticketDir, ".pending-7")
		loneFile := c.path("journal", "updates", lone.Operation, "claims", "builder.json")
		claimedFile := c.path("journal", "updates", claimed.Operation, "claims", "builder.json")
		ticketFile := filepath.Join(ticketDir, "ticket-"+ticket.ID+".json")
		absentFile := filepath.Join(ticketDir, "absent-"+ticket.ID+".json")
		consumedFile := filepath.Join(ticketDir, "consumed-"+ticket.ID+".json")
		for _, dir := range []string{ticketDir, filepath.Dir(loneFile), filepath.Dir(claimedFile), c.path("journal", "updates", unspent.Operation)} {
			updateHoldCheck(t, os.MkdirAll(dir, 0o700))
		}
		seedRecords := func() {
			updateHoldCheck(t, os.WriteFile(pending, nil, 0o600))
			stageClaimTestWriteJSON(t, loneFile, lone)
			stageClaimTestWriteJSON(t, claimedFile, claimed)
			stageClaimTestWriteJSON(t, ticketFile, ticket)
		}
		seedRecords()
		ticketBytes, err := json.Marshal(ticket)
		updateHoldCheck(t, err)
		sweep := update.StageObservation{Object: pending, Kind: update.StageWhole}
		loneAbsence := stageClaimTestAbsence(lone.Object(), "")
		ticketAbsence := stageClaimTestAbsence(claimed.Object(), ticket.ID)
		issue := update.StageObservation{Object: lone.Object(), Kind: update.StageWhole, TicketKind: update.StageAbsent, Digest: ticket.Digest}

		updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, installation, func(session trust.UpdateSession, _ trust.TrustState) error {
			var saved port.Local
			updateHoldCheck(t, c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
				saved = local
				if local.WriteStageClaim == nil || local.IssueStageTicket == nil || local.SettleStageTicket == nil ||
					local.SweepStageRecord == nil || local.ConsumeStageClaim == nil || local.AdvanceStageTicket == nil {
					t.Fatal("the command entrance omitted a stage record member")
				}
				before := updateHoldTree(t, c)
				if err := local.WriteStageClaim(ctx, unspent); err != errUpdateStageClaim {
					t.Fatalf("claim without a spent operation returned %v", err)
				}
				updateHoldUnchanged(t, c, before)
				if err := local.IssueStageTicket(ctx, []update.StageClaim{lone}, issue); err != errUpdateStageClaim {
					t.Fatalf("issue without a spent operation returned %v", err)
				}
				updateHoldUnchanged(t, c, before)
				if err := local.SweepStageRecord(ctx, pending, sweep); err != nil {
					t.Fatalf("sweep of the half-written ticket returned %v", err)
				}
				assertCommandStageTree(t, c, before, []string{pending}, nil)
				before = updateHoldTree(t, c)
				updateHoldCheck(t, local.ConsumeStageClaim(ctx, lone, loneAbsence))
				assertCommandStageTree(t, c, before, []string{loneFile}, nil)
				before = updateHoldTree(t, c)
				got, err := local.SettleStageTicket(ctx, claimed.Object())
				updateHoldCheck(t, err)
				want := update.StageMember{Claims: []update.StageClaim{claimed}, Ticket: &ticket, TicketDurable: true}
				if !reflect.DeepEqual(got, want) {
					t.Fatal("settle did not return the durable ticket and its claim")
				}
				updateHoldUnchanged(t, c, before)
				updateHoldCheck(t, local.AdvanceStageTicket(ctx, ticket.ID, ticketAbsence))
				marks := map[string]string{absentFile: string(ticketBytes), consumedFile: string(ticketBytes)}
				assertCommandStageTree(t, c, before, []string{claimedFile}, marks)
				before = updateHoldTree(t, c)
				updateHoldCheck(t, local.AdvanceStageTicket(ctx, ticket.ID, ticketAbsence))
				assertCommandStageTree(t, c, before, []string{ticketFile, absentFile, consumedFile}, nil)
				return nil
			}))

			seedRecords()
			updateHoldCheck(t, pair.RevalidatePair(ctx, c.cfg.Root))
			updateHoldCheck(t, session.HostSession.RevalidateHostSession(ctx, c.cfg.Root))
			for _, row := range []struct {
				name string
				call func() error
			}{
				{"closed-settle", func() error {
					_, err := saved.SettleStageTicket(ctx, claimed.Object())
					return err
				}},
				{"closed-sweep", func() error { return saved.SweepStageRecord(ctx, pending, sweep) }},
				{"closed-consume", func() error { return saved.ConsumeStageClaim(ctx, lone, loneAbsence) }},
				{"closed-advance", func() error { return saved.AdvanceStageTicket(ctx, ticket.ID, ticketAbsence) }},
			} {
				t.Run(row.name, func(t *testing.T) {
					before := updateHoldTree(t, c)
					if err := row.call(); err != errUpdateCommandUnavailable {
						t.Fatalf("stage member after command return: got %v, want %v", err, errUpdateCommandUnavailable)
					}
					updateHoldUnchanged(t, c, before)
				})
			}
			return nil
		}))
	})
	t.Run("work-canceled", func(t *testing.T) {
		c, marker, pair := newCommandUpdateTestFixture(t, "lc_abcdefghijklmnop")
		work, operation, _, endWork, _ := updateCancellationContexts(t)
		dir := c.path("journal", "updates", "tickets")
		pending := filepath.Join(dir, ".pending-7")
		updateHoldCheck(t, os.MkdirAll(dir, 0o700))
		updateHoldCheck(t, os.WriteFile(pending, nil, 0o600))
		updateHoldCheck(t, trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
			return c.WithCommandUpdate(operation, pair, marker, session.HostSession, func(local port.Local) error {
				originalSync := syncUpdateJournalDirectory
				defer func() { syncUpdateJournalDirectory = originalSync }()
				syncUpdateJournalDirectory = func(parent string) error {
					if parent == dir {
						stageClaimTestAbsent(t, pending)
						endWork()
					}
					return originalSync(parent)
				}
				before := updateHoldTree(t, c)
				if err := local.SweepStageRecord(work, pending, update.StageObservation{Object: pending, Kind: update.StageWhole}); err != context.Canceled {
					t.Fatalf("sweep canceled at the unlink's directory sync returned %v, want %v", err, context.Canceled)
				}
				assertCommandStageTree(t, c, before, []string{pending}, nil)
				members, err := local.ReadClaims(operation)
				updateHoldCheck(t, err)
				if len(members) != 0 {
					t.Fatal("the operation's fresh reading still saw the removed record")
				}
				return nil
			})
		}))
	})
}

func assertCommandStageTree(t *testing.T, c *Cell, before map[string]updateHoldTreeEntry, removed []string, added map[string]string) {
	t.Helper()
	after := updateHoldTree(t, c)
	allowParentTimes := func(path string) string {
		rel, err := filepath.Rel(filepath.Dir(c.cfg.Root), path)
		updateHoldCheck(t, err)
		parent := filepath.Dir(rel)
		dir := before[parent]
		dir.ctime, dir.mtime = after[parent].ctime, after[parent].mtime
		before[parent] = dir
		return rel
	}
	for _, path := range removed {
		delete(before, allowParentTimes(path))
	}
	for path, data := range added {
		before[allowParentTimes(path)] = updateHoldTreeEntry{mode: 0o600, data: data}
	}
	if !maps.Equal(before, after) {
		t.Fatal("staging changed the whole tree differently from the expected record transition")
	}
}

func TestCommandUpdateVolumeUsesHeldRoot(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "update_port_linux.go", nil, parser.SkipObjectResolution)
	updateHoldCheck(t, err)
	var holds, roots, operands []string
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			return node.Name.Name == "readCommandVolume"
		case *ast.AssignStmt:
			if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
				switch types.ExprString(node.Lhs[0]) {
				case "hold":
					holds = append(holds, types.ExprString(node.Rhs[0]))
				case "root":
					roots = append(roots, types.ExprString(node.Rhs[0]))
				}
			}
		case *ast.CallExpr:
			if types.ExprString(node.Fun) == "observeUpdateCapacityVolume" && len(node.Args) == 1 {
				operands = append(operands, types.ExprString(node.Args[0]))
			}
		}
		return true
	})
	if !reflect.DeepEqual(holds, []string{"s.store.hold"}) || !reflect.DeepEqual(roots, []string{"hold.directories[0]"}) ||
		!reflect.DeepEqual(operands, []string{"root"}) {
		t.Fatal("volume reader does not observe exactly the held root directory")
	}
}

const (
	commandAuthorityFirst  = "lc_abcdefghijklmnop"
	commandAuthoritySecond = "lc_bcdefghijklmnopq"
)

type commandAuthorityNilInstallation struct{}

func (*commandAuthorityNilInstallation) RevalidateInstallation(context.Context, string) error {
	return nil
}

type commandAuthorityNilContext struct{ context.Context }

func TestCommandUpdateAuthorityMissingArguments(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		type arguments struct {
			cell         *Cell
			ctx          context.Context
			pair         *UpdateHold
			installation port.Installation
			host         port.HostSession
			use          func(port.Local) error
		}
		for _, row := range []struct {
			name   string
			change func(*arguments)
		}{
			{"nil-cell", func(a *arguments) { a.cell = nil }},
			{"nil-context", func(a *arguments) { a.ctx = nil }},
			{"typed-nil-context", func(a *arguments) { a.ctx = (*commandAuthorityNilContext)(nil) }},
			{"nil-pair", func(a *arguments) { a.pair = nil }},
			{"nil-installation", func(a *arguments) { a.installation = nil }},
			{"typed-nil-installation", func(a *arguments) { a.installation = (*commandAuthorityNilInstallation)(nil) }},
			{"nil-host", func(a *arguments) { a.host = nil }},
			{"typed-nil-host", func(a *arguments) { a.host = updateColdTestHost(nil) }},
			{"nil-callback", func(a *arguments) { a.use = nil }},
			{"ended-context", func(a *arguments) { a.ctx = canceled }},
		} {
			t.Run(row.name, func(t *testing.T) {
				entries := 0
				entered := func(port.Local) error { entries++; return nil }
				args := arguments{c, ctx, pair, marker, session.HostSession, entered}
				row.change(&args)
				defer func() {
					if recovered := recover(); recovered != nil {
						t.Error("invalid arguments caused a panic")
					}
				}()
				err := args.cell.WithCommandUpdate(args.ctx, args.pair, args.installation, args.host, args.use)
				if err == nil || entries != 0 {
					t.Fatalf("invalid arguments returned %v and entered %d times", err, entries)
				}
				err = c.WithCommandUpdate(ctx, pair, marker, session.HostSession, entered)
				if err != nil || entries != 1 {
					t.Fatal("argument refusal disturbed the caller's live holds")
				}
			})
		}
		return nil
	}))
}

func TestCommandUpdateAuthorityForeignHolds(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, name := range []string{"installation", "pair", "host"} {
		t.Run(name, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			_, otherMarker, otherPair := newCommandUpdateTestFixture(t, commandAuthoritySecond)
			ctx := t.Context()
			callbackDone := errors.New("exchange checked")
			entries := 0
			attempt := func(heldMarker port.Installation, heldPair *UpdateHold, heldHost port.HostSession) error {
				err := c.WithCommandUpdate(ctx, heldPair, heldMarker, heldHost, func(port.Local) error {
					entries++
					return nil
				})
				if err == nil || entries != 0 {
					t.Fatalf("foreign %s returned %v and entered %d times", name, err, entries)
				}
				return callbackDone
			}
			err := trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				switch name {
				case "installation":
					return attempt(otherMarker, pair, session.HostSession)
				case "pair":
					return attempt(marker, otherPair, session.HostSession)
				default:
					return trust.WithUpdateSession(ctx, otherMarker, otherPair, otherMarker.ID(), func(other trust.UpdateSession, _ trust.TrustState) error {
						return attempt(marker, pair, other.HostSession)
					})
				}
			})
			if err != callbackDone {
				t.Fatalf("real writer session did not reach the exchange check: %v", err)
			}
		})
	}
}

func commandAuthorityExchange(t *testing.T, c *Cell, name string) func() {
	t.Helper()
	path := c.path(name)
	saved := c.path("saved-hold")
	data, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Rename(path, saved))
	updateHoldCheck(t, os.WriteFile(path, data, 0o600))
	return func() { updateHoldCheck(t, os.Rename(saved, path)) }
}

func TestCommandUpdateAuthorityEndedHolds(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, name := range []string{"closed-pair", "closed-session", updateHoldMarker, updateHoldOwnerFile, updateHoldRunFile} {
		t.Run(name, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			ctx := t.Context()
			entries := 0
			refuse := func(host port.HostSession) {
				t.Helper()
				err := c.WithCommandUpdate(ctx, pair, marker, host, func(port.Local) error { entries++; return nil })
				if err == nil || entries != 0 {
					t.Fatalf("ended hold returned %v and entered %d times", err, entries)
				}
			}
			var host port.HostSession
			callbackDone := errors.New("ended hold checked")
			err := trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				host = session.HostSession
				switch name {
				case "closed-session":
					return nil
				case "closed-pair":
					updateHoldCheck(t, pair.Close())
					refuse(host)
				default:
					restore := commandAuthorityExchange(t, c, name)
					refuse(host)
					restore()
					refuse(host)
				}
				return callbackDone
			})
			if name == "closed-session" {
				updateHoldCheck(t, err)
				refuse(host)
			} else if err != callbackDone {
				t.Fatalf("real writer session did not reach the ended-hold check: %v", err)
			}
		})
	}
}

func TestCommandUpdateAuthorityPublication(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, name := range []string{"attempted", "unproved-at-entry", "unproved-at-member"} {
		t.Run(name, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			ctx := t.Context()
			callbackDone := errors.New("publication checked")
			err := trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				markerChecks, entries := 0, 0
				checkMarker := updateStoreTestInstallation(func(ctx context.Context, root string) error {
					markerChecks++
					return marker.RevalidateInstallation(ctx, root)
				})
				pair.MarkPublicationAttempted()
				if name == "unproved-at-entry" {
					pair.MarkPublicationUnproved()
				}
				err := c.WithCommandUpdate(ctx, pair, checkMarker, session.HostSession, func(local port.Local) error {
					entries++
					if name == "unproved-at-member" {
						pair.MarkPublicationUnproved()
					}
					got, err := local.ReadVolume(ctx)
					if name == "attempted" {
						if err != nil || got.BlockSize == 0 {
							t.Fatal("an attempt ended the hold")
						}
					} else if err == nil || got != (port.Volume{}) || markerChecks != 1 {
						t.Fatal("member checked a hold or exposed an answer after publication became unproved")
					}
					return nil
				})
				switch name {
				case "attempted":
					if err != nil || entries != 1 || markerChecks != 4 {
						t.Fatalf("attempted publication returned %v with %d entries and %d marker checks", err, entries, markerChecks)
					}
				case "unproved-at-entry":
					if err == nil || entries != 0 || markerChecks != 0 {
						t.Fatal("unproved publication reached a command authority check")
					}
				default:
					if err == nil || entries != 1 || markerChecks != 1 {
						t.Fatal("scope returned success or revisited a hold after publication became unproved")
					}
				}
				return callbackDone
			})
			if err != callbackDone {
				t.Fatalf("real writer session did not reach the publication check: %v", err)
			}
		})
	}
}

func TestCommandUpdateAuthorityRecursiveWriter(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	callbackDone := errors.New("recursive writer refusal checked")
	err := trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, verifier trust.TrustState) error {
		return verifier.Update(func(*trust.StateSnapshot) error {
			entries := 0
			err := c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(port.Local) error { entries++; return nil })
			if err == nil || entries != 0 {
				t.Fatalf("busy writer returned %v and entered %d times", err, entries)
			}
			return callbackDone
		})
	})
	if err != callbackDone {
		t.Fatalf("real writer session did not reach the recursive check: %v", err)
	}
}

func TestCommandUpdateAuthorityRechecks(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, name := range []string{updateHoldMarker, updateHoldOwnerFile, updateHoldRunFile, updateHoldHostFile} {
		for _, phase := range []struct {
			name          string
			check         int
			callbackError bool
		}{
			{"before-read", 2, false},
			{"after-read", 3, false},
			{"final", 4, false},
			{"final-with-callback-error", 4, true},
		} {
			t.Run(name+"/"+phase.name, func(t *testing.T) {
				c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
				ctx := t.Context()
				callbackDone := errors.New("hold check reached")
				useError := errors.New("command callback error")
				err := trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
					checks, entries := 0, 0
					var restore func()
					checkMarker := updateStoreTestInstallation(func(ctx context.Context, root string) error {
						checks++
						if name != updateHoldHostFile && checks == phase.check {
							restore = commandAuthorityExchange(t, c, name)
						}
						return marker.RevalidateInstallation(ctx, root)
					})
					checkHost := updateColdTestHost(func(ctx context.Context, root string) error {
						if name == updateHoldHostFile && checks == phase.check {
							restore = commandAuthorityExchange(t, c, name)
						}
						return session.HostSession.RevalidateHostSession(ctx, root)
					})
					err := c.WithCommandUpdate(ctx, pair, checkMarker, checkHost, func(local port.Local) error {
						entries++
						got, err := local.ReadVolume(ctx)
						if phase.check < 4 {
							if err == nil || got != (port.Volume{}) || checks != phase.check || restore == nil {
								t.Fatalf("lost hold exposed volume or missed check %d after %d checks", phase.check, checks)
							}
							restore()
							restore = nil
							if answer, err := local.ReadPrefix(ctx); err == nil || !reflect.DeepEqual(answer, port.Prefix{}) || checks != phase.check {
								t.Fatal("returning the old name revived the callback or admitted a new reader")
							}
						} else if err != nil || got.BlockSize == 0 || checks != 3 {
							t.Fatal("read did not complete before the final-check cut")
						}
						if phase.callbackError {
							return useError
						}
						return nil
					})
					if restore != nil {
						restore()
					}
					if err == nil || entries != 1 || checks < phase.check {
						t.Fatalf("command did not refuse the lost hold at check %d after %d checks and %d entries", phase.check, checks, entries)
					}
					if phase.callbackError && !errors.Is(err, useError) {
						t.Fatal("the final recheck displaced the callback error")
					}
					return callbackDone
				})
				if err != callbackDone {
					t.Fatalf("real writer session did not reach the hold check: %v", err)
				}
			})
		}
	}
}

func TestCommandUpdateAuthorityStableStore(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, when := range []string{"first-check", "between-reads"} {
		t.Run(when, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			ctx := t.Context()
			path := c.path("manifest.json")
			manifest, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			var changed Manifest
			updateHoldCheck(t, json.Unmarshal(manifest, &changed))
			changed.CreatedAt = changed.CreatedAt.Add(time.Second)
			replacement, err := json.Marshal(changed)
			updateHoldCheck(t, err)

			updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				entries, checks := 0, 0
				checkMarker := updateStoreTestInstallation(func(ctx context.Context, root string) error {
					checks++
					if when == "first-check" && checks == 1 {
						updateHoldCheck(t, os.WriteFile(path, replacement, 0o600))
					}
					return marker.RevalidateInstallation(ctx, root)
				})
				err := c.WithCommandUpdate(ctx, pair, checkMarker, session.HostSession, func(local port.Local) error {
					entries++
					prefix, err := local.ReadPrefix(ctx)
					if err != nil || !prefix.Absent {
						t.Fatal("original store did not supply the first observation")
					}
					updateHoldCheck(t, os.WriteFile(path, replacement, 0o600))
					if volume, err := local.ReadVolume(ctx); err == nil || volume != (port.Volume{}) {
						t.Fatal("reader adopted the changed stable owner as a newly bound owner")
					}
					updateHoldCheck(t, os.WriteFile(path, manifest, 0o600))
					if claims, err := local.ReadClaims(ctx); err == nil || claims != nil {
						t.Fatal("restored owner revived the failed callback")
					}
					return nil
				})
				want := 1
				if when == "first-check" {
					want = 0
					updateHoldCheck(t, os.WriteFile(path, manifest, 0o600))
				}
				if err == nil || entries != want {
					t.Fatalf("stable owner change returned %v and entered %d times, want %d entrances", err, entries, want)
				}
				return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
					// A new invocation may bind the restored owner on the same pair.
					_, err := local.ReadPrefix(ctx)
					return err
				})
			}))
		})
	}
}

func TestCommandUpdateAuthorityLiveContexts(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	command, cancelCommand := context.WithCancel(ctx)
	t.Cleanup(cancelCommand)
	member, cancelMember := context.WithCancel(command)
	t.Cleanup(cancelMember)
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		var installationContexts, hostContexts []context.Context
		checkMarker := updateStoreTestInstallation(func(ctx context.Context, root string) error {
			installationContexts = append(installationContexts, ctx)
			return marker.RevalidateInstallation(ctx, root)
		})
		checkHost := updateColdTestHost(func(ctx context.Context, root string) error {
			hostContexts = append(hostContexts, ctx)
			return session.HostSession.RevalidateHostSession(ctx, root)
		})
		err := c.WithCommandUpdate(command, pair, checkMarker, checkHost, func(local port.Local) error {
			_, err := local.ReadPrefix(member)
			return err
		})
		if err != nil {
			t.Fatalf("the bound command did not supply a checked prefix: %v", err)
		}
		want := []context.Context{command, member, member, command}
		if !slices.Equal(installationContexts, want) || !slices.Equal(hostContexts, want) {
			t.Fatal("scope checks did not preserve the live command and member contexts")
		}
		return nil
	}))
}

func commandAuthorityReceive[T any](t *testing.T, ch <-chan T, activity string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", activity)
		var zero T
		return zero
	}
}

func TestCommandUpdateLifetime(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, exit := range []string{"success", "error", "panic"} {
		t.Run(exit, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
				other, otherMarker, otherPair := newCommandUpdateTestFixture(t, commandAuthoritySecond)
				ctx := t.Context()
				member, cancel := context.WithCancel(ctx)
				defer cancel()

				updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
					return trust.WithUpdateSession(ctx, otherMarker, otherPair, otherMarker.ID(), func(otherSession trust.UpdateSession, _ trust.TrustState) error {
						type readResult struct {
							answer port.Volume
							err    error
						}
						type commandResult struct {
							err       error
							recovered any
						}
						localReady := make(chan port.Local, 1)
						recursive := make(chan error, 1)
						blocked, release := make(chan struct{}), make(chan struct{})
						stopUse, leaving := make(chan struct{}), make(chan struct{})
						readDone := make(chan readResult, 1)
						commandDone := make(chan commandResult, 1)
						releaseReader := sync.OnceFunc(func() { close(release) })
						endUse := sync.OnceFunc(func() { close(stopUse) })
						defer releaseReader()
						defer endUse()

						var checks, commandChecks atomic.Int32
						var admitted port.Local
						checkHost := updateColdTestHost(func(checkCtx context.Context, root string) error {
							n := checks.Add(1)
							if checkCtx == ctx {
								commandChecks.Add(1)
							}
							if n == 2 {
								_, err := admitted.ReadPrefix(member)
								recursive <- err
								close(blocked)
								<-release
							}
							return session.HostSession.RevalidateHostSession(checkCtx, root)
						})
						callbackError := errors.New("command callback outcome")
						go func() {
							var result commandResult
							defer func() {
								result.recovered = recover()
								commandDone <- result
							}()
							result.err = c.WithCommandUpdate(ctx, pair, marker, checkHost, func(local port.Local) error {
								admitted = local
								localReady <- local
								go func() {
									answer, err := local.ReadVolume(member)
									readDone <- readResult{answer, err}
								}()
								defer close(leaving)
								<-stopUse
								switch exit {
								case "error":
									return callbackError
								case "panic":
									panic(callbackError)
								default:
									return nil
								}
							})
						}()

						local := commandAuthorityReceive(t, localReady, "the command callback")
						if err := commandAuthorityReceive(t, recursive, "recursive reader refusal"); err == nil {
							t.Fatal("recursive reader entered the scope")
						}
						commandAuthorityReceive(t, blocked, "the admitted reader's check")
						copied := local
						recovery := local.Recovery
						saved := local.ReadVolume
						refuseReads := func(wantChecks int32) {
							t.Helper()
							refused := make(chan bool, 1)
							go func() {
								volume, sameErr := local.ReadVolume(member)
								prefix, differentErr := local.ReadPrefix(member)
								claims, copiedErr := copied.ReadClaims(member)
								copiedPrefix, copiedRecoveryErr := recovery.ReadPrefix(member)
								otherVolume, copiedLocalErr := copied.ReadVolume(member)
								savedVolume, savedErr := saved(member)
								refused <- sameErr != nil && volume == (port.Volume{}) &&
									differentErr != nil && reflect.DeepEqual(prefix, port.Prefix{}) &&
									copiedErr != nil && claims == nil &&
									copiedRecoveryErr != nil && reflect.DeepEqual(copiedPrefix, port.Prefix{}) &&
									copiedLocalErr != nil && otherVolume == (port.Volume{}) &&
									savedErr != nil && savedVolume == (port.Volume{})
							}()
							if !commandAuthorityReceive(t, refused, "all forms of an additional reader") || checks.Load() != wantChecks {
								t.Fatal("an unavailable scope reached or exposed a reader through an escaped field")
							}
						}
						refuseEntry := func() {
							t.Helper()
							refused := make(chan bool, 1)
							go func() {
								entered := false
								err := c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(port.Local) error {
									entered = true
									return nil
								})
								refused <- err != nil && !entered
							}()
							if !commandAuthorityReceive(t, refused, "same-pair refusal") {
								t.Fatal("same-pair entry acquired the active callback reservation")
							}
						}
						refuseReads(2)
						refuseEntry()
						updateHoldCheck(t, other.WithCommandUpdate(ctx, otherPair, otherMarker, otherSession.HostSession, func(local port.Local) error {
							_, err := local.ReadVolume(ctx)
							return err
						}))

						endUse()
						commandAuthorityReceive(t, leaving, "the callback's exit")
						synctest.Wait()
						select {
						case <-commandDone:
							t.Fatal("command released the reservation before the admitted reader left")
						default:
						}
						if commandChecks.Load() != 1 {
							t.Fatal("final authority check ran before the admitted reader left")
						}
						refuseReads(2)
						refuseEntry()
						releaseReader()

						read := commandAuthorityReceive(t, readDone, "the overtaken reader")
						if read.err == nil || read.answer != (port.Volume{}) {
							t.Fatal("a reader overtaken by closure delivered a successful answer")
						}
						result := commandAuthorityReceive(t, commandDone, "the command to drain its reader")
						switch exit {
						case "success":
							if result.err != nil || result.recovered != nil {
								t.Fatal("successful callback did not end successfully")
							}
						case "error":
							if !errors.Is(result.err, callbackError) || result.recovered != nil {
								t.Fatal("command lost the callback error")
							}
						case "panic":
							if result.recovered != callbackError {
								t.Fatal("command lost the callback panic")
							}
						}
						if commandChecks.Load() != 2 {
							t.Fatal("command skipped the final authority check")
						}

						staleChecks := checks.Load()
						refuseReads(staleChecks)
						return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(fresh port.Local) error {
							refuseReads(staleChecks)
							entries := 0
							err := c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(port.Local) error {
								entries++
								return nil
							})
							if err == nil || entries != 0 {
								t.Fatal("callback recursively acquired the pair")
							}
							_, err = fresh.ReadVolume(ctx)
							return err
						})
					})
				}))
			})
		})
	}
}

func TestCommandUpdateLifetimeMemberPanic(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, stage := range []int{2, 3} {
		t.Run(strconv.Itoa(stage), func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			ctx := t.Context()
			updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				checks := 0
				panicValue := errors.New("panic in a member check")
				checkHost := updateColdTestHost(func(ctx context.Context, root string) error {
					checks++
					if checks == stage {
						panic(panicValue)
					}
					return session.HostSession.RevalidateHostSession(ctx, root)
				})
				var caught any
				done := make(chan error, 1)
				go func() {
					done <- c.WithCommandUpdate(ctx, pair, marker, checkHost, func(local port.Local) error {
						func() {
							defer func() { caught = recover() }()
							_, _ = local.ReadVolume(ctx)
						}()
						return nil
					})
				}()
				err := commandAuthorityReceive(t, done, "release of a panicking reader")
				if err == nil || caught != panicValue || checks != stage+1 {
					t.Fatal("panicking reader did not release its registration and preserve its panic")
				}
				return nil
			}))
		})
	}
}

func TestCommandUpdateAuthorityCanceledCommand(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	command, endCommand := context.WithCancel(ctx)
	defer endCommand()
	member, endMember := context.WithCancel(ctx)
	defer endMember()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		checks := 0
		checkHost := updateColdTestHost(func(ctx context.Context, root string) error {
			checks++
			return session.HostSession.RevalidateHostSession(ctx, root)
		})
		err := c.WithCommandUpdate(command, pair, marker, checkHost, func(local port.Local) error {
			endCommand()
			volume, err := local.ReadVolume(member)
			if !errors.Is(err, context.Canceled) || volume != (port.Volume{}) || checks != 1 {
				t.Fatal("an independent live member context kept a canceled command's reader alive")
			}
			return nil
		})
		if !errors.Is(err, context.Canceled) || checks != 1 {
			t.Fatal("canceled command did not report its cancellation at exit")
		}
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(local port.Local) error {
			_, err := local.ReadVolume(ctx)
			return err
		})
	}))
}

func TestCommandUpdateAuthorityReaderEntrance(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, row := range []struct {
		name, effect string
		cut, reads   int
	}{
		{"unbound", "success", 0, 0},
		{"before", "success", 1, 0},
		{"after", "success", 2, 1},
		{"after-reader-error", "error", 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			ctx := t.Context()
			callbackDone := errors.New("reader entrance checked")
			err := trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				checks, reads := 0, 0
				host := updateColdTestHost(func(ctx context.Context, root string) error {
					checks++
					if checks == row.cut {
						return errors.New("host check failed at the cut")
					}
					return session.HostSession.RevalidateHostSession(ctx, root)
				})
				store, err := newUpdateStore(ctx, c, pair)
				updateHoldCheck(t, err)
				store.installation = marker
				if row.cut != 0 {
					store, err = store.underUpdateColdSource(updateColdSource{
						cell: c, hold: pair, installationID: marker.ID(), hostSession: host,
					})
					updateHoldCheck(t, err)
				}
				scope := updateCommandScope{store: &store, ctx: ctx}
				err = scope.withCommandRead(ctx, func() error {
					reads++
					if row.effect == "error" {
						return errors.New("reader returned an error")
					}
					return nil
				})
				if err == nil || reads != row.reads || checks != row.cut {
					t.Fatalf("reader made %d entrances with %d checks, want %d entrances with %d checks", reads, checks, row.reads, row.cut)
				}
				return callbackDone
			})
			if err != callbackDone {
				t.Fatalf("real writer session did not reach the reader check: %v", err)
			}
		})
	}
}

func TestCommandUpdateAuthorityRefusesMissingInterfaceBeforePair(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, _, _ := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	other, marker, pair := newCommandUpdateTestFixture(t, commandAuthoritySecond)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		for _, row := range []struct {
			name         string
			installation port.Installation
			host         port.HostSession
		}{
			{"nil-installation", nil, session.HostSession},
			{"typed-nil-installation", (*commandAuthorityNilInstallation)(nil), session.HostSession},
			{"nil-host", marker, nil},
			{"typed-nil-host", marker, updateColdTestHost(nil)},
		} {
			t.Run(row.name, func(t *testing.T) {
				entered := false
				err := c.WithCommandUpdate(ctx, pair, row.installation, row.host, func(port.Local) error {
					entered = true
					return nil
				})
				if err == nil || entered {
					t.Fatal("invalid interface entered the command")
				}
				if pair.RevalidatePair(ctx, other.cfg.Root) != nil {
					t.Fatal("interface refusal revalidated and invalidated the foreign pair")
				}
			})
		}
		return nil
	}))
}

func TestCommandUpdateLifetimeBusyPairMutex(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, trust.WithUpdateSession(ctx, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		return c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(port.Local) error {
			refused := make(chan bool, 1)
			pair.mu.Lock()
			go func() {
				entered := false
				err := c.WithCommandUpdate(ctx, pair, marker, session.HostSession, func(port.Local) error {
					entered = true
					return nil
				})
				refused <- err != nil && !entered
			}()
			select {
			case result := <-refused:
				pair.mu.Unlock()
				if !result {
					t.Fatal("second command acquired the occupied pair")
				}
			case <-time.After(time.Second):
				pair.mu.Unlock()
				commandAuthorityReceive(t, refused, "cleanup of the blocked entry")
				t.Fatal("second command waited on the busy pair mutex")
			}
			return nil
		})
	}))
}

func TestCommandUpdateCarriedCancellation(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, row := range []struct {
		name                                             string
		endWork, loseHold, endOperation, operationParent bool
	}{
		{name: "member"},
		{name: "work", endWork: true},
		{name: "member-lost-hold", loseHold: true},
		{name: "work-lost-hold", endWork: true, loseHold: true},
		{name: "operation-end", endOperation: true},
		{name: "operation-parent-end", endOperation: true, operationParent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, marker, pair := newCommandUpdateTestFixture(t, commandAuthorityFirst)
			work, operation, held, endWork, endOperation := updateCancellationContexts(t)
			var contexts []context.Context
			var restore func()
			lost := row.loseHold || row.endOperation
			err := trust.WithUpdateSession(held, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
				host := updateColdTestHost(func(ctx context.Context, root string) error {
					contexts = append(contexts, ctx)
					return session.HostSession.RevalidateHostSession(ctx, root)
				})
				command := work
				if row.operationParent {
					command = operation
				}
				return c.WithCommandUpdate(command, pair, marker, host, func(local port.Local) error {
					first, err := local.ReadPrefix(work)
					updateHoldCheck(t, err)
					member := expiredUpdateStep(work, t)
					if row.endWork {
						endWork()
						member = work
					}
					if row.endOperation {
						endOperation()
					}
					if row.loseHold {
						restore = commandAuthorityExchange(t, c, updateHoldRunFile)
					}
					got, err := local.ReadPrefix(member)
					want := member.Err()
					if lost {
						want = errUpdateStoreScope
					}
					if !reflect.DeepEqual(got, port.Prefix{}) || err != want {
						t.Fatalf("ended read returned answer = %v and error %v, want %v", !reflect.DeepEqual(got, port.Prefix{}), err, want)
					}
					got, err = local.ReadPrefix(operation)
					if lost {
						if !reflect.DeepEqual(got, port.Prefix{}) || err != errUpdateCommandUnavailable {
							t.Fatalf("member reopened failed command scope: %v", err)
						}
					} else if err != nil || !reflect.DeepEqual(first, got) {
						t.Fatalf("canceled member prevented the same-scope reread: %v", err)
					}
					return nil
				})
			})
			if restore != nil {
				restore()
			}
			if (err != nil) != lost {
				t.Fatalf("closing scope returned %v, want failure = %v", err, lost)
			}
			if len(contexts) < 3 || slices.ContainsFunc(contexts, func(ctx context.Context) bool { return ctx != held }) {
				t.Fatal("command scope revalidation did not use the underlying operation context")
			}
		})
	}
}

func TestCommandUpdateCarriedPostReadCheck(t *testing.T) {
	for _, row := range []string{"work-canceled", "hold-lost"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			work, operation, held, endWork, _ := updateCancellationContexts(t)
			s.cold = &updateColdSource{cell: s.cell, hold: s.hold, installationID: s.scope.InstallationID,
				hostSession: updateColdTestHost(func(ctx context.Context, _ string) error {
					if ctx != held {
						t.Fatal("post-read check did not receive operation context")
					}
					return nil
				}),
			}
			scope := updateCommandScope{store: &s, ctx: work}
			want := error(context.Canceled)
			if row == "hold-lost" {
				want = errUpdateStoreScope
			}
			var restore func()
			err := scope.withCommandRead(work, func() error {
				endWork()
				if row == "hold-lost" {
					restore = commandAuthorityExchange(t, s.cell, updateHoldRunFile)
				}
				return nil
			})
			if restore != nil {
				restore()
			}
			if err != want {
				t.Fatalf("post-read error = %v, want %v", err, want)
			}
			entered := false
			err = scope.withCommandRead(operation, func() error { entered = true; return nil })
			if row == "hold-lost" && (err != errUpdateCommandUnavailable || entered) || row != "hold-lost" && (err != nil || !entered) {
				t.Fatalf("post-cut read entered = %v, error = %v", entered, err)
			}
		})
	}
}
