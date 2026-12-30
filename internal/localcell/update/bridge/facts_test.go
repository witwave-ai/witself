//go:build linux

package bridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	factsID        = "lc_abcdefghijklmnop"
	factsOperation = "update_aaaaaaaaaaaaaaaa"
	factsOlder     = "update_bbbbbbbbbbbbbbbb"
)

func requireFacts(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func factsTree(t *testing.T) (string, *localcell.Cell) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("installation records require a non-root user")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	parent, err := filepath.EvalSymlinks(t.TempDir())
	requireFacts(t, err)
	root := filepath.Join(parent, "cell")
	requireFacts(t, trust.CreateInstallation(t.Context(), root, factsID))
	requireFacts(t, os.Mkdir(filepath.Join(root, "run"), 0o700))
	for _, path := range []string{".owner.lock", "run/operation.lock"} {
		requireFacts(t, os.WriteFile(filepath.Join(root, path), nil, 0o600))
	}
	cell, err := localcell.New(localcell.Config{Root: root})
	requireFacts(t, err)
	return root, cell
}

func factsHost(t *testing.T, root string, cell *localcell.Cell, work func(trust.UpdateObservation)) {
	t.Helper()
	places := trust.InstallationFenceLocations(root)
	place := places[len(places)-1]
	host, err := lockfile.AcquireExisting(t.Context(), place.Dir, place.Name)
	requireFacts(t, err)
	defer func() { requireFacts(t, host.Close()) }()
	pair, err := cell.HoldUpdateForStart(t.Context())
	requireFacts(t, err)
	defer func() { requireFacts(t, pair.Close()) }()
	requireFacts(t, trust.WithUpdateHost(t.Context(), host, pair, root, factsID,
		func(observation trust.UpdateObservation, _ func(trust.HandoffJournal) error, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) error {
			work(observation)
			return nil
		}))
}

func factsSelector() update.NextFacts {
	return update.NextFacts{
		Mark: update.NextAbsent, Operation: update.NextOpen, Prefix: update.NextExact, Suffix: update.NextAbsent,
		Fence: update.NextFenceExact, Selection: update.NextUntouched, Events: 1,
		Admission: update.NextExact, Reserve: update.NextAbsent, Abort: update.NextAbsent,
		TerminalAbort: update.NextAbsent, TerminalForward: update.NextAbsent,
		Layout: update.NextSourceLayout, LayoutDurable: update.NextExact, Manifest: update.NextOriginal,
		Reference: update.NextOriginal, ReferenceDurable: update.NextExact, Claims: update.NextExact,
		Programs: update.NextDeparted, Candidate: update.NextNoCandidate, Disposal: update.NextNoDisposal,
		Entry: update.NextOriginal, Binding: update.NextOriginal, Asker: update.NextCommand,
	}
}

func factsHandoff(t *testing.T, meaning update.HandoffMeaning, prestaged bool, root string) (HandoffPlan, HandoffEvidence) {
	t.Helper()
	plan, journal, evidence := bridgeFixtureAt(meaning, prestaged, root)
	var err error
	source := trust.HandoffPredecessor{Generation: plan.Source, Revision: plan.Old.Generations[plan.Source].Revision}
	binding := update.BindingCommitment(evidence.Binding)
	switch meaning {
	case update.HandoffOwnStaged:
		journal, err = trust.HandoffUpdateStage(plan.Old, plan.Target, plan.TargetAnchor)
	case update.HandoffActivating:
		_, prior, _ := bridgeFixtureAt(update.HandoffOwnStaged, false, root)
		journal, err = trust.HandoffUpdateIntent(prior, source, plan.Target, binding)
	case update.HandoffFaulted:
		_, prior, _ := bridgeFixtureAt(update.HandoffActivating, false, root)
		journal, err = trust.HandoffUpdateFault(prior, source, plan.Target, binding)
	case update.HandoffCommitted:
		_, prior, _ := bridgeFixtureAt(update.HandoffActivating, false, root)
		journal, err = trust.HandoffUpdateCommit(prior, source, plan.Target, binding, root, *evidence.Receipt, evidence.Target)
	}
	requireFacts(t, err)
	evidence.Trust.FormatVersion = 1
	evidence.Trust.Releases = map[string]trust.ReleaseRecord{}
	state, err := json.Marshal(evidence.Trust)
	requireFacts(t, err)
	requireFacts(t, os.WriteFile(filepath.Join(root, "trust", "trust-state.json"), state, 0o600))
	image, err := trust.HandoffCanonical(journal)
	requireFacts(t, err)
	requireFacts(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), []byte(image), 0o600))
	return plan, evidence
}

func TestSelectionFactsFromSettledHandoff(t *testing.T) {
	for _, row := range []struct {
		name      string
		meaning   update.HandoffMeaning
		prestaged bool
		count     uint64
		want      update.NextSelection
		step      update.NextStep
		reason    Reason
	}{
		{"07/untouched", update.HandoffOld, false, 0, update.NextUntouched, update.NextRecordAbort, ""},
		{"11/prestaged", update.HandoffPreStaged, true, 9, update.NextPrestaged, update.NextRecordAbort, ""},
		{"19/staged", update.HandoffOwnStaged, false, 9, update.NextStaged, update.NextRecordAbort, ""},
		{"24/intent", update.HandoffActivating, false, 16, update.NextIntent, update.NextHold, ""},
		{"25/discard", update.HandoffFaulted, false, 16, update.NextDiscarded, update.NextRecordAbort, ""},
		{"26/commit", update.HandoffCommitted, false, 16, update.NextCommit, update.NextAppendCommit, ""},
		{"49/refused", update.HandoffOwnStaged, false, 8, update.NextOtherSelection, update.NextHold, RefusedProgress},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, cell := factsTree(t)
			plan, evidence := factsHandoff(t, row.meaning, row.prestaged, root)
			evidence.Count = row.count
			factsHost(t, root, cell, func(observation trust.UpdateObservation) {
				settlement := observation.SettleHandoff()
				requireFacts(t, settlement.FirstError)
				got, reason := Selection(plan, observation, evidence, settlement)
				if got != row.want || reason != row.reason {
					t.Fatalf("selection = %q (%q), want %q (%q)", got, reason, row.want, row.reason)
				}
				facts := factsSelector()
				facts.Selection, facts.Events = got, update.NextCount(row.count+1)
				if row.meaning == update.HandoffCommitted {
					facts.Candidate = update.NextClean
				}
				if step, why := update.NextUpdateStep(facts); step != row.step {
					t.Fatalf("selector step = %d (%q), want %d", step, why, row.step)
				}
			})
		})
	}
}

func TestSelectionFactsRequireSettlement(t *testing.T) {
	root, cell := factsTree(t)
	plan, evidence := factsHandoff(t, update.HandoffOld, false, root)
	factsHost(t, root, cell, func(observation trust.UpdateObservation) {
		settlement := observation.SettleHandoff()
		requireFacts(t, settlement.FirstError)
		for _, row := range []struct {
			name   string
			change func(*trust.UpdateHandoffSettlement)
		}{
			{"missing", func(s *trust.UpdateHandoffSettlement) { *s = trust.UpdateHandoffSettlement{} }},
			{"incomplete", func(s *trust.UpdateHandoffSettlement) { s.Stages.ParentSynced = false }},
			{"other bytes", func(s *trust.UpdateHandoffSettlement) { s.Prior[0] ^= 1 }},
			{"other record", func(s *trust.UpdateHandoffSettlement) { s.Record = trust.UpdatePublicationTrustState }},
		} {
			t.Run(row.name, func(t *testing.T) {
				weak := settlement
				row.change(&weak)
				got, why := Selection(plan, observation, evidence, weak)
				if got != "" || why != RefusedSettlement {
					t.Fatalf("inconclusive settlement yielded %q (%q)", got, why)
				}
				facts := factsSelector()
				facts.Selection = got
				if step, reason := update.NextUpdateStep(facts); step != update.NextUnfinished || reason != "handoff selection" {
					t.Fatalf("selector step = %d (%q), want unfinished (handoff selection)", step, reason)
				}
			})
		}
	})
}

func factsClaim(location update.StageLocation, operation, digit string) update.StageClaim {
	return update.StageClaim{Installation: factsID, Operation: operation, Maintenance: 2,
		Generation: "stable-2-" + strings.Repeat(digit, 16), Document: strings.Repeat(digit, 64), Location: location}
}

type claimFactRow struct {
	name                                          string
	ownBuilder, olderBuilder, introduced, foreign bool
	builderSync, originalSync, otherParentSync    bool
	want                                          update.NextProof
	step                                          update.NextStep
}

func TestClaimsFactsFromStagingTree(t *testing.T) {
	for _, row := range []claimFactRow{
		{name: "11/no claims", want: update.NextExact, step: update.NextPublishAbortTerminal},
		{name: "13/recognized residue", want: update.NextExact, step: update.NextPublishAbortTerminal},
		{name: "14/synced retained builder", ownBuilder: true, builderSync: true, want: update.NextExact, step: update.NextPublishAbortTerminal},
		{name: "17a/visible builder unsynced", ownBuilder: true, want: update.NextUnsynced, step: update.NextSyncClaims},
		{name: "18a/absent introduced unsynced", introduced: true, want: update.NextUnsynced, step: update.NextSyncClaims},
		{name: "18a/original parent only", introduced: true, originalSync: true, want: update.NextUnsynced, step: update.NextSyncClaims},
		{name: "18a/other parent only", introduced: true, otherParentSync: true, want: update.NextUnsynced, step: update.NextSyncClaims},
		{name: "41/consumable own", introduced: true, originalSync: true, otherParentSync: true, want: update.NextPending, step: update.NextSettleClaims},
		{name: "41a/older object retained", olderBuilder: true, want: update.NextExact, step: update.NextPublishAbortTerminal},
		{name: "41a/older object and consumable own", olderBuilder: true, introduced: true, originalSync: true, otherParentSync: true, want: update.NextPending, step: update.NextSettleClaims},
		{name: "17a/unsynced wins over pending", ownBuilder: true, introduced: true, originalSync: true, otherParentSync: true, want: update.NextUnsynced, step: update.NextSyncClaims},
		{name: "49/unexplained object", foreign: true, ownBuilder: true, introduced: true, originalSync: true, otherParentSync: true, want: update.NextOther, step: update.NextHold},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, cell := factsTree(t)
			stageFacts(t, row, root, cell, func(members map[string]update.StageMember, observations map[string]update.StageObservation) {
				got := Claims(factsOperation, members, observations)
				if got != row.want {
					t.Fatalf("claims = %d, want %d", got, row.want)
				}
				facts := factsSelector()
				facts.Claims, facts.Abort, facts.Disposal = got, update.NextExact, update.NextDisposalComplete
				if step, reason := update.NextUpdateStep(facts); step != row.step {
					t.Fatalf("selector step = %d (%q), want %d", step, reason, row.step)
				}
			})
		})
	}
}

func stageFacts(t *testing.T, row claimFactRow, root string, cell *localcell.Cell, work func(map[string]update.StageMember, map[string]update.StageObservation)) {
	t.Helper()
	marker, err := trust.HoldInstallation(t.Context(), root)
	requireFacts(t, err)
	t.Cleanup(func() { requireFacts(t, marker.Close()) })
	pair, err := cell.HoldUpdate(t.Context())
	requireFacts(t, err)
	t.Cleanup(func() { requireFacts(t, pair.Close()) })
	members := map[string]update.StageMember{}
	operations := []string{factsOperation, factsOlder}
	builder := factsClaim(update.StageBuilder, factsOperation, "2")
	older := factsClaim(update.StageBuilder, factsOlder, "3")
	introduced := factsClaim(update.StageIntroduced, factsOperation, "4")
	for _, pick := range []struct {
		claim             update.StageClaim
		present, selected bool
	}{
		{builder, true, row.ownBuilder}, {older, true, row.olderBuilder}, {introduced, false, row.introduced},
	} {
		if !pick.selected {
			continue
		}
		members[pick.claim.Object()] = update.StageMember{Claims: []update.StageClaim{pick.claim}}
		if pick.present {
			requireFacts(t, os.MkdirAll(filepath.Join(root, "journal", "updates", pick.claim.Operation, "build", pick.claim.Generation), 0o700))
		}
	}
	if row.foreign {
		requireFacts(t, os.WriteFile(filepath.Join(root, "payload", "unowned"), []byte("foreign"), 0o600))
	}
	if strings.Contains(row.name, "recognized residue") {
		requireFacts(t, os.WriteFile(filepath.Join(root, "payload", ".handoff-tmp-12"), []byte("pending"), 0o600))
	}
	builderParent := filepath.Join(root, "journal", "updates", factsOperation, "build")
	requireFacts(t, os.MkdirAll(builderParent, 0o700))
	requireFacts(t, trust.WithUpdateSession(t.Context(), marker, pair, factsID, func(session trust.UpdateSession, _ trust.TrustState) error {
		before, err := session.ObserveStages(operations, members)
		if err != nil {
			return err
		}
		// Supply the two real syncs independently from the inspection of names.
		for _, parent := range []struct {
			path string
			sync bool
		}{
			{builderParent, row.builderSync || row.otherParentSync},
			{filepath.Join(root, "payload"), row.builderSync || row.originalSync},
		} {
			if parent.sync {
				dir, err := os.Open(parent.path)
				requireFacts(t, err)
				syncErr := dir.Sync()
				requireFacts(t, dir.Close())
				requireFacts(t, syncErr)
			}
		}
		observations, err := session.ObserveStages(operations, members)
		if err != nil {
			return err
		}
		if !maps.Equal(before, observations) {
			t.Fatal("staging observation changed between the two reads")
		}
		for _, proof := range []struct {
			claim            update.StageClaim
			original, second bool
		}{
			{builder, row.builderSync, row.builderSync}, {introduced, row.originalSync, row.otherParentSync},
		} {
			name := proof.claim.Object()
			if observed, ok := observations[name]; ok {
				observed.OriginalSynced, observed.TicketSynced = proof.original, proof.second
				observations[name] = observed
			}
		}
		work(members, observations)
		return nil
	}))
}

func stageFactsGeneration(t *testing.T, root string) trust.Generation {
	t.Helper()
	fixtures := filepath.Join("..", "..", "trust", "testdata")
	read := func(kind, name string) []byte {
		b, err := os.ReadFile(filepath.Join(fixtures, kind, name))
		requireFacts(t, err)
		return b
	}
	keyPEM, _ := pem.Decode(read("keys", "TEST-ONLY-root-a.public.pem"))
	if keyPEM == nil {
		t.Fatal("public vector root is missing")
	}
	parsed, err := x509.ParsePKIXPublicKey(keyPEM.Bytes)
	requireFacts(t, err)
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		t.Fatal("public vector root is not RSA")
	}
	public, err := trust.PublicKeyFromRSA(key)
	requireFacts(t, err)
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	state := trust.NewMemoryState()
	v := trust.NewVerifier(trust.Options{Roots: []trust.PublicKey{public}, State: state, Clock: clock, OS: "linux", Arch: "amd64"})
	vectors := func(name string) []byte { return read("vectors", name) }
	if out := v.VerifyDelegation(vectors("setup-delegation.json"), vectors("setup-delegation.json.sig.json")); !out.Accepted {
		t.Fatalf("delegation refused: %s", out.Reason)
	}
	set := trust.VerifiedSet{Document: vectors("positive-built-dist.json"), Envelope: vectors("positive-built-dist.json.sig.json")}
	document, err := trust.ParseComponentSet(set.Document)
	requireFacts(t, err)
	components := document.Platforms[0].Components
	if out := v.AcceptSet(set.Document, set.Envelope, components); !out.Accepted {
		t.Fatalf("set refused: %s", out.Reason)
	}
	archiveRoot := t.TempDir()
	archives := make(map[string]string)
	for _, c := range components {
		var b bytes.Buffer
		gz, err := gzip.NewWriterLevel(&b, gzip.NoCompression)
		requireFacts(t, err)
		gz.ModTime, gz.OS = time.Unix(0, 0).UTC(), 255
		tw := tar.NewWriter(gz)
		requireFacts(t, tw.WriteHeader(&tar.Header{Name: c.Inventory[0].Path, Mode: 0o755, Size: 4, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, ModTime: time.Unix(0, 0).UTC()}))
		_, err = tw.Write([]byte("data"))
		requireFacts(t, err)
		requireFacts(t, tw.Close())
		requireFacts(t, gz.Close())
		file := filepath.Join(archiveRoot, c.Archive.Name)
		requireFacts(t, os.WriteFile(file, b.Bytes(), 0o600))
		archives[c.Role] = file
	}
	journalPath := filepath.Join(root, "payload", "handoff.json")
	before, err := os.ReadFile(journalPath)
	requireFacts(t, err)
	generation, err := trust.StageGeneration(t.Context(), v, state, set, components, archives, root)
	requireFacts(t, err)
	// Model the cut after introduction and before staging the journal row.
	requireFacts(t, os.WriteFile(journalPath, before, 0o600))
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
	return generation
}

func TestClaimsFactsPreserveOlderTicketCuts(t *testing.T) {
	for _, row := range []struct {
		name string
		form update.StageForm
	}{
		{"12/ticket before its move", update.StageWT},
		{"12/ticket after its move", update.StageWX},
		{"12a/ticket absence visible", update.StageWA},
		{"12b/ticket absence durable", update.StageWS},
		{"12c/claims already consumed", update.StageWC},
		{"12e/rowless whole generation", update.StageWR},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, cell := factsTree(t)
			generation := stageFactsGeneration(t, root)
			claim := update.StageClaim{Installation: factsID, Operation: factsOlder, Maintenance: 2,
				Generation: generation.Name, Document: generation.ManifestDigest, Location: update.StageIntroduced}
			object := claim.Object()
			members := map[string]update.StageMember{object: {Claims: []update.StageClaim{claim}}}
			operations := []string{factsOperation, factsOlder}
			marker, err := trust.HoldInstallation(t.Context(), root)
			requireFacts(t, err)
			defer func() { requireFacts(t, marker.Close()) }()
			pair, err := cell.HoldUpdate(t.Context())
			requireFacts(t, err)
			defer func() { requireFacts(t, pair.Close()) }()
			requireFacts(t, trust.WithUpdateSession(t.Context(), marker, pair, factsID, func(session trust.UpdateSession, _ trust.TrustState) error {
				observations, err := session.ObserveStages(operations, members)
				if err != nil {
					return err
				}
				if row.form != update.StageWR {
					ticket := &update.StageTicket{Claims: []update.StageClaim{claim}, ID: "update_cccccccccccccccc",
						Operation: factsOperation, Digest: observations[object].Digest}
					member := update.StageMember{Ticket: ticket, TicketDurable: true, Claims: ticket.Claims}
					slot := filepath.Join(root, "journal", "updates", ticket.SweepPlace())
					payload := filepath.Join(root, "payload")
					requireFacts(t, os.MkdirAll(filepath.Dir(slot), 0o700))
					if row.form != update.StageWT {
						source := filepath.Join(payload, object)
						requireFacts(t, os.Chmod(source, 0o700))
						requireFacts(t, os.Rename(source, slot))
					}
					if row.form == update.StageWA || row.form == update.StageWS || row.form == update.StageWC {
						requireFacts(t, filepath.WalkDir(slot, func(path string, entry os.DirEntry, err error) error {
							if err == nil && entry.IsDir() {
								return os.Chmod(path, 0o700)
							}
							return err
						}))
						requireFacts(t, os.RemoveAll(slot))
					}
					synced := row.form == update.StageWS || row.form == update.StageWC
					if synced {
						for _, path := range []string{payload, filepath.Dir(slot)} {
							dir, err := os.Open(path)
							requireFacts(t, err)
							syncErr := dir.Sync()
							requireFacts(t, dir.Close())
							requireFacts(t, syncErr)
						}
					}
					if row.form == update.StageWC {
						member.Claims, member.Consumed, member.Absent = nil, true, true
					}
					members[object] = member
					observations, err = session.ObserveStages(operations, members)
					if err != nil {
						return err
					}
					obs := observations[object]
					obs.OriginalSynced, obs.TicketSynced = synced, synced
					observations[object] = obs
				}
				if form, step := update.ClassifyStageClaim(members[object], observations[object], true); form != row.form || step != update.StageKeep {
					t.Fatalf("older fixture gave form %d and step %d, want %d and keep", form, step, row.form)
				}
				if got := Claims(factsOperation, members, observations); got != update.NextExact {
					t.Fatalf("older claim blocked abort: %d", got)
				}
				facts := factsSelector()
				facts.Claims, facts.Abort, facts.Disposal = Claims(factsOperation, members, observations), update.NextExact, update.NextDisposalComplete
				if step, reason := update.NextUpdateStep(facts); step != update.NextPublishAbortTerminal {
					t.Fatalf("preserved older claim led to %d (%q)", step, reason)
				}
				return nil
			}))
		})
	}
}
