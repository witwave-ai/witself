//go:build linux

package bridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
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

func factsHost(t *testing.T, root string, cell *localcell.Cell, work func(trust.UpdateObservation, func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence)) {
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
		func(observation trust.UpdateObservation, _ func(trust.HandoffJournal) error, settle func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) error {
			work(observation, settle)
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
		Reference: update.NextOriginal, ReferenceDurable: update.NextExact,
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
			factsHost(t, root, cell, func(observation trust.UpdateObservation, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) {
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
	factsHost(t, root, cell, func(observation trust.UpdateObservation, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) {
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

func stageFactsGeneration(t *testing.T, root string) (trust.Generation, trust.HandoffRecord) {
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
	journal, err := trust.InspectHandoff(t.Context(), root)
	requireFacts(t, err)
	// The caller places the generation in staging or keeps its published row.
	requireFacts(t, os.WriteFile(journalPath, before, 0o600))
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
	return generation, journal.Generations[generation.Name]
}

func factsCommand(t *testing.T, root string, cell *localcell.Cell, work func(trust.UpdateSession)) {
	t.Helper()
	marker, err := trust.HoldInstallation(t.Context(), root)
	requireFacts(t, err)
	defer func() { requireFacts(t, marker.Close()) }()
	pair, err := cell.HoldUpdate(t.Context())
	requireFacts(t, err)
	defer func() { requireFacts(t, pair.Close()) }()
	requireFacts(t, trust.WithUpdateSession(t.Context(), marker, pair, factsID, func(session trust.UpdateSession, _ trust.TrustState) error {
		work(session)
		return nil
	}))
}

func factsStageClaim(operation string, location update.StageLocation, g trust.Generation) update.StageClaim {
	return update.StageClaim{Installation: factsID, Operation: operation, Maintenance: 2,
		Generation: g.Name, Document: g.ManifestDigest, Location: location}
}

func factsDiskWrite(t *testing.T, root, name string, raw []byte) {
	t.Helper()
	path := filepath.Join(root, name)
	requireFacts(t, os.MkdirAll(filepath.Dir(path), 0o700))
	requireFacts(t, os.WriteFile(path, raw, 0o600))
}

func factsDiskJSON(t *testing.T, root, name string, record any) {
	t.Helper()
	raw, err := json.Marshal(record)
	requireFacts(t, err)
	factsDiskWrite(t, root, name, raw)
}

func factsClaimName(c update.StageClaim) string {
	name := "builder.json"
	if c.Location == update.StageIntroduced {
		name = "introduced.json"
	}
	return filepath.Join("journal", "updates", c.Operation, "claims", name)
}

func factsPlace(c update.StageClaim) string {
	if c.Location == update.StageBuilder {
		return filepath.Join("journal", "updates", c.Operation, "build", c.Generation)
	}
	return filepath.Join("payload", c.Generation)
}

func factsCopyTree(t *testing.T, source, destination string, mode os.FileMode) {
	t.Helper()
	requireFacts(t, filepath.WalkDir(source, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, name)
		if err != nil {
			return err
		}
		to := filepath.Join(destination, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(to, 0o700)
		}
		body, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(to, body, info.Mode().Perm())
	}))
	requireFacts(t, os.Chmod(destination, mode))
}

func factsRemoveTree(t *testing.T, path string) {
	t.Helper()
	requireFacts(t, filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			return os.Chmod(name, 0o700)
		}
		return err
	}))
	requireFacts(t, os.RemoveAll(path))
}

type stageDiskForm struct {
	name     string
	location update.StageLocation
	kind     update.StageObject
	mode     os.FileMode
}

func factsBuildStageForm(t *testing.T, root string, g trust.Generation, operation string, row stageDiskForm) {
	t.Helper()
	claim := factsStageClaim(operation, row.location, g)
	factsDiskJSON(t, root, factsClaimName(claim), claim)
	place := filepath.Join(root, factsPlace(claim))
	final := filepath.Join(root, "payload", g.Name)
	switch {
	case row.kind == update.StageWhole && row.location == update.StageBuilder:
		factsCopyTree(t, final, place, row.mode)
	case row.kind == update.StageWhole:
		requireFacts(t, os.Chmod(place, row.mode))
	case row.kind == update.StagePartial:
		factsDiskWrite(t, root, filepath.Join(factsPlace(claim), "app", "bin", "part"), []byte("partial bytes"))
		requireFacts(t, os.Chmod(place, row.mode))
	case row.mode != 0:
		requireFacts(t, os.MkdirAll(place, row.mode))
	}
	if row.location != update.StageIntroduced || row.kind != update.StageWhole {
		factsRemoveTree(t, final)
	}
}

func TestAbortLeavesStagingTree(t *testing.T) {
	rows := []stageDiskForm{
		{"absent_builder", update.StageBuilder, update.StageAbsent, 0},
		{"empty_builder", update.StageBuilder, update.StageAbsent, 0o700},
		{"partial_builder_0700", update.StageBuilder, update.StagePartial, 0o700},
		{"partial_builder_0500", update.StageBuilder, update.StagePartial, 0o500},
		{"whole_builder_0700", update.StageBuilder, update.StageWhole, 0o700},
		{"whole_builder_0500", update.StageBuilder, update.StageWhole, 0o500},
		{"empty_introduced_claim", update.StageIntroduced, update.StageAbsent, 0},
		{"whole_introduction_0700", update.StageIntroduced, update.StageWhole, 0o700},
		{"whole_introduction_0500", update.StageIntroduced, update.StageWhole, 0o500},
	}
	for _, owner := range []struct{ name, operation string }{{"own", factsOperation}, {"older", factsOlder}} {
		for _, row := range rows {
			t.Run(owner.name+"/"+row.name, func(t *testing.T) {
				root, cell := factsTree(t)
				g, _ := stageFactsGeneration(t, root)
				factsBuildStageForm(t, root, g, owner.operation, row)
				plan, evidence := factsHandoff(t, update.HandoffOld, false, root)
				testAbortCarriers(t, root, cell, plan, evidence)
				if row.location == update.StageIntroduced {
					t.Run("with_builder_claim", func(t *testing.T) {
						builder := factsStageClaim(factsOperation, update.StageBuilder, g)
						path := factsClaimName(builder)
						factsDiskJSON(t, root, path, builder)
						if row.kind == update.StageAbsent {
							requireFacts(t, os.MkdirAll(filepath.Join(root, factsPlace(builder)), 0o700))
						}
						testAbortCarriers(t, root, cell, plan, evidence)
						requireFacts(t, os.Remove(filepath.Join(root, path)))
					})
				}
				if owner.operation == factsOlder {
					t.Run("beside_own_claim", func(t *testing.T) {
						own := factsStageClaim(factsOperation, update.StageIntroduced, trust.Generation{
							Name: bridgeTarget, ManifestDigest: strings.Repeat("3", 64),
						})
						factsDiskJSON(t, root, factsClaimName(own), own)
						testAbortCarriers(t, root, cell, plan, evidence)
					})
				}
			})
		}
	}
	t.Run("no_claim", func(t *testing.T) {
		root, cell := factsTree(t)
		plan, evidence := factsHandoff(t, update.HandoffOld, false, root)
		testAbortCarriers(t, root, cell, plan, evidence)
	})
	t.Run("kept_by_row", func(t *testing.T) {
		root, cell := factsTree(t)
		g, row := stageFactsGeneration(t, root)
		if row.State != "staged" {
			t.Fatal("fixture did not publish the kept row")
		}
		claim := factsStageClaim(factsOlder, update.StageIntroduced, g)
		factsDiskJSON(t, root, factsClaimName(claim), claim)
		plan, evidence := factsHandoff(t, update.HandoffOld, false, root)
		plan.Old.Generations[g.Name] = row
		evidence.Trust.Installed[g.ManifestDigest] = g.Trust.Installed[g.ManifestDigest]
		factsDiskJSON(t, root, "trust/trust-state.json", evidence.Trust)
		image, err := trust.HandoffCanonical(plan.Old)
		requireFacts(t, err)
		factsDiskWrite(t, root, "payload/handoff.json", []byte(image))
		testAbortCarriers(t, root, cell, plan, evidence)
	})
}

func TestAbortLeavesStagingTemporariesAndForeignNames(t *testing.T) {
	for _, row := range []struct {
		name, file, content string
	}{
		{"empty_claim", "journal/updates/" + factsOperation + "/claims/.pending-7", ""},
		{"half_written_claim", "journal/updates/" + factsOperation + "/claims/.pending-7", `{"Installation":"` + factsID + `","Operation":"` + factsOperation + `","`},
		{"empty_ticket", "journal/updates/tickets/.pending-7", ""},
		{"half_written_ticket", "journal/updates/tickets/.pending-7", `{"Claims":[{"Installation":"` + factsID + `","`},
		{"pending_handoff", "payload/.handoff.json.pending", "unfinished"},
		{"legacy_handoff", "payload/.handoff-tmp-7", "unfinished"},
		{"pending_trust", "trust/.trust-state.json.pending", "unfinished"},
		{"legacy_trust", "trust/.trust-state-7", "unfinished"},
		{"foreign_payload_file", "payload/unowned", "foreign"},
		{"incomplete_introduced", "payload/" + bridgeTarget + "/app/bin/part", "partial"},
		{"foreign_beside_consumable_claim", "payload/unowned", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, cell := factsTree(t)
			plan, evidence := factsHandoff(t, update.HandoffOld, false, root)
			if row.name == "foreign_beside_consumable_claim" {
				requireFacts(t, os.Symlink("absent-unowned-target", filepath.Join(root, row.file)))
				claim := factsStageClaim(factsOperation, update.StageIntroduced, trust.Generation{
					Name: bridgeTarget, ManifestDigest: strings.Repeat("3", 64),
				})
				factsDiskJSON(t, root, factsClaimName(claim), claim)
			} else {
				factsDiskWrite(t, root, row.file, []byte(row.content))
			}
			if row.name == "incomplete_introduced" {
				claim := factsStageClaim(factsOperation, update.StageIntroduced, trust.Generation{
					Name: bridgeTarget, ManifestDigest: strings.Repeat("3", 64),
				})
				factsDiskJSON(t, root, factsClaimName(claim), claim)
			}
			testAbortCarriers(t, root, cell, plan, evidence)
		})
	}
}

func TestAbortLeavesStagingTicketRecoveryCuts(t *testing.T) {
	for cut, name := range []string{
		"claim_published",              // 12e, rowless whole generation
		"ticket_published",             // 12, ticket before its move
		"whole_object_in_ticket_place", // 12, ticket after its move
		"object_partially_deleted",
		"object_absent_before_parent_sync", // 12a
		"object_parents_synced",            // 12b
		"absence_mark_published",
		"claim_unlinked_before_parent_sync",
		"claim_parent_synced",
		"consumed_mark_published", // 12c
		"ticket_renamed_before_parent_sync",
		"absence_mark_unlinked_before_parent_sync",
		"consumed_mark_unlinked_before_parent_sync",
		"ticket_unlinked_before_parent_sync",
	} {
		t.Run(name, func(t *testing.T) {
			root, cell := factsTree(t)
			g, _ := stageFactsGeneration(t, root)
			plan, evidence := factsHandoff(t, update.HandoffOld, false, root)
			factsTicketCut(t, root, cell, g, cut)
			testAbortCarriers(t, root, cell, plan, evidence)
		})
	}
}

func factsTicketCut(t *testing.T, root string, cell *localcell.Cell, g trust.Generation, cut int) {
	t.Helper()
	claim := factsStageClaim(factsOlder, update.StageIntroduced, g)
	claimFile := factsClaimName(claim)
	factsDiskJSON(t, root, claimFile, claim)
	if cut == 0 {
		return
	}
	ticket := update.StageTicket{Claims: []update.StageClaim{claim}, ID: "update_cccccccccccccccc", Operation: factsOperation}
	factsCommand(t, root, cell, func(s trust.UpdateSession) {
		members := map[string]update.StageMember{claim.Object(): {Claims: []update.StageClaim{claim}}}
		all, err := s.ObserveStages([]string{factsOlder}, members)
		requireFacts(t, err)
		ticket.Digest = all[claim.Object()].Digest
	})
	if !ticket.Valid() {
		t.Fatal("fixture did not measure a ticketable tree")
	}
	mark := func(kind string) string {
		return filepath.Join("journal", "updates", "tickets", kind+"-"+ticket.ID+".json")
	}
	slot := filepath.Join(root, "journal", "updates", ticket.SweepPlace())
	effects := []func(){
		func() { factsDiskJSON(t, root, mark("ticket"), ticket) },
		func() {
			requireFacts(t, os.MkdirAll(filepath.Dir(slot), 0o700))
			final := filepath.Join(root, factsPlace(claim))
			requireFacts(t, os.Chmod(final, 0o700))
			requireFacts(t, os.Rename(final, slot))
		},
		func() { requireFacts(t, os.Remove(filepath.Join(slot, "generation.json"))) },
		func() { factsRemoveTree(t, slot) },
		func() {
			factsSyncParent(t, filepath.Join(root, "payload"))
			factsSyncParent(t, filepath.Dir(slot))
		},
		func() { factsDiskJSON(t, root, mark("absent"), ticket) },
		func() { requireFacts(t, os.Remove(filepath.Join(root, claimFile))) },
		func() { factsSyncParent(t, filepath.Join(root, filepath.Dir(claimFile))) },
		func() { factsDiskJSON(t, root, mark("consumed"), ticket) },
		func() {
			requireFacts(t, os.Rename(filepath.Join(root, mark("ticket")), filepath.Join(root, mark("retiring"))))
		},
		func() { requireFacts(t, os.Remove(filepath.Join(root, mark("absent")))) },
		func() { requireFacts(t, os.Remove(filepath.Join(root, mark("consumed")))) },
		func() { requireFacts(t, os.Remove(filepath.Join(root, mark("retiring")))) },
	}
	for _, effect := range effects[:cut] {
		effect()
	}
}

func factsSyncParent(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	requireFacts(t, err)
	requireFacts(t, f.Sync())
	requireFacts(t, f.Close())
}

// The carrier supplies real held handoff evidence. The test applies the
// non-staging transitions while there is no joined executor.
func testAbortCarriers(t *testing.T, root string, cell *localcell.Cell, plan HandoffPlan, evidence HandoffEvidence) {
	t.Helper()
	for _, carrier := range []struct {
		name string
		kind update.NextAsker
	}{{"command", update.NextCommand}, {"starting_host", update.NextHost}} {
		for _, initial := range []struct {
			name string
			pass update.NextProof
		}{{"eligible_open", update.NextAbsent}, {"abort_recorded", update.NextExact}} {
			t.Run(carrier.name+"/"+initial.name, func(t *testing.T) {
				before := factsStageSnapshot(t, root)
				fd, watched := factsStageWatch(t, root, before)
				check := func(observation trust.UpdateObservation, settlement trust.UpdateHandoffSettlement) {
					t.Helper()
					requireFacts(t, settlement.FirstError)
					facts := factsSelector()
					var why Reason
					facts.Selection, why = Selection(plan, observation, evidence, settlement)
					if facts.Selection != update.NextUntouched || why != "" {
						t.Fatalf("abort selection = %q (%q), want untouched", facts.Selection, why)
					}
					facts.Asker, facts.Abort, facts.Reserve = carrier.kind, initial.pass, update.NextExact
					for _, names := range [][2]update.NextVersion{
						{update.NextOriginal, update.NextOriginal},
						{update.NextResult, update.NextOriginal},
						{update.NextOriginal, update.NextResult},
					} {
						facts.Entry, facts.Binding = names[0], names[1]
						factsWalkAbort(t, facts)
					}
				}
				if carrier.kind == update.NextCommand {
					factsCommand(t, root, cell, func(s trust.UpdateSession) {
						observation, err := s.Observe()
						requireFacts(t, err)
						check(observation, s.SettleHandoff(observation))
					})
				} else {
					factsHost(t, root, cell, func(observation trust.UpdateObservation, settle func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) {
						proof := settle(trust.UpdatePublicationTrustState)
						requireFacts(t, proof.FirstError)
						if !proof.Stages.FileSynced || !proof.Stages.ParentSynced {
							t.Fatal("starting host failed to settle its observed trust record")
						}
						check(observation, observation.SettleHandoff())
					})
				}
				factsNoStagingAccess(t, fd, watched)
				factsEqualStageSnapshot(t, before, factsStageSnapshot(t, root))
			})
		}
	}
}

func factsWalkAbort(t *testing.T, facts update.NextFacts) {
	t.Helper()
	entry, binding := facts.Entry, facts.Binding
	type effect struct {
		step  update.NextStep
		apply func()
	}
	var steps []effect
	if facts.Abort == update.NextAbsent {
		steps = append(steps, effect{update.NextRecordAbort, func() { facts.Abort = update.NextExact }})
	}
	steps = append(steps,
		effect{update.NextPublishDisposal, func() { facts.Disposal = update.NextDisposalTicket }},
		effect{update.NextSyncDisposal, func() { facts.Disposal = update.NextDisposalDurable }},
		effect{update.NextCompleteDisposal, func() { facts.Disposal = update.NextDisposalRemainder }},
		effect{update.NextSettleRemainder, func() { facts.Disposal = update.NextDisposalComplete }},
	)
	if facts.Asker == update.NextCommand && entry == update.NextResult {
		entry = update.NextOriginal
		steps = append(steps, effect{update.NextWriteEntry, func() { facts.Entry = update.NextOriginal }})
	}
	if facts.Asker == update.NextCommand && binding == update.NextResult {
		binding = update.NextOriginal
		steps = append(steps, effect{update.NextWriteBinding, func() { facts.Binding = update.NextOriginal }})
	}
	steps = append(steps,
		effect{update.NextDisposeReserve, func() { facts.Reserve = update.NextAbsent }},
		effect{update.NextPublishAbortTerminal, func() { facts.TerminalAbort = update.NextExact }},
		effect{update.NextRemoveFence, func() { facts.Fence = update.NextUnlinkUnsynced }},
		effect{update.NextSyncFenceRemoval, func() { facts.Fence = update.NextUnlinked }},
		effect{update.NextCloseOperation, func() { facts.Operation, facts.Fence = update.NextClosedAbort, update.NextFenceAbsent }},
	)
	for _, step := range steps {
		if got, why := update.NextUpdateStep(facts); got != step.step {
			t.Fatalf("abort carrier selected %v (%q), want %v", got, why, step.step)
		}
		step.apply()
	}
	// A host closes beside a lagging projection and leaves it to the next command.
	left := update.NextDone
	if entry != update.NextOriginal {
		left = update.NextWriteEntry
	} else if binding != update.NextOriginal {
		left = update.NextWriteBinding
	}
	if got, why := update.NextUpdateStep(facts); got != left {
		t.Fatalf("closed abort returned %v (%q), want %v", got, why, left)
	}
	if facts.Operation != update.NextClosedAbort || facts.Fence != update.NextFenceAbsent ||
		facts.Selection != update.NextUntouched || facts.Layout != update.NextSourceLayout ||
		facts.Manifest != update.NextOriginal || facts.Reference != update.NextOriginal ||
		facts.Entry != entry || facts.Binding != binding {
		t.Fatal("abort did not close with its original installation and expected projections")
	}
}

type factsStageFile struct {
	info fs.FileInfo
	body string
}

func factsStageSnapshot(t *testing.T, root string) map[string]factsStageFile {
	t.Helper()
	out := map[string]factsStageFile{}
	for _, folder := range []string{"payload", "trust", "journal/updates"} {
		requireFacts(t, filepath.WalkDir(filepath.Join(root, folder), func(name string, entry fs.DirEntry, err error) error {
			if name == filepath.Join(root, folder) && os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			relative, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			var body string
			switch {
			case info.Mode().IsRegular():
				raw, readErr := os.ReadFile(name)
				body, err = string(raw), readErr
			case info.Mode()&os.ModeSymlink != 0:
				body, err = os.Readlink(name)
			}
			out[relative] = factsStageFile{info, body}
			return err
		}))
	}
	return out
}

func factsEqualStageSnapshot(t *testing.T, before, after map[string]factsStageFile) {
	t.Helper()
	for name, prior := range before {
		current, present := after[name]
		if !present || current.body != prior.body || current.info.Mode() != prior.info.Mode() ||
			!current.info.ModTime().Equal(prior.info.ModTime()) || !os.SameFile(prior.info, current.info) {
			t.Fatalf("abort changed staging name %q", name)
		}
	}
	for name := range after {
		if _, present := before[name]; !present {
			t.Fatalf("abort created staging name %q", name)
		}
	}
}

const factsStageRead = unix.IN_ACCESS | unix.IN_OPEN
const factsStageWrite = unix.IN_ATTRIB | unix.IN_MODIFY | unix.IN_CLOSE_WRITE |
	unix.IN_CREATE | unix.IN_DELETE | unix.IN_DELETE_SELF | unix.IN_MOVE | unix.IN_MOVE_SELF

// Observe directory enumeration and per-name opens separately from writes.
// Directory opens needed to reach the two primary records are allowed.
func factsStageWatch(t *testing.T, root string, tree map[string]factsStageFile) (int, map[int]string) {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	requireFacts(t, err)
	t.Cleanup(func() { requireFacts(t, unix.Close(fd)) })
	watched := map[int]string{}
	for name, file := range tree {
		if file.info.IsDir() {
			wd, err := unix.InotifyAddWatch(fd, filepath.Join(root, name), factsStageRead|factsStageWrite)
			requireFacts(t, err)
			watched[wd] = name
		}
	}
	return fd, watched
}

func factsNoStagingAccess(t *testing.T, fd int, watched map[int]string) {
	t.Helper()
	var buffer [4096]byte
	type accessCount struct{ reads, writes int }
	counts := map[string]accessCount{}
	for {
		n, err := unix.Read(fd, buffer[:])
		if err == unix.EAGAIN {
			break
		}
		requireFacts(t, err)
		for pos := 0; pos < n; {
			header := buffer[pos : pos+unix.SizeofInotifyEvent]
			wd := int(int32(binary.NativeEndian.Uint32(header[:4])))
			mask := binary.NativeEndian.Uint32(header[4:8])
			size := int(binary.NativeEndian.Uint32(header[12:16]))
			pos += unix.SizeofInotifyEvent
			name := strings.TrimRight(string(buffer[pos:pos+size]), "\x00")
			pos += size
			if mask&unix.IN_Q_OVERFLOW != 0 {
				t.Fatal("staging access watch queue overflowed")
			}
			path := filepath.Join(watched[wd], name)
			hits := counts[path]
			writes := mask & factsStageWrite
			if factsAllowedRead(path, mask) {
				writes &^= unix.IN_CLOSE_WRITE
			} else if mask&factsStageRead != 0 {
				hits.reads++
			}
			if writes != 0 {
				hits.writes++
			}
			counts[path] = hits
		}
	}
	for path, hits := range counts {
		if hits != (accessCount{}) {
			t.Errorf("staging access for %q during abort: reads %d, writes %d", path, hits.reads, hits.writes)
		}
	}
}

func factsAllowedRead(path string, mask uint32) bool {
	switch path {
	case "payload", "trust":
		return mask&unix.IN_ACCESS == 0
	case "payload/handoff.json", "payload/.handoff.lock", "trust/trust-state.json", "trust/.trust-state.lock":
		return true
	default:
		return false
	}
}
