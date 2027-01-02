//go:build linux || darwin

package trust

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoadedHostReader(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		requireLoadedHostRefusal(t, "I2 missing", filepath.Join(t.TempDir(), "missing"))
	})
	t.Run("folder", func(t *testing.T) {
		requireLoadedHostRefusal(t, "I2 folder", t.TempDir())
	})
	t.Run("other_owner", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("NOT RUN: I3 needs an ordinary user and a root-owned shell")
		}
		info, err := os.Stat("/bin/sh")
		if err != nil || !info.Mode().IsRegular() || privateOwned(info) {
			t.Fatal("I3 the system shell did not isolate ownership")
		}
		requireLoadedHostRefusal(t, "I3 other owner", "/bin/sh")
	})
	t.Run("too_large", func(t *testing.T) {
		const limit = 2147483648
		if MaxArchiveBytes != limit {
			t.Fatal("I4 host image limit differs from 2 GiB")
		}
		path := filepath.Join(t.TempDir(), "sparse")
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal("I4 could not create the sparse image")
		}
		truncateErr := f.Truncate(2147483649)
		if closeErr := f.Close(); truncateErr != nil || closeErr != nil {
			t.Fatal("I4 could not size the sparse image")
		}
		requireLoadedHostRefusal(t, "I4 too large", path)
	})
	t.Run("link", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "image")
		data := []byte("image")
		if os.WriteFile(path, data, 0644) != nil || os.Symlink(path, path+".link") != nil {
			t.Fatal("I5 could not create the image and link")
		}
		image, err := readLoadedHost(path + ".link")
		if err != nil || image.Size != int64(len(data)) || image.Digest != digestBytes(data) {
			t.Fatal("I5 following the link did not return the image bytes")
		}
	})
}

func requireLoadedHostRefusal(t *testing.T, row, path string) {
	t.Helper()
	if image, err := readLoadedHost(path); err != ReasonPayloadIdentity || image != (HostIdentity{}) {
		t.Fatalf("%s did not refuse with a zero image: %s", row, reasonOf(err))
	}
}

type runningHostClaim struct {
	generation string
	executable string
	image      HostIdentity
}

func (claim runningHostClaim) observe(ctx context.Context, root string) (HostStart, error) {
	return observeRunningHost(ctx, root, claim.generation, claim.executable, false, func() (HostIdentity, error) {
		return claim.image, nil
	})
}

func TestHostDecision(t *testing.T) {
	const (
		older    = "stable-1-0000000000000001"
		previous = "stable-2-0000000000000002"
		active   = "stable-3-0000000000000003"
		other    = "stable-4-0000000000000004"
	)
	pairActive := HandoffPredecessor{Generation: active, Revision: 12}
	binding := strings.Repeat("d", 64)
	acceptedRow := func(name, state string, revision uint64, predecessor HandoffPredecessor) HandoffRecord {
		receipt := funnelFixtureReceipt(name)
		receipt.Host = "/srv/cell/payload/" + name + "/host"
		receipt.Identity.Size = 4
		receipt.Identity.Digest = digestBytes([]byte("data"))
		return HandoffRecord{State: state, Revision: revision, Predecessor: &predecessor, Receipt: receipt, StagingAnchor: funnelFixtureAnchor(name)}
	}
	terminal := func(state string, bound bool) HandoffRecord {
		row := HandoffRecord{State: state, StagingAnchor: funnelFixtureAnchor(other)}
		if state != "staged" {
			row.Predecessor = &pairActive
		}
		if bound {
			row.UpdateBinding = &binding
		}
		return row
	}
	run := func(label, generation string, journal HandoffJournal, edit func(*runningHostClaim), want error, marked bool, replace bool) {
		t.Run(label, func(t *testing.T) {
			raw, err := encodeHandoffJournal(journal)
			if err != nil {
				t.Fatalf("D1 %s could not encode the decision fixture", label)
			}
			journal, err = decodeHandoffJournal(raw)
			if err != nil {
				t.Fatalf("D1 %s could not decode the decision fixture", label)
			}
			claim := runningHostClaim{generation: generation, executable: "/srv/cell/payload/" + generation + "/host",
				image: HostIdentity{Device: 10, Inode: 20, Size: 4, Digest: digestBytes([]byte("data"))}}
			if receipt := journal.Generations[generation].Receipt; receipt != nil {
				claim.executable = receipt.Host
				claim.image.Size, claim.image.Digest = receipt.Identity.Size, receipt.Identity.Digest
			}
			if edit != nil {
				edit(&claim)
			}
			var receipt *ActivationReceipt
			if replace {
				receipt = journal.Generations[active].Receipt
			}
			if got, err := decideHostStart(journal, generation, claim.executable, claim.image, marked); got != receipt || err != want {
				t.Fatalf("D1 %s decision was %v with target present %t, want %v with target present %t", label, err, got != nil, want, receipt != nil)
			}
		})
	}
	empty := func() HandoffJournal {
		return HandoffJournal{Version: 2, Revision: 20, Generations: map[string]HandoffRecord{}}
	}
	base := func() HandoffJournal {
		journal := empty()
		journal.Generations[older] = acceptedRow(older, "superseded", 3, HandoffPredecessor{})
		journal.Generations[previous] = acceptedRow(previous, "superseded", 7, HandoffPredecessor{Generation: older, Revision: 3})
		journal.Generations[active] = acceptedRow(active, "activated", 12, HandoffPredecessor{Generation: previous, Revision: 7})
		return journal
	}
	run("6_empty", other, empty(), nil, ReasonHandoffTransition, false, false)
	for _, state := range []string{"staged", "activating", "faulted"} {
		journal := empty()
		row := terminal(state, false)
		if row.Predecessor != nil {
			row.Predecessor = &HandoffPredecessor{}
		}
		journal.Generations[other] = row
		run("6_"+state, other, journal, nil, ReasonHandoffTransition, false, false)
	}
	for _, mode := range []string{"bound", "unbound"} {
		journal := base()
		journal.Generations[other] = terminal("activating", mode == "bound")
		run("7_own_"+mode, active, journal, nil, ReasonHandoffTransition, false, false)
		run("7_previous_"+mode, previous, journal, nil, ReasonHandoffTransition, false, false)
		run("7_other_"+mode, other, journal, nil, ReasonHandoffTransition, false, false)
	}
	run("8_own", active, base(), nil, nil, false, false)
	withFault := base()
	withFault.Generations[other] = terminal("faulted", true)
	run("8_faulted", active, withFault, nil, nil, false, false)
	run("10_superseded", previous, base(), nil, nil, false, true)
	run("9_superseded", previous, base(), nil, ReasonHandoverRepeated, true, false)
	retired := base()
	for _, name := range []string{older, previous} {
		row := retired.Generations[name]
		row.State = "retired"
		retired.Generations[name] = row
	}
	run("10_retired", previous, retired, nil, nil, false, true)
	run("9_retired", previous, retired, nil, ReasonHandoverRepeated, true, false)
	staged := base()
	staged.Generations[other] = terminal("staged", false)
	run("11_staged", other, staged, nil, ReasonPayloadIdentity, false, false)
	run("11_faulted", other, withFault, nil, ReasonPayloadIdentity, false, false)
	run("11_older", older, base(), nil, ReasonPayloadIdentity, false, false)
	sameRevision := base()
	sameRevision.Generations[older] = acceptedRow(older, "superseded", 7, HandoffPredecessor{})
	run("11_older_same_revision", older, sameRevision, nil, ReasonPayloadIdentity, false, false)
	run("11_older_retired", older, retired, nil, ReasonPayloadIdentity, false, false)
	run("11_unknown", other, base(), nil, ReasonPayloadIdentity, false, false)
	otherPath := base()
	otherPath.Generations[active].Receipt.Host = "/srv/cell/payload/" + other + "/host"
	run("11_other_with_active_receipt_path", other, otherPath, nil, ReasonPayloadIdentity, false, false)
	missingPrevious := base()
	delete(missingPrevious.Generations, previous)
	run("11_previous_missing_row", previous, missingPrevious, nil, ReasonPayloadIdentity, false, false)
	wrongRevision := base()
	wrongRevision.Generations[active].Predecessor.Revision--
	run("11_previous_revision", previous, wrongRevision, nil, ReasonPayloadIdentity, false, false)
	wrongArgs := base()
	wrongArgs.Generations[previous].Receipt.Args = []string{"argument"}
	run("11_previous_argument", previous, wrongArgs, nil, ReasonPayloadIdentity, false, false)
	for _, row := range []struct {
		name string
		edit func(*runningHostClaim)
	}{
		{"digest", func(c *runningHostClaim) { c.image.Digest = digestBytes([]byte("edit")) }},
		{"size", func(c *runningHostClaim) { c.image.Size++ }},
		{"path", func(c *runningHostClaim) { c.executable += ".different" }},
	} {
		run("11_previous_"+row.name, previous, base(), row.edit, ReasonPayloadIdentity, false, false)
		run("11_own_"+row.name, active, base(), row.edit, ReasonPayloadIdentity, false, false)
	}
	noPrevious := base()
	*noPrevious.Generations[active].Predecessor = HandoffPredecessor{}
	run("11_no_previous", older, noPrevious, nil, ReasonPayloadIdentity, false, false)
	t.Run("11_active_argument", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		editHostStartJournal(t, f, func(j *HandoffJournal) {
			j.Generations[f.generation.Name].Receipt.Args = []string{"argument"}
		})
		journal, err := readHostJournal(f.root)
		if err != nil {
			t.Fatalf("D1 active argument: narrow journal reader refused: %s", reasonOf(err))
		}
		image, err := readHostIdentity(f.host)
		if err != nil {
			t.Fatal("D1 active argument: could not read fixture host image")
		}
		if target, err := decideHostStart(journal.journal, f.generation.Name, f.host, image, false); err != nil || target != nil {
			t.Fatalf("D1 active argument: narrow decision refused: %s", reasonOf(err))
		}
		// The full observation rejects the activated receipt's arguments.
		claim := runningHostClaim{generation: f.generation.Name, executable: f.host, image: image}
		got, err := claim.observe(t.Context(), f.root)
		requireRunningRefusal(t, "D1 active argument in full observation", got, err, ReasonPayloadIdentity)
	})
	t.Run("damaged_channel_before_active_arguments", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		editHostStartJournal(t, f, func(j *HandoffJournal) {
			j.Generations[f.generation.Name].Receipt.Args = []string{"argument"}
		})
		channel := filepath.Join(f.root, "channel", "receipt.json")
		if os.WriteFile(channel, []byte(`{"format_version":99}`), 0600) != nil {
			t.Fatal("could not damage the channel receipt")
		}
		image, err := readHostIdentity(f.host)
		if err != nil {
			t.Fatal("could not read the fixture host")
		}
		claim := runningHostClaim{generation: f.generation.Name, executable: f.host, image: image}
		got, err := claim.observe(t.Context(), f.root)
		requireRunningRefusal(t, "damaged channel with active receipt arguments", got, err, ReasonStateInvalid)
	})
}

func hostDecisionFixture(t *testing.T) (string, runningHostClaim, runningHostClaim, runningHostClaim) {
	t.Helper()
	root, previous, active := handoffSupersededFixture(t)
	journal, err := loadHandoff(root)
	if err != nil {
		t.Fatal("D2–D5 could not read the fixture journal")
	}
	claim := func(g Generation) runningHostClaim {
		receipt := journal.Generations[g.Name].Receipt
		return runningHostClaim{generation: g.Name, executable: receipt.Host, image: receipt.Identity}
	}
	own, prior := claim(active), claim(previous)
	other := "stable-9-0000000000000009"
	foreign := runningHostClaim{generation: other, executable: filepath.Join(root, "payload", other, "host"), image: own.image}
	return root, own, prior, foreign
}

func hostDecisionThreeActivations(t *testing.T) (string, runningHostClaim, runningHostClaim, runningHostClaim) {
	t.Helper()
	f := payloadInput(t)
	activate := func() runningHostClaim {
		t.Helper()
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		requireInstallationPublishFixture(t, err)
		_, receipt, err := Activate(t.Context(), f.root, g.Name, f.clock)
		requireInstallationPublishFixture(t, err)
		return runningHostClaim{generation: g.Name, executable: receipt.Host, image: receipt.Identity}
	}
	older := activate()
	f = payloadNext(t, f, 2)
	prior := activate()
	f = payloadNext(t, f, 3)
	own := activate()
	journal, err := loadHandoff(f.root)
	requireInstallationPublishFixture(t, err)
	olderRow, priorRow, ownRow := journal.Generations[older.generation], journal.Generations[prior.generation], journal.Generations[own.generation]
	if olderRow.State != "superseded" || priorRow.State != "superseded" || ownRow.State != "activated" ||
		ownRow.Predecessor == nil || *ownRow.Predecessor != (HandoffPredecessor{Generation: prior.generation, Revision: priorRow.Revision}) {
		t.Fatal("fixture did not retain two superseded generations and select the immediate predecessor")
	}
	return f.root, own, prior, older
}

func runningHostMember(t *testing.T, root string, claim runningHostClaim) string {
	t.Helper()
	text, err := filepath.Rel(root, claim.executable)
	requireInstallationPublishFixture(t, err)
	return text
}

func TestHostDecisionOrder(t *testing.T) {
	for _, row := range []struct {
		name string
		want Reason
	}{
		{"image", ReasonPayloadIdentity},
		{"image_first", ReasonPayloadIdentity},
		{"missing", ReasonInstallationInvalid},
		{"damaged", ReasonStateInvalid},
		{"outdated", ReasonInstallationOutdated},
		{"too_large", ReasonStateIO},
		{"largest", ""},
		{"written", ReasonStateInvalid},
		{"ended", ReasonStateIO},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, own, prior, _ := hostDecisionFixture(t)
			path := filepath.Join(root, "payload", "handoff.json")
			write := func(data []byte) {
				if os.WriteFile(path, data, 0600) != nil {
					t.Fatalf("D2 %s could not write the fixture journal", row.name)
				}
			}
			switch row.name {
			case "image_first", "damaged":
				write([]byte("{"))
			case "missing":
				if os.Remove(path) != nil {
					t.Fatal("D2 missing could not remove the journal")
				}
			case "outdated":
				write([]byte(`{"version":1}`))
			case "too_large", "largest":
				size := 8388608
				if row.name == "too_large" {
					size = 8388609
				}
				data, err := os.ReadFile(path)
				if err != nil || len(data) >= size {
					t.Fatalf("D2 %s could not read a journal to pad", row.name)
				}
				write(append(data, bytes.Repeat([]byte(" "), size-len(data))...))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			wantReads := 1
			if row.name == "ended" {
				cancel()
				wantReads = 0
			}
			reads := 0
			got, err := observeRunningHost(ctx, root, prior.generation, prior.executable, false, func() (HostIdentity, error) {
				reads++
				switch row.name {
				case "image", "image_first":
					return HostIdentity{}, os.ErrInvalid
				case "written":
					write([]byte("{"))
				}
				return prior.image, nil
			})
			if row.name == "largest" {
				requireHandoverStart(t, got, err, own.executable)
			} else {
				requireRunningRefusal(t, "D2 "+row.name, got, err, row.want)
			}
			if reads != wantReads {
				t.Fatalf("D2 %s made %d image reads, want %d", row.name, reads, wantReads)
			}
		})
	}
}

func requireRunningRefusal(t *testing.T, row string, got HostStart, err error, want Reason) {
	t.Helper()
	if err != want || !reflect.DeepEqual(got, HostStart{}) {
		t.Fatalf("%s observation was %s, want %s with a zero start", row, reasonOf(err), want)
	}
}

func TestHostDecisionNarrow(t *testing.T) {
	root, own, prior, foreign := hostDecisionFixture(t)
	programs := []struct {
		name  string
		claim runningHostClaim
		want  Reason
	}{
		{"own", own, ReasonStateInvalid},
		{"previous", prior, ""},
		{"foreign", foreign, ReasonPayloadIdentity},
	}
	t.Run("unreadable", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			paths []string
		}{
			{"channel", []string{"channel/receipt.json"}},
			{"trust", []string{"trust/trust-state.json"}},
			{"both", []string{"channel/receipt.json", "trust/trust-state.json"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				for _, path := range row.paths {
					path := filepath.Join(root, path)
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatalf("D3 %s could not save the fixture record", row.name)
					}
					t.Cleanup(func() {
						if os.WriteFile(path, data, 0600) != nil {
							t.Errorf("D3 %s could not restore the fixture record", row.name)
						}
					})
					if os.WriteFile(path, []byte(`{"format_version":99}`), 0600) != nil {
						t.Fatalf("D3 %s could not damage the fixture record", row.name)
					}
				}
				for _, program := range programs {
					t.Run(program.name, func(t *testing.T) {
						before := installationSnapshot(t, root)
						got, err := program.claim.observe(t.Context(), root)
						if program.name == "previous" {
							requireHandoverStart(t, got, err, own.executable)
						} else {
							requireRunningRefusal(t, "D3 unreadable "+row.name+"/"+program.name, got, err, program.want)
						}
						requireUnchangedInstallation(t, root, before)
					})
				}
			})
		}
	})
	t.Run("structure", func(t *testing.T) {
		for _, file := range []string{
			".witself-installation.json",
			"payload/handoff.json", "trust/trust-state.json", "channel/receipt.json",
			"payload/.handoff.lock", "trust/.trust-state.lock", "channel/.channel-receipt.lock", ".service-host.lock",
		} {
			for _, fault := range []string{"missing", "mode", "hardlink", "symlink"} {
				t.Run(file+"/"+fault, func(t *testing.T) {
					damageHostStructure(t, filepath.Join(root, file), fault, 0600, 0644)
					for _, program := range programs {
						t.Run(program.name, func(t *testing.T) {
							before := installationSnapshot(t, root)
							got, err := program.claim.observe(t.Context(), root)
							requireRunningRefusal(t, "D3 structure "+file+"/"+fault+"/"+program.name, got, err, ReasonInstallationInvalid)
							requireUnchangedInstallation(t, root, before)
						})
					}
				})
			}
		}
		for _, dir := range []string{"payload", "trust", "channel", "root"} {
			for _, fault := range []string{"mode", "symlink"} {
				t.Run(dir+"/"+fault, func(t *testing.T) {
					path, want := filepath.Join(root, dir), ReasonInstallationInvalid
					if dir == "root" {
						path, want = root, ReasonStateIO
					}
					damageHostStructure(t, path, fault, 0700, 0755)
					snapshotRoot := root
					if dir == "root" && fault == "symlink" {
						var err error
						snapshotRoot, err = os.Readlink(root)
						if err != nil {
							t.Fatal("D3 could not read the root link target")
						}
					}
					for _, program := range programs {
						t.Run(program.name, func(t *testing.T) {
							before := installationSnapshot(t, snapshotRoot)
							got, err := program.claim.observe(t.Context(), root)
							requireRunningRefusal(t, "D3 structure "+dir+"/"+fault+"/"+program.name, got, err, want)
							requireUnchangedInstallation(t, snapshotRoot, before)
						})
					}
				})
			}
		}
	})
	t.Run("retired", func(t *testing.T) {
		if fixtureRetire(t.Context(), root, prior.generation, func(context.Context, string) (bool, error) {
			return false, nil
		}) != nil {
			t.Fatal("D3 retired could not retire the preceding generation")
		}
		if _, err := os.Lstat(filepath.Join(root, "payload", prior.generation)); !os.IsNotExist(err) {
			t.Fatal("D3 retired generation folder still exists")
		}
		before := installationSnapshot(t, root)
		got, err := prior.observe(t.Context(), root)
		requireHandoverStart(t, got, err, own.executable)
		requireUnchangedInstallation(t, root, before)
	})
}

func damageHostStructure(t *testing.T, path, fault string, mode, badMode os.FileMode) {
	t.Helper()
	aside := path + ".test-aside"
	switch fault {
	case "mode":
		if os.Chmod(path, badMode) != nil {
			t.Fatalf("D3 %s could not change fixture mode", t.Name())
		}
		t.Cleanup(func() {
			if os.Chmod(path, mode) != nil {
				t.Errorf("D3 %s could not restore fixture mode", t.Name())
			}
		})
	case "hardlink":
		if os.Link(path, aside) != nil {
			t.Fatalf("D3 %s could not create a second link", t.Name())
		}
		t.Cleanup(func() {
			if os.Remove(aside) != nil {
				t.Errorf("D3 %s could not remove the second link", t.Name())
			}
		})
	case "missing", "symlink":
		if os.Rename(path, aside) != nil {
			t.Fatalf("D3 %s could not move the fixture entry aside", t.Name())
		}
		t.Cleanup(func() {
			if os.Rename(aside, path) != nil {
				t.Errorf("D3 %s could not restore the fixture entry", t.Name())
			}
		})
		if fault == "symlink" {
			if os.Symlink(aside, path) != nil {
				t.Fatalf("D3 %s could not replace the fixture entry with a link", t.Name())
			}
			t.Cleanup(func() {
				if os.Remove(path) != nil {
					t.Errorf("D3 %s could not remove the symbolic link", t.Name())
				}
			})
		}
	}
}

func TestHostDecisionAccepts(t *testing.T) {
	root, own, prior, _ := hostDecisionFixture(t)
	entryTestLink(t, root, installationEntryName, runningHostMember(t, root, own))
	own.image.Device++
	own.image.Inode++
	before := installationSnapshot(t, root)
	want, err := ObserveHostStart(t.Context(), root, own.generation, own.executable)
	if err != nil {
		t.Fatalf("D4 full observation control refused: %s", reasonOf(err))
	}
	got, err := own.observe(t.Context(), root)
	journal := handoverJournalFixture(t, root).journal
	predecessor := HandoffPredecessor{Generation: prior.generation, Revision: journal.Generations[prior.generation].Revision}
	if err != nil || !reflect.DeepEqual(got, want) || got.Predecessor != predecessor {
		t.Fatalf("D4 running observation differs from the full observation: %s", reasonOf(err))
	}
	requireUnchangedInstallation(t, root, before)
	t.Run("other_file", func(t *testing.T) {
		if os.WriteFile(own.executable, []byte("edit"), 0755) != nil {
			t.Fatal("D4 other_file could not change the named executable")
		}
		before := installationSnapshot(t, root)
		got, err := own.observe(t.Context(), root)
		requireRunningRefusal(t, "D4 other_file", got, err, ExtractEntryDigest)
		requireUnchangedInstallation(t, root, before)
	})
}

type hostDecisionContext struct {
	context.Context
	checks     int
	beforeFull func()
}

func (c *hostDecisionContext) Err() error {
	c.checks++
	if c.checks == 2 {
		c.beforeFull()
	}
	return c.Context.Err()
}

func TestHostDecisionAcrossFullObservation(t *testing.T) {
	for _, row := range []struct {
		name               string
		changeLoadedDigest bool
		changeLoadedSize   bool
	}{
		{name: "matching_image"},
		{name: "different_image", changeLoadedDigest: true},
		{name: "different_size", changeLoadedSize: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, own, prior, _ := hostDecisionFixture(t)
			entryTestLink(t, root, installationEntryName, runningHostMember(t, root, own))
			want, err := ObserveHostStart(t.Context(), root, own.generation, own.executable)
			if err != nil {
				t.Fatalf("P1 full observation control refused: %s", reasonOf(err))
			}
			path := filepath.Join(root, "payload", "handoff.json")
			genuine, err := os.ReadFile(path)
			if err != nil {
				t.Fatal("P1 could not save the fixture journal")
			}
			journal, err := decodeHandoffJournal(genuine)
			if err != nil {
				t.Fatal("P1 could not decode the fixture journal")
			}
			if row.changeLoadedDigest {
				data, err := os.ReadFile(own.executable)
				if err != nil || len(data) == 0 || int64(len(data)) != own.image.Size {
					t.Fatal("P1 could not read the fixture image to preserve its size")
				}
				data[0] ^= 1
				own.image.Digest = digestBytes(data)
				journal.Generations[own.generation].Receipt.Identity.Digest = own.image.Digest
			}
			if row.changeLoadedSize {
				own.image.Size++
				journal.Generations[own.generation].Receipt.Identity.Size = own.image.Size
			}
			// The image decision precedes the two full reads. Only the full
			// samples can supply the predecessor returned to admission.
			journal.Generations[own.generation].Predecessor.Revision = journal.Generations[prior.generation].Revision - 1
			first, err := encodeHandoffJournal(journal)
			if err != nil || os.WriteFile(path, first, 0600) != nil {
				t.Fatal("P1 could not write the journal for the first observation")
			}
			loads, exchanges := 0, 0
			ctx := &hostDecisionContext{Context: t.Context(), beforeFull: func() {
				if loads != 1 {
					t.Fatal("P1 journal exchange did not follow the loaded image read")
				}
				if current, err := os.ReadFile(path); err != nil || !bytes.Equal(current, first) {
					t.Fatal("P1 first journal was absent at the observation boundary")
				}
				if os.WriteFile(path, genuine, 0600) != nil {
					t.Fatal("P1 could not restore the journal for the full observation")
				}
				exchanges++
			}}
			got, err := observeRunningHost(ctx, root, own.generation, own.executable, false, func() (HostIdentity, error) {
				if ctx.checks != 1 || exchanges != 0 {
					t.Fatal("P1 loaded image read did not precede the journal exchange")
				}
				loads++
				return own.image, nil
			})
			if exchanges != 1 {
				t.Fatalf("P1 journal exchanged %d times, want 1 between observations", exchanges)
			}
			if row.changeLoadedDigest || row.changeLoadedSize {
				requireRunningRefusal(t, "P1 "+row.name, got, err, ReasonPayloadIdentity)
			} else if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("P1 matching loaded image differs from the full observation: %s", reasonOf(err))
			}
		})
	}
}

func TestHostDecisionBinding(t *testing.T) {
	root, own, prior, _ := hostDecisionFixture(t)
	entryTestLink(t, root, installationEntryName, runningHostMember(t, root, prior))
	journal, err := loadHandoff(root)
	if err != nil {
		t.Fatal("D5 could not load binding fixture pairs")
	}
	binding := func(generation string) string {
		return fmt.Sprintf(`{"version":1,"generation":%q,"activation_revision":%d,"record_revision":1}`,
			generation, journal.Generations[generation].Revision)
	}
	service := filepath.Join(root, "service")
	if os.Mkdir(service, 0700) != nil {
		t.Fatal("D5 could not create the service folder")
	}
	path := filepath.Join(service, "binding.json")
	want, err := ObserveHostStart(t.Context(), root, own.generation, own.executable)
	if err != nil {
		t.Fatalf("D5 full observation control refused: %s", reasonOf(err))
	}
	for _, row := range []struct{ name, record string }{
		{"previous", binding(prior.generation)},
		{"active", binding(own.generation)},
		{"absent", ""},
		{"damaged", "{"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.record != "" {
				if os.WriteFile(path, []byte(row.record), 0600) != nil {
					t.Fatalf("D5 %s could not write the binding", row.name)
				}
				t.Cleanup(func() {
					if os.Remove(path) != nil {
						t.Errorf("D5 %s could not remove the fixture binding", row.name)
					}
				})
			}
			t.Run("own", func(t *testing.T) {
				before := installationSnapshot(t, root)
				got, err := own.observe(t.Context(), root)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("D5 %s binding affected the activated program: %s", row.name, reasonOf(err))
				}
				requireUnchangedInstallation(t, root, before)
			})
			t.Run("previous", func(t *testing.T) {
				before := installationSnapshot(t, root)
				got, err := prior.observe(t.Context(), root)
				requireHandoverStart(t, got, err, own.executable)
				requireUnchangedInstallation(t, root, before)
			})
		})
	}
}

func TestRunningHostEntry(t *testing.T) {
	for _, name := range []string{
		"active", "previous", "retired_dangling", "older_generation", "wrong_active_member", "wrong_previous_member",
		"absolute", "unclean", "too_long", "absent", "foreign_owner", "regular_object", "directory", "temporary_ignored",
		"previous_wrong_revision", "previous_missing_row", "active_missing_previous_row", "previous_distinct_layout",
		"previous_bad_receipt", "previous_arguments",
	} {
		t.Run(name, func(t *testing.T) {
			var root string
			var own, prior, older runningHostClaim
			if name == "older_generation" {
				root, own, prior, older = hostDecisionThreeActivations(t)
			} else {
				root, own, prior, _ = hostDecisionFixture(t)
			}
			text := runningHostMember(t, root, own)
			want := ReasonEntryInvalid
			switch name {
			case "active", "temporary_ignored", "active_missing_previous_row":
				want = ""
			case "previous", "retired_dangling", "previous_distinct_layout":
				text, want = runningHostMember(t, root, prior), ""
			case "older_generation":
				text = runningHostMember(t, root, older)
			case "wrong_active_member":
				text += ".other"
			case "wrong_previous_member":
				text = runningHostMember(t, root, prior) + ".other"
			case "absolute":
				text = own.executable
			case "unclean":
				text = "payload/./" + strings.TrimPrefix(text, "payload/")
			case "previous_wrong_revision", "previous_missing_row", "previous_bad_receipt", "previous_arguments":
				text = runningHostMember(t, root, prior)
			}
			journal := handoverJournalFixture(t, root).journal
			activeRow := journal.Generations[own.generation]
			previousRow := journal.Generations[prior.generation]
			switch name {
			case "retired_dangling":
				retireHandoverFixture(t, root, prior)
			case "previous_wrong_revision":
				activeRow.Predecessor.Revision--
				requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &journal))
			case "previous_missing_row", "active_missing_previous_row":
				delete(journal.Generations, prior.generation)
				requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &journal))
			case "previous_distinct_layout", "previous_bad_receipt", "previous_arguments":
				switch name {
				case "previous_distinct_layout":
					previousRow.Receipt.Host = filepath.Join(root, "payload", prior.generation, "old-layout", "host")
					prior.executable = previousRow.Receipt.Host
					text = runningHostMember(t, root, prior)
				case "previous_bad_receipt":
					previousRow.Receipt.Host = filepath.Dir(root) + string(filepath.Separator) + "another" + string(filepath.Separator) + text
				case "previous_arguments":
					previousRow.Receipt.Args = []string{"argument"}
				}
				requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &journal))
			}
			entry := filepath.Join(root, installationEntryName)
			switch name {
			case "absent":
			case "regular_object":
				requireInstallationPublishFixture(t, os.WriteFile(entry, nil, 0600))
			case "directory":
				requireInstallationPublishFixture(t, os.Mkdir(entry, 0700))
			case "too_long":
				if !entryTestLongLink(t, root, text+strings.Repeat("a", 1025)) {
					t.Skip("NOT RUN: filesystem cannot store an overlong entry")
				}
			default:
				entryTestLink(t, root, installationEntryName, text)
			}
			if name == "foreign_owner" {
				if os.Geteuid() != 0 {
					t.Skip("NOT RUN: creating a foreign-owned symlink needs root")
				}
				requireInstallationPublishFixture(t, os.Lchown(entry, 65534, -1))
			}
			if name == "temporary_ignored" {
				requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, installationEntryTemporary), 0700))
			}

			holdHandoverLock(t, root)
			before := installationSnapshot(t, root)
			named, err := ObserveHostStart(t.Context(), root, own.generation, own.executable)
			if err != nil || named.Predecessor != *activeRow.Predecessor {
				t.Fatalf("named observation depended on the entry or lost the predecessor: %s", reasonOf(err))
			}
			got, err := own.observe(t.Context(), root)
			if want != "" {
				requireRunningRefusal(t, "running host entry", got, err, want)
			} else if err != nil || !reflect.DeepEqual(got, named) {
				t.Fatalf("running host refused its recorded entry: %s", reasonOf(err))
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
	t.Run("first_activation", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		entryTestLink(t, f.root, installationEntryName, runningHostMember(t, f.root, runningHostClaim{executable: f.host}))
		holdHandoverLock(t, f.root)
		image, err := readHostIdentity(f.host)
		requireInstallationPublishFixture(t, err)
		claim := runningHostClaim{f.generation.Name, f.host, image}
		got, err := claim.observe(t.Context(), f.root)
		if err != nil || got.Revision == 0 || got.Predecessor != (HandoffPredecessor{}) {
			t.Fatalf("first activated host did not accept its entry and empty predecessor: %s", reasonOf(err))
		}
		requireInstallationPublishFixture(t, os.Remove(filepath.Join(f.root, installationEntryName)))
		entryTestLink(t, f.root, installationEntryName, entryTestText)
		got, err = claim.observe(t.Context(), f.root)
		requireRunningRefusal(t, "first activation with another entry", got, err, ReasonEntryInvalid)
	})
	for _, name := range []string{"valid_to_valid", "invalid_to_valid", "invalid_text_changed", "absent_to_plain_file", "overlong_text_changed"} {
		t.Run(name, func(t *testing.T) {
			root, own, prior, _ := hostDecisionFixture(t)
			first := runningHostMember(t, root, own)
			second := runningHostMember(t, root, prior)
			switch name {
			case "absent_to_plain_file":
			case "valid_to_valid":
				entryTestLink(t, root, installationEntryName, first)
			case "invalid_to_valid", "invalid_text_changed":
				first = "invalid-first"
				if name == "invalid_text_changed" {
					second = "invalid-second"
				}
				entryTestLink(t, root, installationEntryName, first)
			case "overlong_text_changed":
				prefix := first + strings.Repeat("a", 1025)
				if !entryTestLongLink(t, root, prefix+"1") {
					t.Skip("NOT RUN: filesystem cannot store an overlong entry")
				}
				second = prefix + "2"
			}
			holdHandoverLock(t, root)
			reads := 0
			got, err := observeHostStartWithReaders(t.Context(), root, own.generation, own.executable, readHostIdentity,
				func(root string) (ChannelReceipt, error) {
					reads++
					if reads == 2 {
						entry := filepath.Join(root, installationEntryName)
						if name == "absent_to_plain_file" {
							requireInstallationPublishFixture(t, os.WriteFile(entry, nil, 0600))
						} else {
							requireInstallationPublishFixture(t, os.Remove(entry))
							entryTestLink(t, root, installationEntryName, second)
						}
					}
					return ReadChannelReceipt(root)
				}, &own.image)
			assertHostStartRefused(t, "changed entry before interpretation", got, err, ReasonStateInvalid)
			if reads != 2 {
				t.Fatalf("observation read the records %d times, want 2", reads)
			}
		})
	}
}

func TestRunningHostPredecessorChange(t *testing.T) {
	root, own, _, _ := hostDecisionFixture(t)
	entryTestLink(t, root, installationEntryName, runningHostMember(t, root, own))
	journal := handoverJournalFixture(t, root).journal
	row := journal.Generations[own.generation]
	changed := *row.Predecessor
	changed.Revision--
	if changed.Revision == 0 {
		t.Fatal("fixture needs a nonzero changed predecessor revision")
	}
	row.Predecessor = &changed
	journal.Generations[own.generation] = row
	replacement, err := encodeHandoffJournal(journal)
	requireInstallationPublishFixture(t, err)
	holdHandoverLock(t, root)
	reads := 0
	got, err := observeHostStartWithReaders(t.Context(), root, own.generation, own.executable, readHostIdentity,
		func(root string) (ChannelReceipt, error) {
			reads++
			if reads == 2 {
				writeHandoverFixture(t, filepath.Join(root, "payload", "handoff.json"), replacement)
			}
			return ReadChannelReceipt(root)
		}, &own.image)
	assertHostStartRefused(t, "changed predecessor at the same journal revision", got, err, ReasonStateInvalid)
	if reads != 2 {
		t.Fatalf("observation read the records %d times, want 2", reads)
	}
}

func TestReadRegistrationActivationEntryFailure(t *testing.T) {
	root, own, _, _ := hostDecisionFixture(t)
	missing, err := ReadRegistrationActivation(root, testInstallationID)
	if err != nil || !missing.EntryRead || missing.EntryMatches() {
		t.Fatalf("missing entry was not read as absent: %v", err)
	}
	entryTestLink(t, root, installationEntryName, runningHostMember(t, root, own))
	control, err := ReadRegistrationActivation(root, testInstallationID)
	if err != nil || !control.EntryRead || !control.EntryMatches() {
		t.Fatalf("active entry was not explained: %v", err)
	}
	failed, err := readRegistrationActivation(root, testInstallationID, func(string) (installationEntryFound, error) {
		// Preserve the value to check that a failed read cannot explain it.
		return control.entry, ReasonStateIO
	})
	if err != nil || failed.EntryRead || failed.EntryMatches() || failed.ActivationPairs != control.ActivationPairs || failed == missing {
		t.Fatalf("unreadable entry was not distinguished from absence and success: %v", err)
	}
}

func TestReadRegistrationActivationInvalidJournal(t *testing.T) {
	root, own, _, _ := hostDecisionFixture(t)
	writeHandoverFixture(t, filepath.Join(root, "payload", "handoff.json"), []byte("{"))
	before, beforeErr := ReadRegistrationActivation(root, testInstallationID)
	entryTestLink(t, root, installationEntryName, runningHostMember(t, root, own))
	after, afterErr := ReadRegistrationActivation(root, testInstallationID)
	if beforeErr != ReasonStateInvalid || afterErr != beforeErr || !before.EntryRead || !after.EntryRead ||
		before.EntryMatches() || after.EntryMatches() || before == after {
		t.Fatalf("the refused journal hid an entry change: first %v, second %v", beforeErr, afterErr)
	}
}

func TestReadActivationPairs(t *testing.T) {
	t.Run("under_lifetime_lock", func(t *testing.T) {
		root, own, prior, _ := hostDecisionFixture(t)
		journal := handoverJournalFixture(t, root).journal
		if journal.Revision == journal.Generations[own.generation].Revision {
			journal.Revision += 4
			requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &journal))
		}
		want := ActivationPairs{
			InstallationID: testInstallationID, JournalRevision: journal.Revision,
			Active:      HandoffPredecessor{Generation: own.generation, Revision: journal.Generations[own.generation].Revision},
			Predecessor: HandoffPredecessor{Generation: prior.generation, Revision: journal.Generations[prior.generation].Revision},
		}
		for _, name := range []string{"channel/receipt.json", "trust/trust-state.json"} {
			writeHandoverFixture(t, filepath.Join(root, name), []byte("{"))
		}
		entryTestLink(t, root, installationEntryName, "bad-entry")
		bindingTestPut(t, root, "binding.json", "{")
		finish := startWriterPeer(t, root, "host", "")
		before := installationSnapshot(t, root)
		got, err := ReadActivationPairs(root, testInstallationID)
		if err != nil || got != want {
			t.Fatalf("settled selection with another process holding the lifetime lock = %+v, %s, want %+v", got, reasonOf(err), want)
		}
		requireUnchangedInstallation(t, root, before)
		finish(false)
	})
	t.Run("refresh_keeps_pairs", func(t *testing.T) {
		root, own, prior, _ := hostDecisionFixture(t)
		journal := handoverJournalFixture(t, root).journal
		row := journal.Generations[own.generation]
		before, err := ObserveHostStart(t.Context(), root, own.generation, own.executable)
		requireInstallationPublishFixture(t, err)
		clock := Clock{Now: row.Receipt.ActivatedAt.Add(time.Second), Trusted: true}
		_, receipt, err := Activate(t.Context(), root, own.generation, clock)
		requireInstallationPublishFixture(t, err)
		retireHandoverFixture(t, root, prior)
		if receipt.ActivatedAt.Equal(row.Receipt.ActivatedAt) {
			t.Fatal("fixture did not refresh its receipt")
		}
		after, err := ReadActivationPairs(root, testInstallationID)
		want := HandoffPredecessor{Generation: own.generation, Revision: before.Revision}
		if err != nil || after.JournalRevision <= journal.Revision || after.Active != want || after.Predecessor != before.Predecessor {
			t.Fatalf("receipt refresh or retirement changed the selection: %+v, %s", after, reasonOf(err))
		}
	})
	for _, row := range []struct {
		name string
		want Reason
	}{
		{"another_intent", ReasonHandoffTransition},
		{"first_intent", ReasonHandoffTransition},
		{"no_active", ReasonHandoffTransition},
		{"replaced_installation", ReasonInstallationInvalid},
		{"malformed_journal", ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			var root string
			switch row.name {
			case "another_intent":
				root = pendingHostStartFixture(t).root
			case "first_intent", "no_active":
				var g Generation
				root, g, _ = payloadFixture(t)
				if row.name == "first_intent" {
					funnelRecordActivatingIntent(t, root, g.Name)
				}
			case "replaced_installation":
				root = activatedHostStartFixture(t).root
				requireInstallationPublishFixture(t, os.Rename(root, root+"-moved"))
				t.Cleanup(func() {
					requireInstallationPublishFixture(t, os.RemoveAll(root))
					requireInstallationPublishFixture(t, os.Rename(root+"-moved", root))
				})
				requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, "lc_bcdefghijklmnopq"))
			case "malformed_journal":
				root = activatedHostStartFixture(t).root
				writeHandoverFixture(t, filepath.Join(root, "payload", "handoff.json"), []byte("{"))
			}
			before := installationSnapshot(t, root)
			got, err := ReadActivationPairs(root, testInstallationID)
			if err != row.want || got != (ActivationPairs{}) {
				t.Fatalf("selection = %+v, %s, want zero and %s", got, reasonOf(err), row.want)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestHostImageSource(t *testing.T) {
	files := entrySourceFiles(t)
	for _, name := range []string{"observeRunningHost", "readLoadedHost", "loadedHostLink"} {
		t.Run(name, func(t *testing.T) {
			want := []string{"host_image.go ObserveRunningHost"}
			if name == "loadedHostLink" {
				want = append(want, "host_image.go a declaration outside functions")
			}
			if !slices.Equal(bindingSourceUsers(files, name), want) {
				t.Fatalf("D6 %s has a use outside its production caller", name)
			}
			mutant := entrySourceParse(t, "extra.go", "package trust; func extra() { _ = "+name+" }")
			probe := map[string]*ast.File{"host_image.go": files["host_image.go"], "extra.go": mutant}
			if slices.Equal(bindingSourceUsers(probe, name), want) {
				t.Fatalf("D6 %s check missed a second user", name)
			}
		})
	}
	t.Run("kernel_link_argument", func(t *testing.T) {
		if !hasLoadedHostLinkCall(files["host_image.go"]) {
			t.Fatal("D6 ObserveRunningHost must pass loadedHostLink as the sole argument to readLoadedHost")
		}
		const source = `package trust
func ObserveRunningHost(executable string) {
	_ = loadedHostLink
	readLoadedHost(executable)
}`
		if hasLoadedHostLinkCall(entrySourceParse(t, "host_image.go", source)) {
			t.Fatal("D6 source check accepted a link mention with a different argument")
		}
	})
	t.Run("kernel_link", func(t *testing.T) {
		if links := countLoadedHostLinks(files); links != 1 {
			t.Fatalf("D6 found %d kernel link literals, want one", links)
		}
		source := "package trust; const first = \"/proc/self/exe\"; const second = \"/proc/self/exe\""
		if countLoadedHostLinks(map[string]*ast.File{"extra.go": entrySourceParse(t, "extra.go", source)}) != 2 {
			t.Fatal("D6 kernel link check missed a duplicate literal")
		}
	})
	for _, row := range []struct {
		name, source string
		found        func(*ast.File) bool
	}{
		{"var", "var extra string", hasHostImageVariable},
		{"exec", `import "os/exec"`, func(f *ast.File) bool { return hasHostImageImport(f, "os/exec") }},
		{"syscall", `import "syscall"`, func(f *ast.File) bool { return hasHostImageImport(f, "syscall") }},
		{"hostentry", `import "github.com/witwave-ai/witself/internal/localcell/hostentry"`, func(f *ast.File) bool {
			return hasHostImageImport(f, "github.com/witwave-ai/witself/internal/localcell/hostentry")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.found(files["host_image.go"]) {
				t.Fatalf("D6 host_image.go declares forbidden %s", row.name)
			}
			if !row.found(entrySourceParse(t, "extra.go", "package trust; "+row.source)) {
				t.Fatalf("D6 source check missed forbidden %s", row.name)
			}
		})
	}
}

func hasLoadedHostLinkCall(file *ast.File) bool {
	fn := entrySourceFunc(file, "ObserveRunningHost")
	if fn == nil {
		return false
	}
	calls := 0
	for _, call := range entrySourceCalls(fn.Body) {
		if entrySourceName(call.Fun) != "readLoadedHost" {
			continue
		}
		if len(call.Args) != 1 || entrySourceName(call.Args[0]) != "loadedHostLink" {
			return false
		}
		calls++
	}
	return calls == 1
}

func countLoadedHostLinks(files map[string]*ast.File) int {
	links := 0
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			if literal, ok := node.(*ast.BasicLit); ok {
				if value, err := strconv.Unquote(literal.Value); err == nil && value == "/proc/self/exe" {
					links++
				}
			}
			return true
		})
	}
	return links
}

func hasHostImageVariable(file *ast.File) bool {
	for _, declaration := range file.Decls {
		if group, ok := declaration.(*ast.GenDecl); ok && group.Tok == token.VAR {
			return true
		}
	}
	return false
}

func hasHostImageImport(file *ast.File, name string) bool {
	for _, spec := range file.Imports {
		if value, _ := strconv.Unquote(spec.Path.Value); value == name {
			return true
		}
	}
	return false
}
