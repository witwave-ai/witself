//go:build linux

package localcell

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func updatePermitFixtureIntent() updatePermitIntent {
	return updatePermitIntent{
		Scope: updatePermitScope{Installation: "installation", Operation: "operation", Generation: 8, Candidate: "candidate"},
		Role:  "server", Program: "payload/next/server", ProgramDigest: strings.Repeat("a", 64), Endpoint: "run/candidate",
		Boot: "linux:993dec2a-a76a-43a5-a4a2-639b6af30237", Namespace: processInitialNamespace, Attempt: "attempt_aaaaaaaaaaaaaaaa",
		ParentPID: 700, ParentIdentity: "linux:993dec2a-a76a-43a5-a4a2-639b6af30237:63",
	}
}

func updatePermitTestJSON(t *testing.T, record any) []byte {
	t.Helper()
	data, err := json.Marshal(record)
	updateHoldCheck(t, err)
	return data
}

func updatePermitFixtureRecords(t *testing.T, intent updatePermitIntent) [3][]byte {
	t.Helper()
	first := updatePermitTestJSON(t, intent)
	second := updatePermitTestJSON(t, updatePermitBinding{updateProgressDigest(first), 701, intent.Boot + ":64"})
	return [3][]byte{first, second, updatePermitTestJSON(t, updatePermitPermission{updateProgressDigest(second)})}
}

func TestUpdatePermitClassification(t *testing.T) {
	intent := updatePermitFixtureIntent()
	records := updatePermitFixtureRecords(t, intent)
	for _, row := range []struct {
		name string
		raw  [3][]byte
		want updatePermitState
	}{
		{"none", [3][]byte{}, updatePermitNone},
		{"intent", [3][]byte{records[0]}, updatePermitIntentOnly},
		{"bound", [3][]byte{records[0], records[1]}, updatePermitBound},
		{"permitted", records, updatePermitPermitted},
		{"binding_without_intent", [3][]byte{nil, records[1]}, updatePermitInvalid},
		{"permission_without_binding", [3][]byte{records[0], nil, records[2]}, updatePermitInvalid},
		{"permission_only", [3][]byte{nil, nil, records[2]}, updatePermitInvalid},
		{"empty_record", [3][]byte{{}}, updatePermitInvalid},
		{"noncanonical_intent", [3][]byte{append([]byte(" "), records[0]...)}, updatePermitInvalid},
		{"noncanonical_binding", [3][]byte{records[0], append([]byte(" "), records[1]...)}, updatePermitInvalid},
		{"noncanonical_permission", [3][]byte{records[0], records[1], append([]byte(" "), records[2]...)}, updatePermitInvalid},
		{"wrong_binding_digest", [3][]byte{records[0], updatePermitTestJSON(t, updatePermitBinding{"unrelated", 701, intent.Boot + ":64"})}, updatePermitInvalid},
		{"wrong_permission_digest", [3][]byte{records[0], records[1], updatePermitTestJSON(t, updatePermitPermission{"unrelated"})}, updatePermitInvalid},
		{"foreign_process_boot", [3][]byte{records[0], updatePermitTestJSON(t, updatePermitBinding{updateProgressDigest(records[0]), 701, "linux:79010110-1192-45ef-a0a7-1b48a7f60f35:64"})}, updatePermitInvalid},
		{"zero_pid", [3][]byte{records[0], updatePermitTestJSON(t, updatePermitBinding{updateProgressDigest(records[0]), 0, intent.Boot + ":64"})}, updatePermitInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen := classifyUpdatePermit(intent.Scope, intent.Attempt, row.raw)
			if seen.State != row.want || (row.want == updatePermitPermitted && seen.PermissionDigest != updateProgressDigest(records[2])) {
				t.Fatalf("classification = %d, want %d with the exact permission digest when permitted", seen.State, row.want)
			}
		})
	}
	for _, row := range []struct {
		name   string
		change func(*updatePermitIntent)
	}{
		{"foreign_operation", func(i *updatePermitIntent) { i.Scope.Operation = "another" }},
		{"foreign_installation", func(i *updatePermitIntent) { i.Scope.Installation = "another" }},
		{"foreign_generation", func(i *updatePermitIntent) { i.Scope.Generation++ }},
		{"foreign_candidate", func(i *updatePermitIntent) { i.Scope.Candidate = "another" }},
		{"foreign_attempt", func(i *updatePermitIntent) { i.Attempt = "attempt_bbbbbbbbbbbbbbbb" }},
		{"foreign_role", func(i *updatePermitIntent) { i.Role = "host" }},
		{"absolute_program", func(i *updatePermitIntent) { i.Program = "/payload/next/server" }},
		{"escaping_endpoint", func(i *updatePermitIntent) { i.Endpoint = "run/../.." }},
		{"oversized_intent", func(i *updatePermitIntent) {
			i.Program = strings.Repeat("\t", 1024)
			i.Endpoint = i.Program
		}},
		{"bad_digest_length", func(i *updatePermitIntent) { i.ProgramDigest = "a" }},
		{"bad_digest_encoding", func(i *updatePermitIntent) { i.ProgramDigest = strings.Repeat("A", 64) }},
		{"bad_boot", func(i *updatePermitIntent) { i.Boot = "linux:unknown" }},
		{"missing_namespace", func(i *updatePermitIntent) { i.Namespace = "" }},
		{"wrong_namespace_kind", func(i *updatePermitIntent) { i.Namespace = "net:[42]" }},
		{"noncanonical_namespace", func(i *updatePermitIntent) { i.Namespace = "pid:[042]" }},
		{"missing_parent", func(i *updatePermitIntent) { i.ParentPID = 0 }},
		{"foreign_parent_birth", func(i *updatePermitIntent) { i.ParentIdentity = "linux:79010110-1192-45ef-a0a7-1b48a7f60f35:63" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			foreign := intent
			row.change(&foreign)
			seen := classifyUpdatePermit(intent.Scope, intent.Attempt, [3][]byte{updatePermitTestJSON(t, foreign)})
			if seen.State != updatePermitInvalid {
				t.Fatalf("classification = %d, want invalid", seen.State)
			}
		})
	}
	t.Run("all_roles", func(t *testing.T) {
		for _, role := range []string{"helper", "migrator", "postmaster", "server", "worker", "recovery"} {
			i := intent
			i.Role = role
			switch role {
			case "postmaster":
				i.Number = 1
			case "recovery":
				i.Number = 2
			}
			if got := classifyUpdatePermit(i.Scope, i.Attempt, updatePermitFixtureRecords(t, i)); got.State != updatePermitPermitted {
				t.Fatalf("admitted role %s rejected", role)
			}
		}
	})
	t.Run("legacy_parent_absent", func(t *testing.T) {
		i := intent
		i.ParentPID, i.ParentIdentity = 0, ""
		raw := updatePermitFixtureRecords(t, i)
		if got := classifyUpdatePermit(i.Scope, i.Attempt, raw); got.State != updatePermitPermitted {
			t.Fatal("legacy permission did not retain its valid binding")
		}
	})
}

func TestUpdatePermitRoleNumber(t *testing.T) {
	for _, row := range []struct {
		name, role string
		number     int
	}{
		{"postmaster_wrong_number", "postmaster", 2},
		{"recovery_wrong_number", "recovery", 1},
		{"migrator_numbered", "migrator", 1},
		{"helper_explicit_zero", "helper", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			intent := updatePermitFixtureIntent()
			intent.Role, intent.Number = row.role, row.number
			raw := updatePermitFixtureRecords(t, intent)
			if row.name == "helper_explicit_zero" {
				raw[0] = []byte(strings.Replace(string(raw[0]), `,"ParentPID"`, `,"Number":0,"ParentPID"`, 1))
				raw[1] = updatePermitTestJSON(t, updatePermitBinding{updateProgressDigest(raw[0]), 701, intent.Boot + ":64"})
				raw[2] = updatePermitTestJSON(t, updatePermitPermission{updateProgressDigest(raw[1])})
			}
			if got := classifyUpdatePermit(intent.Scope, intent.Attempt, raw); got.State != updatePermitInvalid {
				t.Fatal("permit classifier accepted the role's forbidden number")
			}
		})
	}
}

func TestUpdatePermitAttemptIdentifier(t *testing.T) {
	for _, row := range []struct {
		name, attempt string
		want          updatePermitState
	}{
		{"exact", "attempt_az234567abcdefgh", updatePermitIntentOnly},
		{"missing_prefix", "aaaaaaaaaaaaaaaa", updatePermitInvalid},
		{"short", "attempt_aaaaaaaaaaaaaaa", updatePermitInvalid},
		{"long", "attempt_aaaaaaaaaaaaaaaaa", updatePermitInvalid},
		{"uppercase", "attempt_Aaaaaaaaaaaaaaaa", updatePermitInvalid},
		{"low_digit", "attempt_1aaaaaaaaaaaaaaa", updatePermitInvalid},
		{"high_digit", "attempt_8aaaaaaaaaaaaaaa", updatePermitInvalid},
		{"separator", "attempt_/aaaaaaaaaaaaaaa", updatePermitInvalid},
		{"non_ascii", "attempt_éaaaaaaaaaaaaaa", updatePermitInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			i := updatePermitFixtureIntent()
			i.Attempt = row.attempt
			if got := classifyUpdatePermit(i.Scope, i.Attempt, [3][]byte{updatePermitTestJSON(t, i)}); got.State != row.want {
				t.Fatalf("permit intent classification = %d, want %d", got.State, row.want)
			}
		})
	}
}

func updatePermitDiskFixture(t *testing.T, intent updatePermitIntent) (root, dir string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "cell")
	dir = filepath.Join(root, "journal", "updates", intent.Scope.Operation, "permits", intent.Attempt)
	updateHoldCheck(t, os.MkdirAll(dir, 0o700))
	return root, dir
}

func TestUpdatePermitReader(t *testing.T) {
	intent := updatePermitFixtureIntent()
	records := updatePermitFixtureRecords(t, intent)
	t.Run("publication_cuts", func(t *testing.T) {
		root, dir := updatePermitDiskFixture(t, intent)
		for n, want := range []updatePermitState{updatePermitNone, updatePermitIntentOnly, updatePermitBound, updatePermitPermitted} {
			var pending string
			if n < len(records) {
				pending = filepath.Join(dir, ".pending-123")
				updateHoldCheck(t, os.WriteFile(pending, records[n][:n], 0o600))
			}
			seen, err := readUpdatePermits(t.Context(), root, intent.Scope)
			updateHoldCheck(t, err)
			if len(seen) != 1 || seen[intent.Attempt].State != want {
				t.Fatalf("cut %d gave %d, want %d", n, seen[intent.Attempt].State, want)
			}
			if pending != "" {
				updateHoldCheck(t, os.WriteFile(pending, records[n], 0o600))
				if got := readUpdatePermit(t.Context(), root, intent.Scope, intent.Attempt); got.State != want {
					t.Fatalf("file sync before rename gave %d, want %d", got.State, want)
				}
				updateHoldCheck(t, os.Rename(pending, filepath.Join(dir, updatePermitFiles[n])))
			}
		}
	})
	t.Run("foreign_attempt_name", func(t *testing.T) {
		root, dir := updatePermitDiskFixture(t, intent)
		const foreign = "another"
		updateHoldCheck(t, os.Mkdir(filepath.Join(filepath.Dir(dir), foreign), 0o700))
		seen, err := readUpdatePermits(t.Context(), root, intent.Scope)
		updateHoldCheck(t, err)
		if row, ok := seen[foreign]; !ok || row.State != updatePermitInvalid {
			t.Fatal("foreign attempt name did not produce an invalid observation")
		}
	})
	t.Run("foreign_record_name", func(t *testing.T) {
		root, dir := updatePermitDiskFixture(t, intent)
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "unknown.json"), nil, 0o600))
		if seen := readUpdatePermit(t.Context(), root, intent.Scope, intent.Attempt); seen.State != updatePermitInvalid {
			t.Fatal("foreign record name did not produce an invalid observation")
		}
	})
	t.Run("unsafe_temporary", func(t *testing.T) {
		root, dir := updatePermitDiskFixture(t, intent)
		updateHoldCheck(t, os.Symlink("missing", filepath.Join(dir, ".pending-123")))
		if seen := readUpdatePermit(t.Context(), root, intent.Scope, intent.Attempt); seen.State != updatePermitInvalid {
			t.Fatal("a symlink was treated as an unfinished store temporary")
		}
	})
	t.Run("oversized_record", func(t *testing.T) {
		root, dir := updatePermitDiskFixture(t, intent)
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-123"), make([]byte, updatePermitRecordMax+1), 0o600))
		if seen := readUpdatePermit(t.Context(), root, intent.Scope, intent.Attempt); seen.State != updatePermitInvalid {
			t.Fatal("oversized temporary was treated as an unfinished record")
		}
	})
	t.Run("too_many_attempts", func(t *testing.T) {
		root, dir := updatePermitDiskFixture(t, intent)
		for n := range 64 + 256 {
			name := fmt.Sprintf("attempt_bbbbbbbbbbbbbb%c%c", 'a'+n/26, 'a'+n%26)
			updateHoldCheck(t, os.Mkdir(filepath.Join(filepath.Dir(dir), name), 0o700))
		}
		if _, err := readUpdatePermits(t.Context(), root, intent.Scope); err == nil {
			t.Fatal("an oversized attempt inventory was admitted")
		}
	})
}

func TestUpdatePermitNumberSequence(t *testing.T) {
	for _, row := range []struct {
		name    string
		numbers []int
		want    int
	}{
		{"counts_intent_and_binding", []int{1, 2, 3}, 4},
		{"missing_middle", []int{1, 3}, 0},
		{"missing_original", []int{2, 3}, 0},
		{"duplicate", []int{1, 2, 2}, 0},
		{"duplicate_hides_gap", []int{1, 2, 2, 4}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			intent := updatePermitFixtureIntent()
			root, empty := updatePermitDiskFixture(t, intent)
			dir := filepath.Dir(empty)
			updateHoldCheck(t, os.WriteFile(filepath.Join(empty, ".pending-123"), []byte("unfinished"), 0o600))
			for i, number := range row.numbers {
				intent.Attempt = fmt.Sprintf("attempt_%caaaaaaaaaaaaaaa", 'z'-i)
				intent.Role, intent.Number = "recovery", number
				if number == 1 {
					intent.Role = "postmaster"
				}
				writeUpdatePermitTestIntent(t, dir, intent)
				records := updatePermitFixtureRecords(t, intent)
				for slot := 1; slot <= min(i, 2); slot++ {
					updateHoldCheck(t, os.WriteFile(filepath.Join(dir, intent.Attempt, updatePermitFiles[slot]), records[slot], 0o600))
				}
			}
			seen, err := readUpdatePermits(t.Context(), root, intent.Scope)
			if row.want == 0 {
				if err != errUpdateStoreRecord {
					t.Fatal("permit reader admitted a missing or duplicate launch number")
				}
				return
			}
			if next, exact := updatePermitNextNumber(seen); err != nil || !exact || next != row.want || len(seen) != len(row.numbers)+1 {
				t.Fatal("permit reader did not count the intent and binding independently of permission")
			}
		})
	}
}

func writeUpdatePermitBudgetFixture(t *testing.T, dir string, intent updatePermitIntent, role string, count int) {
	t.Helper()
	marker := 'r'
	if role == "recovery" {
		marker = 'p'
	}
	for n := range count {
		intent.Role, intent.Attempt = role, fmt.Sprintf("attempt_%caaaaaaaaaaaaa%c%c", marker, 'a'+n/26, 'a'+n%26)
		switch {
		case role == "recovery":
			intent.Number = n + 2
		case n == 0:
			intent.Role, intent.Number = "postmaster", 1
		default:
			roles := [...]string{"server", "worker", "migrator", "helper"}
			intent.Role, intent.Number = roles[(n-1)%len(roles)], 0
		}
		writeUpdatePermitTestIntent(t, dir, intent)
	}
}

func writeUpdatePermitTestIntent(t *testing.T, dir string, intent updatePermitIntent) {
	t.Helper()
	attempt := filepath.Join(dir, intent.Attempt)
	updateHoldCheck(t, os.MkdirAll(attempt, 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(attempt, updatePermitFiles[0]), updatePermitTestJSON(t, intent), 0o600))
}

func updatePermitTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	updateHoldCheck(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			files[path+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		files[path] = string(data)
		return err
	}))
	return files
}

func newUpdatePermitStoreFixture(t *testing.T) (updateStore, updatePermitIntent) {
	t.Helper()
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	intent := updatePermitFixtureIntent()
	intent.Scope = updatePermitScope{s.scope.InstallationID, p.OperationID, p.Initial.Counter, p.Data}
	return s, intent
}

func updatePermitLoseHost(t *testing.T, s updateStore, loseAt int) updateStore {
	t.Helper()
	var checks int
	host := updateColdTestHost(func(context.Context, string) error {
		checks++
		if checks >= loseAt {
			return errUpdateColdHold
		}
		return nil
	})
	bound, err := s.underUpdateColdSource(updateColdSource{s.cell, s.hold, s.scope.InstallationID, host})
	updateHoldCheck(t, err)
	return bound
}

func TestUpdatePermitWrongNextNumber(t *testing.T) {
	for _, row := range []struct {
		name, role string
		number     int
		original   bool
	}{
		{"recovery_without_original", "recovery", 2, false},
		{"recovery_before_empty_cleanup", "recovery", 3, true},
		{"second_postmaster", "postmaster", 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent := newUpdatePermitStoreFixture(t)
			dir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
			watched := []string{filepath.Dir(dir)}
			if row.original {
				writeUpdatePermitBudgetFixture(t, dir, intent, "server", 1)
				empty := filepath.Join(dir, "attempt_yyyyyyyyyyyyyyyy")
				updateHoldCheck(t, os.Mkdir(empty, 0o700))
				updateHoldCheck(t, os.WriteFile(filepath.Join(empty, ".pending-123"), []byte("unfinished"), 0o600))
				watched = append(watched, dir, empty)
			}
			intent.Role, intent.Number = row.role, row.number
			if got := classifyUpdatePermit(intent.Scope, intent.Attempt, [3][]byte{updatePermitTestJSON(t, intent)}); got.State != updatePermitIntentOnly {
				t.Fatal("wrong-next-number fixture is not a valid intent in isolation")
			}
			before := updatePermitTree(t, filepath.Dir(dir))
			var syncs int
			journalSync, fileSync := syncUpdateJournalDirectory, syncFile
			t.Cleanup(func() { syncUpdateJournalDirectory, syncFile = journalSync, fileSync })
			syncUpdateJournalDirectory = func(dir string) error {
				syncs++
				return journalSync(dir)
			}
			syncFile = func(file *os.File) error {
				syncs++
				return fileSync(file)
			}
			watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = unix.Close(watch) })
			const effects = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_ATTRIB | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF
			for _, path := range watched {
				_, err := unix.InotifyAddWatch(watch, path, effects)
				updateHoldCheck(t, err)
			}
			err = s.beginUpdatePermit(t.Context(), intent)
			var events [4096]byte
			n, readErr := unix.Read(watch, events[:])
			if readErr != nil && !errors.Is(readErr, unix.EAGAIN) {
				updateHoldCheck(t, readErr)
			}
			var mutations int
			for offset := 0; offset < n; {
				header := events[offset : offset+unix.SizeofInotifyEvent]
				offset += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(header[len(header)-4:]))
				mutations++
			}
			if mutations != 0 || !maps.Equal(before, updatePermitTree(t, filepath.Dir(dir))) || syncs != 0 {
				t.Fatalf("wrong next number changed the filesystem or synced (%d mutation events, %d syncs)", mutations, syncs)
			}
			if err != errUpdateStoreRecord {
				t.Fatal("permit writer accepted a wrong next number")
			}
		})
	}
}

func TestUpdatePermitDamagedRecordsRefuseNewLaunch(t *testing.T) {
	for slot, name := range updatePermitFiles {
		t.Run(name, func(t *testing.T) {
			s, intent := newUpdatePermitStoreFixture(t)
			dir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
			prior := intent
			prior.Role, prior.Number, prior.Attempt = "postmaster", 1, "attempt_yyyyyyyyyyyyyyyy"
			records := updatePermitFixtureRecords(t, prior)
			records[slot] = append(records[slot], '\n')
			attempt := filepath.Join(dir, prior.Attempt)
			updateHoldCheck(t, os.MkdirAll(attempt, 0o700))
			for i, raw := range records {
				updateHoldCheck(t, os.WriteFile(filepath.Join(attempt, updatePermitFiles[i]), raw, 0o600))
			}
			seen, err := readUpdatePermits(t.Context(), s.cell.cfg.Root, intent.Scope)
			if got, ok := seen[prior.Attempt]; err != nil || !ok || got.State != updatePermitInvalid || got.Intent.Number != 0 {
				t.Fatal("damaged launch record supplied a number or lost its invalid observation")
			}
			before := updatePermitTree(t, dir)
			intent.Role, intent.Number = "postmaster", 1
			if err := s.beginUpdatePermit(t.Context(), intent); err != errUpdateStoreRecord || !maps.Equal(before, updatePermitTree(t, dir)) {
				t.Fatal("permit writer spent a slot with a damaged launch record")
			}
		})
	}
}

func TestUpdatePermitSeparateBudgets(t *testing.T) {
	for _, row := range []struct {
		role, other       string
		limit, otherLimit int
	}{
		{"server", "recovery", 64, 256},
		{"recovery", "server", 256, 64},
	} {
		t.Run(row.role, func(t *testing.T) {
			t.Run("write", func(t *testing.T) {
				s, intent := newUpdatePermitStoreFixture(t)
				dir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
				writeUpdatePermitBudgetFixture(t, dir, intent, row.role, row.limit-1)
				writeUpdatePermitBudgetFixture(t, dir, intent, row.other, row.otherLimit)
				empty := filepath.Join(dir, "attempt_yyyyyyyyyyyyyyyy")
				updateHoldCheck(t, os.Mkdir(empty, 0o700))
				intent.Role = row.role
				if row.role == "recovery" {
					intent.Number = row.limit + 1
				}
				before := updatePermitTree(t, dir)
				delete(before, empty+"/")
				updateHoldCheck(t, s.beginUpdatePermit(t.Context(), intent))
				if _, err := os.Lstat(empty); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("no-record attempt consumed the last available slot")
				}
				seen, err := readUpdatePermits(t.Context(), s.cell.cfg.Root, intent.Scope)
				updateHoldCheck(t, err)
				if len(seen) != row.limit+row.otherLimit {
					t.Fatal("full run and recovery inventories did not coexist")
				}
				attempt := filepath.Join(dir, intent.Attempt)
				before[attempt+"/"] = ""
				before[filepath.Join(attempt, updatePermitFiles[0])] = string(updatePermitTestJSON(t, intent))
				if !maps.Equal(before, updatePermitTree(t, dir)) {
					t.Fatal("last permitted entry changed earlier launch records")
				}
				intent.Attempt = "attempt_zzzzzzzzzzzzzzzz"
				if row.role == "recovery" {
					intent.Number++
				}
				if err := s.beginUpdatePermit(t.Context(), intent); err == nil {
					t.Fatal("permit writer spent a slot after reaching its role budget")
				}
				if !maps.Equal(before, updatePermitTree(t, dir)) {
					t.Fatal("permit writer changed an attempt after reaching its role budget")
				}
			})
			t.Run("read", func(t *testing.T) {
				intent := updatePermitFixtureIntent()
				root, attempt := updatePermitDiskFixture(t, intent)
				dir := filepath.Dir(attempt)
				writeUpdatePermitBudgetFixture(t, dir, intent, row.role, row.limit)
				count := row.limit + 1 // The extra attempt has no record yet.
				if row.role == "recovery" {
					writeUpdatePermitBudgetFixture(t, dir, intent, "server", 1)
					count++
				}
				seen, err := readUpdatePermits(t.Context(), root, intent.Scope)
				updateHoldCheck(t, err)
				if len(seen) != count {
					t.Fatal("inventory at the role budget omitted records")
				}
				intent.Role = row.role
				if row.role == "recovery" {
					intent.Number = row.limit + 2
				}
				updateHoldCheck(t, os.WriteFile(filepath.Join(attempt, updatePermitFiles[0]), updatePermitTestJSON(t, intent), 0o600))
				if _, err := readUpdatePermits(t.Context(), root, intent.Scope); err == nil {
					t.Fatal("permit reader accepted too many records of one role class")
				}
			})
		})
	}
}

func TestUpdatePermitReapsAttemptWithoutRecord(t *testing.T) {
	for _, row := range []struct {
		name, pending string
	}{
		{"empty", ""},
		{"intent_temporary", ".pending-123"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent := newUpdatePermitStoreFixture(t)
			dir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
			empty := filepath.Join(dir, "attempt_zzzzzzzzzzzzzzzz")
			updateHoldCheck(t, os.MkdirAll(empty, 0o700))
			if row.pending != "" {
				updateHoldCheck(t, os.WriteFile(filepath.Join(empty, row.pending), []byte("{"), 0o600))
			}
			next := filepath.Join(dir, intent.Attempt)
			synced := false
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncFile = func(file *os.File) error {
				if file.Name() == dir && !synced {
					if _, err := os.Lstat(empty); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("permits directory synced before removing the no-record attempt")
					}
					if _, err := os.Lstat(next); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("no-record attempt removal was not synced before creating a new attempt")
					}
					synced = true
				}
				return original(file)
			}
			updateHoldCheck(t, s.beginUpdatePermit(t.Context(), intent))
			if !synced {
				t.Fatal("no-record attempt removal was not synced")
			}
			if seen := readUpdatePermit(t.Context(), s.cell.cfg.Root, intent.Scope, intent.Attempt); seen.State != updatePermitIntentOnly {
				t.Fatal("holder did not publish the next intent after reaping the no-record attempt")
			}
		})
	}
}

func TestUpdatePermitReapHolds(t *testing.T) {
	for _, row := range []struct {
		name            string
		check           int
		folder, pending bool
	}{
		{"before_temporary_removal", 3, true, true},
		{"before_folder_removal", 4, true, false},
		{"before_removal_sync", 5, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent := newUpdatePermitStoreFixture(t)
			dir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
			empty := filepath.Join(dir, "attempt_zzzzzzzzzzzzzzzz")
			pending := filepath.Join(empty, ".pending-123")
			updateHoldCheck(t, os.MkdirAll(empty, 0o700))
			updateHoldCheck(t, os.WriteFile(pending, []byte("{"), 0o600))
			bound := updatePermitLoseHost(t, s, row.check)
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncFile = func(file *os.File) error {
				if file.Name() == dir {
					t.Fatal("holder synced the reaped attempt after losing its hold")
				}
				return original(file)
			}
			if err := bound.beginUpdatePermit(t.Context(), intent); err != errUpdateStoreRecord {
				t.Fatal("reaping continued after losing its hold")
			}
			for _, target := range []struct {
				path string
				want bool
			}{{empty, row.folder}, {pending, row.pending}, {filepath.Join(dir, intent.Attempt), false}} {
				_, err := os.Lstat(target.path)
				if target.want && err != nil || !target.want && !errors.Is(err, os.ErrNotExist) {
					t.Fatal("holder changed an attempt after losing its hold")
				}
			}
		})
	}
}

func TestUpdatePermitReapDoesNotFollowReplacement(t *testing.T) {
	for _, name := range []string{"attempt", "permits"} {
		t.Run(name, func(t *testing.T) {
			s, intent := newUpdatePermitStoreFixture(t)
			dir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
			attempt := "attempt_zzzzzzzzzzzzzzzz"
			folder := filepath.Join(dir, attempt)
			const temporary = ".pending-123"
			updateHoldCheck(t, os.MkdirAll(folder, 0o700))
			updateHoldCheck(t, os.WriteFile(filepath.Join(folder, temporary), []byte("{"), 0o600))

			outside := t.TempDir()
			replaced, target := folder, outside
			if name == "permits" {
				replaced, target = dir, filepath.Join(outside, attempt)
				updateHoldCheck(t, os.Mkdir(target, 0o700))
			}
			sentinel := filepath.Join(target, temporary)
			updateHoldCheck(t, os.WriteFile(sentinel, []byte("untouched"), 0o600))
			var checks int
			host := updateColdTestHost(func(context.Context, string) error {
				checks++
				if checks == 3 {
					updateHoldCheck(t, os.Rename(replaced, replaced+".moved"))
					updateHoldCheck(t, os.Symlink(outside, replaced))
				}
				return nil
			})
			bound, err := s.underUpdateColdSource(updateColdSource{s.cell, s.hold, s.scope.InstallationID, host})
			updateHoldCheck(t, err)
			if err := bound.beginUpdatePermit(t.Context(), intent); err != errUpdateStoreRecord {
				t.Fatal("permit writer accepted a replacement during reaping")
			}
			raw, err := os.ReadFile(sentinel)
			if err != nil || string(raw) != "untouched" {
				t.Fatal("reaper followed a replacement into an outside directory")
			}
		})
	}
}

func TestUpdatePermitStore(t *testing.T) {
	s, intent := newUpdatePermitStoreFixture(t)
	records := updatePermitFixtureRecords(t, intent)
	t.Run("foreign_candidate", func(t *testing.T) {
		foreign := intent
		foreign.Scope.Candidate = "forged"
		if err := s.beginUpdatePermit(t.Context(), foreign); err == nil {
			t.Fatal("a different candidate was admitted")
		}
	})
	ctx := t.Context()
	updateHoldCheck(t, s.beginUpdatePermit(ctx, intent))
	t.Run("reused_attempt", func(t *testing.T) {
		if err := s.beginUpdatePermit(ctx, intent); err == nil {
			t.Fatal("a durable attempt ID was reused")
		}
	})
	permission := updatePermitPermission{updateProgressDigest(records[1])}
	t.Run("permission_before_binding", func(t *testing.T) {
		if _, err := s.writeUpdatePermit(ctx, intent, permission); err == nil {
			t.Fatal("permission written without a durable binding")
		}
	})
	_, err := s.writeUpdatePermit(ctx, intent, updatePermitBinding{updateProgressDigest(records[0]), 701, intent.Boot + ":64"})
	updateHoldCheck(t, err)
	digest, err := s.writeUpdatePermit(ctx, intent, permission)
	updateHoldCheck(t, err)
	direct := readUpdatePermit(ctx, s.cell.cfg.Root, updatePermitScope{Operation: intent.Scope.Operation}, intent.Attempt)
	if direct.State != updatePermitPermitted || direct.PermissionDigest != digest {
		t.Fatal("helper lookup did not recover the durable permission")
	}
}

func TestUpdatePermitLostHostBeforeEffects(t *testing.T) {
	for _, row := range []struct {
		name    string
		check   int
		permit  bool
		attempt bool
		syncs   []string
	}{
		{"permit_directory", 1, false, false, nil},
		{"sync_operation", 2, true, false, nil},
		{"attempt_directory", 3, true, false, []string{"operation"}},
		{"sync_permits", 4, true, true, []string{"operation"}},
		{"intent_record", 10, true, true, []string{"operation", "permits"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent := newUpdatePermitStoreFixture(t)
			bound := updatePermitLoseHost(t, s, row.check)
			operation := s.cell.path("journal", "updates", intent.Scope.Operation)
			permits := filepath.Join(operation, "permits")
			attempt := filepath.Join(permits, intent.Attempt)
			var syncs []string
			original := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = original })
			syncUpdateJournalDirectory = func(dir string) error {
				if dir == operation {
					syncs = append(syncs, "operation")
				} else {
					syncs = append(syncs, filepath.Base(dir))
				}
				return original(dir)
			}
			if err := bound.beginUpdatePermit(t.Context(), intent); err != errUpdateStoreRecord {
				t.Fatal("permit intent survived loss of the host hold")
			}
			for _, dir := range []struct {
				path string
				want bool
			}{{permits, row.permit}, {attempt, row.attempt}} {
				_, err := os.Lstat(dir.path)
				if dir.want && err != nil || !dir.want && !errors.Is(err, os.ErrNotExist) {
					t.Fatal("permit directory changed after losing the host hold")
				}
			}
			if !slices.Equal(syncs, row.syncs) {
				t.Fatal("permit directory synced after losing the host hold")
			}
			if _, err := os.Lstat(filepath.Join(attempt, updatePermitFiles[0])); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("intent record appeared after losing the host hold")
			}
		})
	}
}
