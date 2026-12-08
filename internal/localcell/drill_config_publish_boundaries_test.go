//go:build linux || windows

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func drillPublishPrepare(ctx context.Context, t *testing.T, r *drillReserveRun, lock *operationLock, source func(context.Context) (net.Listener, error)) (*drillStartupHandoff, error) {
	t.Helper()
	h, err := r.c.prepareDrillStartupWithSource(ctx, lock, drillSequenceID, r.id, r.operation, r.allowance, source)
	if h != nil {
		t.Cleanup(func() {
			if h.state != nil {
				_ = h.close()
			}
		})
	}
	return h, err
}

func drillPublishPlant(t *testing.T, root *os.Root, name string, data []byte) {
	t.Helper()
	f := drillCopyFixtureCreate(t, root, name)
	drillCopyFixtureWrite(t, f, data)
	drillAssert(t, f.Close() == nil, "publication fixture could not close its planted name")
}

func testDrillPublishBeforeCreate(t *testing.T, checkTree bool) {
	for _, row := range []struct {
		name, reason string
		calls        int
	}{
		{"lock_missing", "lock_required", 0},
		{"source_intent", "source_intent", 0},
		{"source_not_cold", "source_not_cold", 0},
		{"source_ports", "source_ports", 0},
		{"record_binding", "record_binding", 0},
		{"clone_changed", "copy_mismatch", 0},
		{"config_unreadable", "config_unreadable", 0},
		{"admission_cut", "", 0},
		{"source_error", "endpoint_unavailable", 1},
		{"exhausted", "endpoint_unavailable", 16},
		{"after_guard_cut", "", 1},
		{"extra_name", "target_exists", 1},
		{"missing_name", "target_exists", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, recovery := drillStartupFixture(t, func(c *Cell) {
				if row.name == "config_unreadable" {
					drillStartupAutoFile(t, c)
				}
			}, func(v *checkpointVerifyCase) {
				if row.name == "source_ports" {
					var m Manifest
					drillAssert(t, json.Unmarshal(v.read("manifest.json"), &m) == nil, "publication fixture could not decode the kept manifest")
					m.Ports.WorkerMetrics = 65536
					v.document("manifest.json", m)
					v.contentSeal("manifest.json")
				}
			})
			root, err := recovery.OpenRoot(drillSequenceID)
			drillAssert(t, err == nil, "publication fixture could not hold the refusal directory")
			t.Cleanup(func() { _ = root.Close() })
			lock := r.lock
			candidatePort := 65535
			switch row.name {
			case "exhausted":
				var m Manifest
				drillAssert(t, json.Unmarshal(r.read("manifest.json"), &m) == nil, "publication fixture could not read the excluded port")
				candidatePort = m.Ports.Postgres
			case "lock_missing":
				lock = nil
			case "source_intent":
				drillStartupService(t, r, false)
			case "source_not_cold":
				checkpointWrite(t, r.c, "pg/postmaster.pid", "2147483647\n")
			case "record_binding":
				record, parseErr := drillParseRecord(drillCopyFixtureBytes(t, root, drillRootRecordName))
				drillAssert(t, parseErr == nil, "publication fixture could not parse its binding")
				record.OperationID += "_other"
				drillStartupWriteRecord(t, recovery, record)
			case "clone_changed":
				drillAssert(t, root.WriteFile(drillReserveClone+"/pg/PG_VERSION", []byte("15\n"), 0o600) == nil, "publication fixture could not change the clone")
			}

			before := checkpointTreeState(t, r.c)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			operation, cancel := context.WithCancel(r.ctx)
			t.Cleanup(cancel)
			var given []*drillCountingListener
			entered := 0
			step := drillStartupProbe{operation, func(stack string) {
				switch {
				case row.name == "config_unreadable" && strings.HasPrefix(stack, "drillCopyContextResult|drillReadStartupFile|"):
					if entered == 0 {
						drillAssert(t, recovery.Remove(startupClone) == nil, "publication fixture could not remove the inventoried startup file")
						delete(before, "recovery/"+startupClone)
					}
					entered++
				case row.name == "after_guard_cut" && len(given) == 1 && strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).prepareDrillStartupWithSource|"):
					entered++
					cancel()
				}
			}}
			if row.name == "admission_cut" {
				cancel()
			}
			source := func(context.Context) (net.Listener, error) {
				listener := drillFixtureListener(candidatePort)
				given = append(given, listener)
				switch row.name {
				case "source_error":
					return listener, errors.New("candidate fixture failed")
				case "extra_name":
					drillPublishPlant(t, root, "fixture.extra", []byte("foreign entry"))
					before = checkpointTreeState(t, r.c)
				case "missing_name":
					drillAssert(t, root.Remove(drillReserveAllowance) == nil, "publication fixture could not remove the allowance")
					before = checkpointTreeState(t, r.c)
				}
				return listener, nil
			}
			h, err := drillPublishPrepare(step, t, r, lock, source)
			if checkTree {
				after := checkpointTreeState(t, r.c)
				if !maps.Equal(before, after) || !slices.Equal(record, drillCopyFixtureBytes(t, root, drillRootRecordName)) {
					t.Fatalf("%s changed the tree before its first create", row.name)
				}
			} else {
				if len(given) != row.calls {
					t.Fatalf("%s asked for a different number of candidates", row.name)
				}
				for _, listener := range given {
					if listener.closes != 1 {
						t.Fatalf("%s did not close every candidate exactly once", row.name)
					}
				}
			}
			refused := err == (drillStartupError{reason: row.reason})
			if row.reason == "" {
				refused = errors.Is(err, context.Canceled)
			}
			if h != nil || !refused {
				t.Fatalf("%s did not refuse before its first create", row.name)
			}
			if row.name == "config_unreadable" || row.name == "after_guard_cut" {
				drillAssert(t, entered == 1, "publication fixture did not visit the intended refusal boundary once")
			}
		})
	}
}

func testDrillPublishFootprint(t *testing.T) {
	for _, row := range []struct {
		name string
		move bool
		add  int
	}{{"exact", false, 0}, {"five", true, 0}, {"seven", false, 1}, {"wrong_name", true, 1}, {"many", false, 16}} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			listener := drillFixtureListener(65535)
			observed := 0
			probe := drillStartupProbe{r.ctx, func(stack string) {
				if !strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).checkDrillProfileRecord|") {
					return
				}
				observed++
				if observed != 1 {
					return
				}
				if row.move {
					drillAssert(t, root.Remove(drillReserveAllowance) == nil, "footprint fixture could not remove the allowance")
				}
				for i := range row.add {
					drillPublishPlant(t, root, "fixture.extra"+strconv.Itoa(i), []byte("foreign entry"))
				}
			}}
			h, err := drillPublishPrepare(probe, t, r, r.lock, func(context.Context) (net.Listener, error) { return listener, nil })
			want := []string{drillRootRecordName, drillReserveClone, drillLaunchHBA, drillLaunchIdent}
			if !row.move {
				want = append(want, drillReserveAllowance)
			}
			for i := range row.add {
				want = append(want, "fixture.extra"+strconv.Itoa(i))
			}
			if row.name == "exact" {
				if h == nil || err != nil || observed != 2 || listener.closes != 0 {
					t.Fatal("publication refused the exact six-name footprint")
				}
				drillAssert(t, h.close() == nil, "exact footprint handoff could not close")
				want = append(want, drillLaunchConfig)
			} else {
				if h != nil || err != (drillStartupError{reason: "profile_rebound"}) || observed != 1 {
					t.Fatalf("publication accepted the %s footprint", row.name)
				}
				want = append(want, drillLaunchPending)
			}
			drillPublishNames(t, root, want...)
			drillAssert(t, listener.closes == 1, "footprint row did not close its candidate once")
			drillPublishRecordUnchanged(t, root, record)
		})
	}
}

func drillPublishNames(t *testing.T, root *os.Root, want ...string) {
	t.Helper()
	names, err := drillRootNames(root)
	slices.Sort(names)
	slices.Sort(want)
	drillAssert(t, err == nil && slices.Equal(names, want), "publication left a different namespace")
}

func testDrillPublishPortExtremes(t *testing.T) {
	for _, port := range []int{1024, 65535} {
		t.Run(strconv.Itoa(port), func(t *testing.T) {
			r, root := drillPublishFixture(t)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			listener := drillFixtureListener(port)
			calls := 0
			h, err := drillPublishPrepare(r.ctx, t, r, r.lock, func(context.Context) (net.Listener, error) {
				calls++
				return listener, nil
			})
			if err != nil || h == nil || h.guard == nil || h.guard.listener != listener ||
				int(h.guard.endpoint.Port()) != port || calls != 1 || listener.closes != 0 ||
				!slices.Contains(strings.Split(string(drillCopyFixtureBytes(t, root, drillLaunchConfig)), "\n"), "port="+strconv.Itoa(port)) {
				t.Fatalf("publication did not render and hold port %d", port)
			}
			drillAssert(t, h.close() == nil && listener.closes == 1, "port extreme did not close its guard once")
			drillPublishRecordUnchanged(t, root, record)
		})
	}
}

func testDrillPublishStageName(t *testing.T) {
	t.Run("create_refusal_stops_before_write", testDrillPublishCreateRefusal)
	for _, name := range []string{drillLaunchConfig, "fixture.unknown"} {
		t.Run(name, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			s, err := drillStartupAdmit(r.ctx, r, r.lock)
			drillAssert(t, s != nil && err == nil, "stage name fixture could not admit the verified clone")
			t.Cleanup(func() { _ = s.close() })
			f, err := r.c.stageDrillConfig(r.ctx, s, name, []byte("fixture"))
			if f != nil {
				_ = f.Close()
			}
			_, statErr := root.Lstat(name)
			if f != nil || err != (drillStartupError{reason: "profile_io"}) || !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("staging created a file for the forbidden name %s", name)
			}
		})
	}
}

func testDrillPublishCloseErrors(t *testing.T) {
	t.Run("handoff_without_listener", testDrillPublishReleasedListener)
	t.Run("failed_state_and_listener", testDrillPublishClosePriority)
	t.Run("publisher_primary_reason", testDrillPublishPrimaryReason)
	t.Run("staging_writer_released_on_refusal", testDrillPublishStagingWriterClose)
	for _, name := range []string{drillLaunchConfig, drillLaunchPending, drillLaunchIdent, drillLaunchHBA} {
		t.Run(name, func(t *testing.T) {
			for _, mode := range []string{"close_only", "close_and_cut"} {
				t.Run(mode, func(t *testing.T) {
					r, root := drillPublishFixture(t)
					record := drillCopyFixtureBytes(t, root, drillRootRecordName)
					operation, cancel := context.WithCancel(r.ctx)
					t.Cleanup(cancel)
					listener := drillFixtureListener(65535)
					counts := make(map[string]int)
					handles := make(map[*os.File]int)
					raised, cuts := 0, 0
					ctx := drillStartupProbe{operation, func(stack string) {
						if mode == "close_and_cut" && strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).publishDrillConfig.func1|") {
							drillAssert(t, raised == 1, "context cut preceded the close failure")
							cuts++
							cancel()
						}
					}}
					writers := make(map[*os.File]string)
					stages := []string{drillLaunchHBA, drillLaunchIdent, drillLaunchPending}
					drillConfigWrite = func(f *os.File, data []byte) (int, error) {
						if len(writers) == len(stages) {
							t.Fatal("publication fixture saw an extra writer")
						}
						writers[f] = stages[len(writers)]
						return f.Write(data)
					}
					drillConfigClose = func(f *os.File) error {
						base, writer := writers[f]
						if !writer {
							base = drillLaunchConfig
						}
						counts[base]++
						handles[f]++
						if err := f.Close(); err != nil {
							t.Fatal("publication fixture failed the physical close")
						}
						if base != name {
							return nil
						}
						raised++
						return errors.New("profile fixture close failed")
					}
					h, err := drillPublishPrepare(ctx, t, r, r.lock, func(context.Context) (net.Listener, error) { return listener, nil })
					refused := err == (drillStartupError{reason: "profile_io"})
					if mode == "close_and_cut" {
						refused = cuts == 1 && errors.Is(err, context.Canceled)
					}
					if h != nil || !refused || raised != 1 {
						t.Fatalf("%s did not preserve the %s result", name, mode)
					}
					want := map[string]int{drillLaunchConfig: 1, drillLaunchPending: 1, drillLaunchIdent: 1, drillLaunchHBA: 1}
					drillAssert(t, maps.Equal(counts, want) && len(handles) == len(want), "publication close did not visit every handle once")
					for handle, calls := range handles {
						// A closed file's Stat does not answer os.ErrClosed on Windows; a second Close does on every system.
						drillAssert(t, calls == 1 && errors.Is(handle.Close(), os.ErrClosed), "publication close left a live or repeated handle")
					}
					drillAssert(t, listener.closes == 1, "close error did not release its candidate once")
					drillPublishRecordUnchanged(t, root, record)
				})
			}
		})
	}
}

func testDrillPublishRecordUnchanged(t *testing.T) {
	t.Run("rebound_between_proofs", testDrillPublishRecordBetweenProofs)
	t.Run("decoded_record_differs", testDrillPublishDecodedRecordDiffers)
	for _, stage := range []string{"success", "stage", "rename", "published"} {
		t.Run(stage, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			fault := errors.New("record invariance fixture fault")
			calls := 0
			switch stage {
			case "stage":
				drillConfigSync = func(*os.File) error { calls++; return fault }
			case "rename":
				drillConfigRenameFault = func(*os.Root) error { calls++; return fault }
			case "published":
				drillConfigReopenFault = func(*os.Root) error { calls++; return fault }
			}
			listener := drillFixtureListener(65535)
			h, err := drillPublishPrepare(r.ctx, t, r, r.lock,
				func(context.Context) (net.Listener, error) { return listener, nil })
			if stage == "success" {
				drillAssert(t, h != nil && err == nil && calls == 0 && h.close() == nil, "record fixture did not publish successfully")
			} else {
				drillAssert(t, h == nil && err == (drillStartupError{reason: "profile_io"}) && calls == 1,
					"record fixture did not reach its publication fault exactly once")
			}
			drillAssert(t, listener.closes == 1, "record invariance path did not close its candidate once")
			drillPublishRecordUnchanged(t, root, record)
		})
	}
}
