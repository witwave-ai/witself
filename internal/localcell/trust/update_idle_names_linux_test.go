package trust

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"golang.org/x/sys/unix"
)

func requireIdleNamesLook(t *testing.T, s UpdateSession, journal HandoffJournal, wantExact bool, wantErr error) {
	t.Helper()
	if exact, err := s.LookIdleNames(journal); exact != wantExact || err != wantErr {
		t.Fatalf("idle look = exact %t, %v, want exact %t, %v", exact, err, wantExact, wantErr)
	}
}

func idleNamesReadOnly(t *testing.T, f updateProjectionFixture, s UpdateSession, wantExact bool, wantErr error) {
	t.Helper()
	before, times := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
	requireIdleNamesLook(t, s, f.journal, wantExact, wantErr)
	requireUnchangedInstallation(t, f.root, before)
	if !maps.Equal(times, bindingTestTimes(t, f.root)) {
		t.Fatal("idle look changed identities or times")
	}
}

func TestUpdateIdleNamesRestoreMatrix(t *testing.T) {
	const (
		right             = "right"
		prior             = "predecessor"
		absent            = "absent"
		wrongHost         = "wrong-host"
		damaged           = "damaged"
		exhausted         = "exhausted"
		exactLimit        = "exact-limit"
		staleActivation   = "stale-activation"
		foreignGeneration = "other-generation"
	)
	for _, row := range []struct {
		name, entry, binding, descriptor string
		temporary                        string
		wantRevision                     uint64
	}{
		{name: "exact", entry: right, binding: right, descriptor: right, wantRevision: 7},
		{name: "entry-predecessor", entry: prior, binding: right, descriptor: right, wantRevision: 7},
		{name: "binding-predecessor", entry: right, binding: prior, descriptor: right, wantRevision: 8},
		{name: "both-predecessor", entry: prior, binding: prior, descriptor: right, wantRevision: 8},
		{name: "entry-absent", entry: absent, binding: right, descriptor: right, wantRevision: 7},
		{name: "binding-absent-enrolled", entry: right, binding: absent, descriptor: right, wantRevision: 1},
		{name: "owned-other-text", entry: entryTestLeftover, binding: right, wantRevision: 7},
		{name: "owned-selected-generation-other-host", entry: wrongHost, binding: right, wantRevision: 7},
		{name: "owned-shapeless", entry: entryTestShapeless, binding: right, wantRevision: 7},
		{name: "owned-temporary", entry: prior, binding: right, temporary: entryTestShapeless, wantRevision: 7},
		{name: "exact-entry-ignores-foreign-temporary", entry: right, binding: prior, temporary: "file", wantRevision: 8},
		{name: "binding-stale-activation", entry: right, binding: staleActivation, descriptor: right, wantRevision: 8},
		{name: "binding-other-generation", entry: right, binding: foreignGeneration, descriptor: right, wantRevision: 8},
		{name: "binding-damaged-enrolled", entry: prior, binding: damaged, descriptor: right, wantRevision: 1},
		{name: "binding-exhausted-enrolled", entry: prior, binding: exhausted, descriptor: right, wantRevision: 1},
		{name: "no-service-folder-exact", entry: right, binding: absent},
		{name: "no-service-folder-repair-entry", entry: prior, binding: absent},
		{name: "empty-service-folder-exact", entry: right, binding: absent, descriptor: absent},
		{name: "empty-service-folder-repair-entry", entry: prior, binding: absent, descriptor: absent},
		{name: "binding-alone-exact", entry: right, binding: right, wantRevision: 7},
		{name: "binding-alone-stale", entry: prior, binding: prior, wantRevision: 8},
		{name: "binding-alone-exact-limit", entry: prior, binding: exactLimit, wantRevision: math.MaxUint64},
		{name: "binding-exact-ignores-damaged-descriptor", entry: right, binding: right, descriptor: damaged, wantRevision: 7},
		{name: "binding-stale-ignores-damaged-descriptor", entry: right, binding: prior, descriptor: damaged, wantRevision: 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			entryPath := filepath.Join(f.root, installationEntryName)
			switch row.entry {
			case right:
				f.putEntry(t, updateProjectionText(f.target))
			case prior:
				f.putEntry(t, updateProjectionText(f.source))
			case wrongHost:
				f.putEntry(t, installationEntryText(f.target.Name, "other/host"))
			case absent:
				if err := os.Remove(entryPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					requireInstallationPublishFixture(t, err)
				}
			default:
				f.putEntry(t, row.entry)
			}
			switch row.temporary {
			case "":
			case "file":
				path := filepath.Join(f.root, installationEntryTemporary)
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte("foreign"), 0600))
			default:
				entryTestLink(t, f.root, installationEntryTemporary, row.temporary)
			}
			switch row.descriptor {
			case right:
				f.descriptor(t, false)
			case absent:
				requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(f.root, "service"), 0700))
			case damaged:
				bindingTestPut(t, f.root, bindingTestDescriptorName, "{")
			}
			switch row.binding {
			case right:
				f.putRecord(t, f.record(f.target, 7))
			case prior:
				f.putRecord(t, f.record(f.source, 7))
			case damaged:
				bindingTestPut(t, f.root, servicebinding.FileName, "{")
			case exhausted:
				f.putRecord(t, f.record(f.source, math.MaxUint64))
			case exactLimit:
				f.putRecord(t, f.record(f.target, math.MaxUint64))
			case staleActivation:
				record := f.record(f.target, 7)
				record.ActivationRevision--
				f.putRecord(t, record)
			case foreignGeneration:
				record := f.record(f.target, 7)
				record.Generation = "stable-9-0123456789abcdef"
				f.putRecord(t, record)
			}
			if row.descriptor == "" && row.binding == absent {
				if _, err := os.Lstat(filepath.Join(f.root, "service")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("fixture unexpectedly has a service folder")
				}
			}

			var effects []string
			err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, verify TrustState) error {
				verify.(*updateSession).writer.observe = func(step string) { effects = append(effects, step) }
				entryDue := row.entry != right
				bindingDue := row.binding != right && row.binding != exactLimit && row.wantRevision != 0
				idleNamesReadOnly(t, f, s, !entryDue && !bindingDue, nil)
				if len(effects) != 0 {
					t.Fatalf("idle look reached effects %q", effects)
				}

				before, beforeTimes := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
				requireInstallationPublishFixture(t, s.RestoreIdleNames(f.journal))
				text, exists := entryTestLeaf(t, f.root, installationEntryName)
				if !exists || text != "payload/"+f.target.Name+"/"+f.target.Host {
					t.Fatal("idle restore did not publish the literal selected link")
				}
				if row.wantRevision == 0 {
					if _, err := os.Lstat(bindingTestPath(f.root)); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("idle restore created an inapplicable binding")
					}
				} else {
					bindingTestIs(t, f.root, f.record(f.target, row.wantRevision))
				}

				var changed []string
				if entryDue {
					changed = append(changed, installationEntryName)
					if row.temporary != "" {
						changed = append(changed, installationEntryTemporary)
					}
				}
				if bindingDue {
					changed = append(changed, "service/"+servicebinding.FileName)
				}
				bindingTestOnly(t, f.root, before, changed...)
				afterTimes := bindingTestTimes(t, f.root)
				if !entryDue && beforeTimes[installationEntryName] != afterTimes[installationEntryName] {
					t.Fatal("idle restore replaced an exact entry")
				}
				if !bindingDue && beforeTimes["service/"+servicebinding.FileName] != afterTimes["service/"+servicebinding.FileName] {
					t.Fatal("idle restore replaced an exact binding")
				}
				if entryDue != slices.Contains(effects, "entry rename") || bindingDue != slices.Contains(effects, "published "+servicebinding.FileName) {
					t.Fatalf("idle restore reached unexpected effects %q", effects)
				}

				effects = nil
				idleNamesReadOnly(t, f, s, true, nil)
				restored, restoredTimes := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
				requireInstallationPublishFixture(t, s.RestoreIdleNames(f.journal))
				requireUnchangedInstallation(t, f.root, restored)
				if len(effects) != 0 || !maps.Equal(restoredTimes, bindingTestTimes(t, f.root)) {
					t.Fatalf("exact idle restore published again, effects %q", effects)
				}
				return nil
			})
			requireInstallationPublishFixture(t, err)
		})
	}
}

func TestUpdateIdleNamesActivationRevision(t *testing.T) {
	installationHoldUser(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	input, active, staged := claimFixture(t)
	marker, pair := updateSessionHolds(t, input.root)
	f := updateProjectionFixture{
		root: input.root, source: staged, target: active, journal: claimJournal(t, input.root), marker: marker, pair: pair,
	}
	if f.journal.Revision <= f.journal.Generations[active.Name].Revision {
		t.Fatal("fixture journal is not strictly ahead of the activated row")
	}
	f.putEntry(t, updateProjectionText(active))
	f.putRecord(t, f.record(active, 7))
	requireInstallationPublishFixture(t, f.run(t, nil, func(s UpdateSession) error {
		idleNamesReadOnly(t, f, s, true, nil)
		stale := f.record(active, 7)
		stale.ActivationRevision = f.journal.Revision
		f.putRecord(t, stale)
		idleNamesReadOnly(t, f, s, false, nil)
		requireInstallationPublishFixture(t, s.RestoreIdleNames(f.journal))
		bindingTestIs(t, f.root, f.record(active, 8))
		idleNamesReadOnly(t, f, s, true, nil)
		return nil
	}))
}

func TestUpdateIdleNamesCompleteEntryLimit(t *testing.T) {
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprint(1024+extra), func(t *testing.T) {
			installationHoldUser(t)
			t.Setenv("WITSELF_HOME", t.TempDir())
			input := switchLongHostPayload(t, payloadInput(t), func(generation string) string {
				return switchEntryLimitPath(generation, "service_host", extra)
			})
			active, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
			requireInstallationPublishFixture(t, err)
			_, _, err = Activate(t.Context(), input.root, active.Name, input.clock)
			requireInstallationPublishFixture(t, err)
			signed, err := HandoffSignedHost(active)
			requireInstallationPublishFixture(t, err)
			if !ValidPath(signed.Path) || len(updateProjectionText(active)) != 1024+extra {
				t.Fatal("fixture did not activate a signed host with the requested entry length")
			}
			marker, pair := updateSessionHolds(t, input.root)
			f := updateProjectionFixture{root: input.root, target: active, journal: claimJournal(t, input.root), marker: marker, pair: pair}
			f.putEntry(t, entryTestShapeless)
			if extra != 0 {
				requireIdleNamesRefusal(t, f, ReasonEntryInvalid)
				return
			}
			requireInstallationPublishFixture(t, f.run(t, nil, func(s UpdateSession) error {
				idleNamesReadOnly(t, f, s, false, nil)
				requireInstallationPublishFixture(t, s.RestoreIdleNames(f.journal))
				f.requireEntry(t, active)
				idleNamesReadOnly(t, f, s, true, nil)
				return nil
			}))
		})
	}
}

func requireIdleNamesRefusal(t *testing.T, f updateProjectionFixture, want error) {
	t.Helper()
	before, times := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
	for _, restore := range []bool{false, true} {
		var effects []string
		err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, verify TrustState) error {
			private := verify.(*updateSession)
			logEffect := func(step string) { effects = append(effects, step) }
			private.writer.observe = logEffect
			private.projectionProbe = func(step string) error { logEffect(step); return nil }
			if restore {
				return s.RestoreIdleNames(f.journal)
			}
			exact, err := s.LookIdleNames(f.journal)
			if exact {
				t.Fatal("refused idle look gave a favourable answer")
			}
			return err
		})
		if err != want {
			t.Fatalf("idle refusal (restore %t) = %v, want %v", restore, err, want)
		}
		if len(effects) != 0 || f.pair.PublicationUnproved() {
			t.Fatalf("idle refusal (restore %t) reached effects %q or left the pair unproved", restore, effects)
		}
		requireUnchangedInstallation(t, f.root, before)
		if !maps.Equal(times, bindingTestTimes(t, f.root)) {
			t.Fatal("idle refusal changed identities or times")
		}
	}
}

func TestUpdateIdleNamesRefusals(t *testing.T) {
	for _, row := range []struct {
		name string
		want Reason
	}{
		{"foreign-entry-file", ReasonEntryInvalid},
		{"foreign-owner-link", ReasonEntryInvalid},
		{"foreign-temporary", ReasonEntryInvalid},
		{"foreign-binding-mode", ReasonServiceBindingInvalid},
		{"foreign-binding-link", ReasonServiceBindingInvalid},
		{"binding-damaged-no-descriptor", ReasonServiceBindingInvalid},
		{"binding-exhausted-no-descriptor", ReasonServiceBindingInvalid},
		{"damaged-descriptor", ReasonStateInvalid},
		{"descriptor-adapter", ReasonServiceBindingInvalid},
		{"descriptor-host", ReasonServiceBindingInvalid},
		{"descriptor-arguments", ReasonServiceBindingInvalid},
		{"no-activation", ReasonHandoffTransition},
		{"activating", ReasonHandoffTransition},
		{"selected-generation-missing", ReasonGenerationInvalid},
		{"selected-generation-invalid", ReasonStateInvalid},
		{"stale-expected-journal", ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.source))
			entryPath := filepath.Join(f.root, installationEntryName)
			switch row.name {
			case "foreign-entry-file":
				requireInstallationPublishFixture(t, os.Remove(entryPath))
				requireInstallationPublishFixture(t, os.WriteFile(entryPath, []byte("foreign"), 0600))
			case "foreign-owner-link":
				if err := os.Lchown(entryPath, 0, -1); errors.Is(err, os.ErrPermission) || errors.Is(err, unix.EINVAL) {
					t.Skip("creating a foreign-owned link requires permission to change its owner")
				} else if err != nil {
					var pathErr *os.PathError
					if errors.As(err, &pathErr) {
						t.Fatalf("change link ownership: %v", pathErr.Err)
					}
					t.Fatalf("change link ownership: %T", err)
				}
			case "foreign-temporary":
				path := filepath.Join(f.root, installationEntryTemporary)
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte("foreign"), 0600))
			case "foreign-binding-mode":
				f.putRecord(t, f.record(f.source, 7))
				requireInstallationPublishFixture(t, os.Chmod(bindingTestPath(f.root), 0644))
			case "foreign-binding-link":
				f.descriptor(t, false)
				requireInstallationPublishFixture(t, os.Symlink(bindingTestDescriptorName, bindingTestPath(f.root)))
			case "binding-damaged-no-descriptor":
				bindingTestPut(t, f.root, servicebinding.FileName, "{")
			case "binding-exhausted-no-descriptor":
				f.putRecord(t, f.record(f.source, math.MaxUint64))
			case "damaged-descriptor":
				bindingTestPut(t, f.root, bindingTestDescriptorName, "{")
			case "descriptor-adapter":
				raw := bindingTestDescriptor(`"adapter":"foreground",`, f.source.Name, entryPath)
				bindingTestPut(t, f.root, bindingTestDescriptorName, raw)
			case "descriptor-host":
				raw := bindingTestDescriptor(bindingTestSystemd, f.source.Name, filepath.Join(f.root, filepath.FromSlash(updateProjectionText(f.target))))
				bindingTestPut(t, f.root, bindingTestDescriptorName, raw)
			case "descriptor-arguments":
				f.descriptor(t, true)
			case "no-activation":
				clear(f.journal.Generations)
				updateProjectionPutJournal(t, f.root, f.journal)
			case "activating":
				funnelSetHandoffRow(&f.journal, f.source.Name, "activating")
				updateProjectionPutJournal(t, f.root, f.journal)
			case "selected-generation-missing":
				path := filepath.Join(f.root, "payload", f.target.Name)
				requireInstallationPublishFixture(t, os.Chmod(path, 0700))
				requireInstallationPublishFixture(t, os.Rename(path, filepath.Join(filepath.Dir(f.root), "removed")))
			case "selected-generation-invalid":
				path := filepath.Join(f.root, "payload", f.target.Name, "generation.json")
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte("{"), 0600))
			case "stale-expected-journal":
				f.journal.Revision--
			}
			requireIdleNamesRefusal(t, f, row.want)
		})
	}
}

func TestUpdateIdleNamesScope(t *testing.T) {
	for _, state := range []string{"busy", "blocked", "failed", "unproved"} {
		t.Run(state, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.source))
			before := installationSnapshot(t, f.root)
			var checks, effects int
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				checks++
				return f.pair.RevalidatePair(ctx, root)
			}}
			refuse := func(s UpdateSession, want error) error {
				atRefusal := checks
				requireIdleNamesLook(t, s, f.journal, false, want)
				if err := s.RestoreIdleNames(f.journal); err != want {
					t.Fatalf("idle restore after %s = %v, want %v", state, err, want)
				}
				if checks != atRefusal || effects != 0 {
					t.Fatal("inadmissible idle names reached the holds or effects")
				}
				return want
			}
			err := WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, verify TrustState) error {
				private := verify.(*updateSession)
				private.writer.observe = func(string) { effects++ }
				private.projectionProbe = func(string) error { effects++; return nil }
				switch state {
				case "busy":
					private.mu.Lock()
					defer private.mu.Unlock()
				case "blocked":
					private.switchBlocked.Store(true)
				case "failed":
					private.failed = ReasonStateIO
					return refuse(s, ReasonStateIO)
				case "unproved":
					f.pair.MarkPublicationUnproved()
				}
				return refuse(s, ReasonInstallationInvalid)
			})
			switch state {
			case "failed":
				if err != ReasonStateIO {
					t.Fatalf("failed session returned %v", err)
				}
			default:
				if err != ReasonInstallationInvalid {
					t.Fatalf("inadmissible session returned %v", err)
				}
			}
			requireUnchangedInstallation(t, f.root, before)
		})
	}
}

func TestUpdateIdleNamesLostHolds(t *testing.T) {
	for _, lost := range []string{"context", "installation", "host", "operation"} {
		for _, restore := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restore-%t", lost, restore), func(t *testing.T) {
				f := newUpdateProjectionFixture(t)
				f.putEntry(t, updateProjectionText(f.source))
				f.putRecord(t, f.record(f.source, 7))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				err := WithUpdateSession(ctx, f.marker, f.pair, f.marker.ID(), func(s UpdateSession, verify TrustState) error {
					private := verify.(*updateSession)
					private.writer.observe = func(string) { t.Fatal("idle names reached an effect after a hold was lost") }
					private.projectionProbe = func(string) error {
						t.Fatal("idle names reached an effect after a hold was lost")
						return nil
					}
					switch lost {
					case "context":
						cancel()
					case "installation":
						requireInstallationPublishFixture(t, f.marker.Close())
					case "host":
						path := filepath.Join(f.root, ".service-host.lock")
						saved := filepath.Join(filepath.Dir(f.root), "saved-host")
						requireInstallationPublishFixture(t, os.Rename(path, saved))
						defer func() { requireInstallationPublishFixture(t, os.Rename(saved, path)) }()
					case "operation":
						requireInstallationPublishFixture(t, f.pair.Close())
					}
					before, times := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
					var err error
					if restore {
						err = s.RestoreIdleNames(f.journal)
					} else {
						var exact bool
						exact, err = s.LookIdleNames(f.journal)
						if exact {
							t.Fatal("idle look answered exact after a hold was lost")
						}
					}
					if err == nil {
						t.Fatal("idle names accepted a lost hold")
					}
					requireUnchangedInstallation(t, f.root, before)
					if !maps.Equal(times, bindingTestTimes(t, f.root)) {
						t.Fatal("idle names changed identities or times after a hold was lost")
					}
					return err
				})
				if err == nil {
					t.Fatal("session accepted a lost hold")
				}
			})
		}
	}
}

func TestUpdateIdleNamesBeforeOtherRefusal(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.source, 7))
	before, times := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
	refusal := errors.New("test admission refused")
	effects := 0
	err := f.run(t, func(string) error { effects++; return nil }, func(s UpdateSession) error {
		requireIdleNamesLook(t, s, f.journal, false, nil)
		return refusal
	})
	if err != refusal || effects != 0 || f.pair.PublicationAttempted() || f.pair.PublicationUnproved() {
		t.Fatal("look spent or reached an effect before another admission refusal")
	}
	requireUnchangedInstallation(t, f.root, before)
	if !maps.Equal(times, bindingTestTimes(t, f.root)) {
		t.Fatal("names or directory times changed before another admission refusal")
	}
}

func TestUpdateIdleNamesUnreadableEntry(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.source, 7))
	before, times := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
	type outcome struct {
		injection, session, look, restore error
		effects                           int
		exact                             bool
	}
	done := make(chan outcome, 1)
	go func() {
		// Leaving the locked goroutine retires its thread and the filter.
		runtime.LockOSThread()
		var got outcome
		got.injection = idleNamesDenyReadlink()
		if got.injection == nil {
			got.session = WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, verify TrustState) error {
				verify.(*updateSession).writer.observe = func(string) { got.effects++ }
				got.exact, got.look = s.LookIdleNames(f.journal)
				got.restore = s.RestoreIdleNames(f.journal)
				return nil
			})
		}
		done <- got
	}()
	got := <-done
	if got.injection != nil {
		t.Skipf("cannot inject a readlinkat error on this kernel: %v", got.injection)
	}
	if got.session != nil || got.exact || got.look != ReasonStateIO || got.restore != ReasonStateIO || got.effects != 0 {
		t.Fatalf("unreadable entry gave look %t and %v, restore %v, session %v, effects %d",
			got.exact, got.look, got.restore, got.session, got.effects)
	}
	requireUnchangedInstallation(t, f.root, before)
	if !maps.Equal(times, bindingTestTimes(t, f.root)) {
		t.Fatal("unreadable entry changed identities or times")
	}
}

func TestUpdateIdleNamesUnreadableBinding(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.source, 7))
	before, times := installationSnapshot(t, f.root), bindingTestTimes(t, f.root)
	delete(times, "service") // The fixture's chmod changes this directory's ctime.
	service := filepath.Join(f.root, "service")
	requireInstallationPublishFixture(t, os.Chmod(service, 0))
	t.Cleanup(func() { requireInstallationPublishFixture(t, os.Chmod(service, 0700)) })
	requireInstallationPublishFixture(t, f.run(t, func(string) error {
		t.Fatal("idle names reached an effect before refusing an unreadable binding")
		return nil
	}, func(s UpdateSession) error {
		requireIdleNamesLook(t, s, f.journal, false, ReasonStateIO)
		if err := s.RestoreIdleNames(f.journal); err != ReasonStateIO {
			t.Fatalf("idle restore with an unreadable binding = %v, want state I/O refusal", err)
		}
		return nil
	}))
	requireInstallationPublishFixture(t, os.Chmod(service, 0700))
	requireUnchangedInstallation(t, f.root, before)
	after := bindingTestTimes(t, f.root)
	delete(after, "service")
	if !maps.Equal(times, after) {
		t.Fatal("unreadable binding changed identities or times")
	}
}

func TestUpdateIdleNamesLookRechecksJournal(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.target))
	f.putRecord(t, f.record(f.target, 7))
	checks := 0
	armed, exchanged := false, false
	pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if armed {
			checks++
			if checks == 3 {
				changed := f.journal
				changed.Revision++
				updateProjectionPutJournal(t, f.root, changed)
				exchanged = true
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	before := bindingTestTimes(t, f.root)
	err := WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		armed = true
		requireIdleNamesLook(t, s, f.journal, false, ReasonStateInvalid)
		return ReasonStateInvalid
	})
	if err != ReasonStateInvalid || !exchanged {
		t.Fatalf("idle look did not observe the exchanged journal: %v", err)
	}
	after := bindingTestTimes(t, f.root)
	delete(before, "payload/handoff.json")
	delete(after, "payload/handoff.json")
	if !maps.Equal(before, after) {
		t.Fatal("idle look changed identities or times outside the injected journal change")
	}
}

// A symlink's mode cannot make its own text unreadable. Deny the exact
// syscall used to read that text while leaving the writer's holds operable.
func idleNamesDenyReadlink() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	filter := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0}, // seccomp_data.nr
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_READLINKAT, Jf: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EACCES)},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
	}
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&program)))
	if errno != 0 {
		return errno
	}
	return nil
}

type idleNamesCut struct {
	stage          string
	entryExact     bool
	bindingExact   bool
	entryRenamed   bool
	bindingRenamed bool
	entryTemporary string
	bindingTemp    string
	uncertain      bool
}

func idleNamesCutRows() []idleNamesCut {
	return []idleNamesCut{
		{stage: "entry clear", entryTemporary: "left"},
		{stage: "entry link", uncertain: true},
		{stage: "entry rename", entryTemporary: "selected", uncertain: true},
		{stage: "entry sync", entryRenamed: true, uncertain: true},
		{stage: "entry readback", entryRenamed: true, uncertain: true},
		{stage: "settle entry sync", entryExact: true},
		{stage: "settle entry readback", entryExact: true, uncertain: true},
		{stage: "idle names before binding", entryRenamed: true, uncertain: true},
		{stage: "temporary binding.json", entryRenamed: true, uncertain: true},
		{stage: "write binding.json", entryRenamed: true, bindingTemp: "empty", uncertain: true},
		{stage: "sync temporary binding.json", entryRenamed: true, bindingTemp: "prepared", uncertain: true},
		{stage: "rename binding.json", entryRenamed: true, bindingTemp: "prepared", uncertain: true},
		{stage: "sync binding.json", entryRenamed: true, bindingRenamed: true, uncertain: true},
		{stage: "binding readback", entryRenamed: true, bindingRenamed: true, uncertain: true},
		{stage: "settle binding sync", entryRenamed: true, bindingExact: true, uncertain: true},
		{stage: "settle binding readback", entryRenamed: true, bindingExact: true, uncertain: true},
		{stage: "idle names final readback", entryRenamed: true, bindingRenamed: true, uncertain: true},
	}
}

func idleNamesRestore(f updateProjectionFixture) func(UpdateSession) error {
	return func(s UpdateSession) error { return s.RestoreIdleNames(f.journal) }
}

func requireIdleNamesNoOperation(t *testing.T, root string) {
	t.Helper()
	for _, leaf := range []string{"journal/operations.jsonl", "journal/maintenance.json"} {
		if _, err := os.Lstat(filepath.Join(root, leaf)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("idle restoration left an update opener or maintenance fence")
		}
	}
}

func idleNamesFreshPair(t *testing.T, f updateProjectionFixture) updateProjectionFixture {
	t.Helper()
	requireInstallationPublishFixture(t, f.pair.Close())
	cell, err := localcell.New(localcell.Config{Root: f.root})
	requireInstallationPublishFixture(t, err)
	pair, err := cell.HoldUpdate(t.Context())
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, pair.Close()) })
	f.pair = pair
	return f
}

func requireIdleNamesCutState(t *testing.T, f updateProjectionFixture, row idleNamesCut) {
	t.Helper()
	entry := f.source
	if row.entryExact || row.entryRenamed {
		entry = f.target
	}
	f.requireEntry(t, entry)

	link, present := entryTestLeaf(t, f.root, installationEntryTemporary)
	switch row.entryTemporary {
	case "left":
		if !present || link != entryTestLeftover {
			t.Fatal("cut changed the earlier temporary entry")
		}
	case "selected":
		if !present || link != updateProjectionText(f.target) {
			t.Fatal("cut did not leave the prepared entry link")
		}
	default:
		if present {
			t.Fatal("cut left an unexpected temporary entry")
		}
	}

	record := f.record(f.source, 7)
	switch {
	case row.bindingExact:
		record = f.record(f.target, 7)
	case row.bindingRenamed:
		record = f.record(f.target, 8)
	}
	bindingTestIs(t, f.root, record)

	files, err := filepath.Glob(filepath.Join(f.root, "service", ".handoff-tmp-*"))
	requireInstallationPublishFixture(t, err)
	if row.bindingTemp == "" {
		if len(files) != 0 {
			t.Fatal("cut left an unexpected binding temporary")
		}
		return
	}
	if len(files) != 1 {
		t.Fatal("cut did not leave one attributable binding temporary")
	}
	raw, err := os.ReadFile(files[0])
	requireInstallationPublishFixture(t, err)
	var want string
	if row.bindingTemp == "prepared" {
		want = bindingTestEncode(t, f.record(f.target, 8))
	}
	if string(raw) != want {
		t.Fatal("cut changed the attributable binding temporary")
	}
}

func requireIdleNamesBlocked(t *testing.T, f updateProjectionFixture, s UpdateSession) {
	t.Helper()
	if exact, err := s.LookIdleNames(f.journal); exact || err == nil {
		t.Fatal("uncertain restore permitted another look on the same pair")
	}
	if err := s.RestoreIdleNames(f.journal); err == nil {
		t.Fatal("uncertain restore permitted another write on the same pair")
	}
}

func TestUpdateIdleNamesCuts(t *testing.T) {
	testIdleNamesInterruption(t, false)
}

func TestUpdateIdleNamesLostHold(t *testing.T) {
	testIdleNamesInterruption(t, true)
}

func testIdleNamesInterruption(t *testing.T, loseHold bool) {
	t.Helper()
	for _, row := range idleNamesCutRows() {
		t.Run(strings.ReplaceAll(row.stage, " ", "-"), func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			entry, binding := f.source, f.source
			if row.entryExact {
				entry = f.target
			} else {
				entryTestLink(t, f.root, installationEntryTemporary, entryTestLeftover)
			}
			if row.bindingExact {
				binding = f.target
			}
			f.putEntry(t, updateProjectionText(entry))
			f.putRecord(t, f.record(binding, 7))

			reached := false
			want := errors.New("interrupted idle restoration")
			if loseHold {
				want = ReasonInstallationInvalid
			}
			got := f.run(t, func(stage string) error {
				if reached || stage != row.stage {
					return nil
				}
				reached = true
				if loseHold {
					return f.pair.Close()
				}
				return want
			}, func(s UpdateSession) error {
				err := s.RestoreIdleNames(f.journal)
				if err != want {
					return err
				}
				if !loseHold && row.uncertain {
					if s.HostSession.(*updateSession).failed != want {
						t.Fatal("uncertain restore did not fail the writer session")
					}
					before := installationSnapshot(t, f.root)
					requireIdleNamesBlocked(t, f, s)
					requireUnchangedInstallation(t, f.root, before)
				}
				return err
			})
			if !reached || got != want {
				t.Fatalf("restore reached cut = %t, returned %v, want %v", reached, got, want)
			}
			requireIdleNamesCutState(t, f, row)
			requireIdleNamesNoOperation(t, f.root)

			if !loseHold && row.uncertain {
				before := installationSnapshot(t, f.root)
				requireInstallationPublishFixture(t, f.run(t, func(string) error {
					t.Fatal("a second callback on the unproved pair reached an effect")
					return nil
				}, func(s UpdateSession) error {
					requireIdleNamesBlocked(t, f, s)
					return nil
				}))
				requireUnchangedInstallation(t, f.root, before)
			}
			if f.pair.PublicationUnproved() != row.uncertain {
				t.Fatalf("pair publication unproved = %t, want %t", f.pair.PublicationUnproved(), row.uncertain)
			}

			// The outer marker can remain held. The new operation-pair
			// acquisition must derive its answer again from the idle names.
			f = idleNamesFreshPair(t, f)
			var recovery []string
			requireInstallationPublishFixture(t, f.run(t, func(stage string) error {
				recovery = append(recovery, stage)
				return nil
			}, func(s UpdateSession) error {
				exact, err := s.LookIdleNames(f.journal)
				requireInstallationPublishFixture(t, err)
				if exact != ((row.entryExact || row.entryRenamed) && (row.bindingExact || row.bindingRenamed)) {
					t.Fatal("fresh pair misclassified the visible cut state")
				}
				requireInstallationPublishFixture(t, s.RestoreIdleNames(f.journal))
				exact, err = s.LookIdleNames(f.journal)
				requireInstallationPublishFixture(t, err)
				if !exact {
					t.Fatal("fresh pair did not finish idle restoration")
				}
				return nil
			}))
			f.requireEntry(t, f.target)
			revision := uint64(8)
			if row.bindingExact {
				revision = 7
			}
			bindingTestIs(t, f.root, f.record(f.target, revision))
			requireIdleNamesNoOperation(t, f.root)
			if _, present := entryTestLeaf(t, f.root, installationEntryTemporary); present {
				t.Fatal("fresh restore left a temporary entry")
			}

			entrySettled := slices.Contains(recovery, "settle entry sync") && slices.Contains(recovery, "settle entry readback")
			if entrySettled != (row.entryExact || row.entryRenamed) {
				t.Fatal("fresh restore did not settle the visibly exact entry")
			}
			bindingSettled := slices.Contains(recovery, "settle binding sync") && slices.Contains(recovery, "settle binding readback")
			if bindingSettled != (row.bindingExact || row.bindingRenamed) {
				t.Fatal("fresh restore did not settle the visibly exact binding")
			}
		})
	}
}

func TestUpdateIdleNamesChangedNames(t *testing.T) {
	for _, row := range []struct {
		name  string
		stage string
		want  Reason
	}{
		{"journal-before-entry", "entry rename", ReasonStateInvalid},
		{"journal-before-binding", "rename binding.json", ReasonStateInvalid},
		{"prior-entry", "entry rename", ReasonEntryInvalid},
		{"prior-temporary", "entry clear", ReasonEntryInvalid},
		{"prepared-temporary", "entry rename", ReasonEntryInvalid},
		{"selected-entry-before-binding", "rename binding.json", ReasonEntryInvalid},
		{"prior-binding-at-create", "temporary binding.json", ReasonServiceBindingInvalid},
		{"prior-binding-at-rename", "rename binding.json", ReasonServiceBindingInvalid},
		{"descriptor-at-create", "temporary binding.json", ReasonServiceBindingInvalid},
		{"descriptor-at-rename", "rename binding.json", ReasonServiceBindingInvalid},
		{"written-entry-readback", "entry readback", ReasonEntryInvalid},
		{"written-binding-readback", "binding readback", ReasonServiceBindingInvalid},
		{"settled-entry-readback", "settle entry readback", ReasonEntryInvalid},
		{"settled-binding-readback", "settle binding readback", ReasonServiceBindingInvalid},
		{"joint-entry-readback", "idle names final readback", ReasonEntryInvalid},
		{"joint-binding-readback", "idle names final readback", ReasonServiceBindingInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			entry := f.source
			if row.name == "settled-entry-readback" {
				entry = f.target
			}
			f.putEntry(t, updateProjectionText(entry))
			if row.name == "prior-temporary" {
				entryTestLink(t, f.root, installationEntryTemporary, entryTestLeftover)
			}
			binding := f.record(f.source, 7)
			if row.name == "settled-binding-readback" {
				binding = f.record(f.target, 7)
			}
			if row.name == "descriptor-at-create" || row.name == "descriptor-at-rename" {
				f.descriptor(t, false)
			} else {
				f.putRecord(t, binding)
			}
			var altered map[string]installationEntry
			var pastExchange string
			got := f.run(t, func(stage string) error {
				if altered != nil {
					if pastExchange == "" {
						pastExchange = stage
					}
					return nil
				}
				if stage != row.stage {
					return nil
				}
				switch row.name {
				case "journal-before-entry", "journal-before-binding":
					changed := f.journal
					changed.Revision++
					updateProjectionPutJournal(t, f.root, changed)
				case "prior-temporary", "prepared-temporary":
					requireInstallationPublishFixture(t, os.Remove(filepath.Join(f.root, installationEntryTemporary)))
					entryTestLink(t, f.root, installationEntryTemporary, "exchanged temporary")
				case "prior-binding-at-create", "prior-binding-at-rename":
					// Keep the inode so the lower pathname writer's identity
					// check alone cannot detect the changed prior record.
					f.putRecord(t, f.record(f.source, 9))
				case "descriptor-at-create":
					f.descriptor(t, true)
				case "descriptor-at-rename":
					requireInstallationPublishFixture(t, os.Remove(filepath.Join(f.root, "service", bindingTestDescriptorName)))
				case "written-binding-readback", "settled-binding-readback":
					f.putRecord(t, f.record(f.target, 9))
				case "joint-binding-readback":
					f.putRecord(t, f.record(f.source, 9))
				default:
					f.putEntry(t, entryTestLeftover)
				}
				altered = installationSnapshot(t, f.root)
				return nil
			}, idleNamesRestore(f))
			if altered == nil || got != row.want {
				t.Fatalf("restore against exchanged evidence = %v, want %v", got, row.want)
			}
			if pastExchange != "" {
				t.Fatalf("restore continued to %s after evidence changed at %s", pastExchange, row.stage)
			}
			requireUnchangedInstallation(t, f.root, altered)
			requireIdleNamesNoOperation(t, f.root)
		})
	}
}

func TestUpdateIdleNamesRecoveryWithAnotherCut(t *testing.T) {
	f := newUpdateProjectionFixture(t)
	f.putEntry(t, updateProjectionText(f.source))
	f.putRecord(t, f.record(f.source, 7))
	stop := errors.New("interrupted recovery")
	for _, stage := range []string{"entry sync", "sync binding.json"} {
		got := f.run(t, func(at string) error {
			if at == stage {
				return stop
			}
			return nil
		}, idleNamesRestore(f))
		if got != stop || !f.pair.PublicationUnproved() {
			t.Fatalf("cut at %s did not end the pair's authority", stage)
		}
		f.requireEntry(t, f.target)
		want := f.record(f.source, 7)
		if stage == "sync binding.json" {
			want = f.record(f.target, 8)
		}
		bindingTestIs(t, f.root, want)
		requireIdleNamesNoOperation(t, f.root)
		f = idleNamesFreshPair(t, f)
	}

	var stages []string
	requireInstallationPublishFixture(t, f.run(t, func(stage string) error {
		stages = append(stages, stage)
		return nil
	}, func(s UpdateSession) error {
		exact, err := s.LookIdleNames(f.journal)
		requireInstallationPublishFixture(t, err)
		if !exact || len(stages) != 0 {
			t.Fatal("look did not report exact names without settling them")
		}
		return s.RestoreIdleNames(f.journal)
	}))
	want := []string{"settle entry sync", "settle entry readback", "idle names before binding",
		"settle binding sync", "settle binding readback", "idle names final readback"}
	if !slices.Equal(stages, want) {
		t.Fatalf("settlement order after two cuts = %v, want %v", stages, want)
	}
	bindingTestIs(t, f.root, f.record(f.target, 8))
	requireIdleNamesNoOperation(t, f.root)
}

func TestUpdateIdleNamesSettlementSyncFailure(t *testing.T) {
	for _, name := range []string{"entry", "binding"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateProjectionFixture(t)
			f.putEntry(t, updateProjectionText(f.target))
			f.putRecord(t, f.record(f.target, 7))
			before := installationSnapshot(t, f.root)
			var private *updateSession
			var reset func()
			var synced, reread bool
			got := f.run(t, func(stage string) error {
				switch stage {
				case "settle " + name + " sync":
					synced = true
					if name == "entry" {
						// An O_PATH descriptor identifies the same held directory
						// and supports readlinkat but cannot be synced.
						original := private.writer.dir
						fd, err := unix.Open(f.root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
						requireInstallationPublishFixture(t, err)
						pathOnly := os.NewFile(uintptr(fd), f.root)
						private.writer.dir = pathOnly
						reset = func() {
							private.writer.dir = original
							requireInstallationPublishFixture(t, pathOnly.Close())
						}
					} else {
						// The service directory is outside the writer fences, so
						// this stops its sync without losing one of those holds.
						service := filepath.Join(f.root, "service")
						requireInstallationPublishFixture(t, os.Chmod(service, 0300))
						reset = func() { requireInstallationPublishFixture(t, os.Chmod(service, 0700)) }
					}
					requireInstallationPublishFixture(t, private.check(t.Context()))
				case "settle " + name + " readback":
					reread = true
				}
				return nil
			}, func(s UpdateSession) error {
				private = s.HostSession.(*updateSession)
				defer func() {
					if reset != nil {
						reset()
					}
				}()
				return s.RestoreIdleNames(f.journal)
			})
			if got != ReasonStateIO || !synced || reread || !f.pair.PublicationUnproved() {
				t.Fatalf("failed settlement sync returned %v, reached sync = %t, reread = %t, pair unproved = %t",
					got, synced, reread, f.pair.PublicationUnproved())
			}
			requireUnchangedInstallation(t, f.root, before)
			requireIdleNamesNoOperation(t, f.root)
		})
	}
}
