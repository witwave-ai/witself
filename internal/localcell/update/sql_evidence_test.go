package update

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func sqlEvidenceTestPair(t *testing.T) (target, final SQLEvidence) {
	t.Helper()
	target = SQLEvidence{
		Version: 1, Operation: "update_operation", Generation: 12, Candidate: "candidate_data",
		Start: SQLStart{Attempt: "attempt_aaaaaaaaaaaaaaaa", Birth: "linux:11111111-1111-1111-1111-111111111111:32", PID: 31, Started: 1700000000000123},
		Reading: SQLReading{Version: 160011, System: "7371838431487412810", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
			Directory: "/cell/journal/updates/update_operation/copy/pg", Account: "account-1", Backend: 36,
			Schemas: Schemas{Core: 12, Sync: 4}, Principals: [8]int{63, 0, 1, 1, 1, 1, 1, 1},
			Settings: [5]int{100, 8, 10, 0, 64}, ProofOID: 16719, OtherSessions: 2},
		Migration: strings.Repeat("a", 64), From: Schemas{Core: 10, Sync: 2}, Previous: strings.Repeat("b", 64),
	}
	raw, err := target.Bytes()
	if err != nil {
		t.Fatal("valid target fixture refused")
	}
	final = target
	final.Previous, final.Final = Digest(raw), true
	final.Reading.Backend, final.Reading.ProofOID, final.Reading.OtherSessions = 37, 0, 0
	return target, final
}

func TestSQLEvidenceCanonical(t *testing.T) {
	target, final := sqlEvidenceTestPair(t)
	for name, evidence := range map[string]SQLEvidence{"target": target, "final": final} {
		t.Run(name, func(t *testing.T) {
			raw, err := evidence.Bytes()
			got, readErr := ReadSQLEvidence(raw)
			if err != nil || readErr != nil || got != evidence {
				t.Fatal("canonical record did not round trip")
			}
			var ordered map[string]json.RawMessage
			if json.Unmarshal(raw, &ordered) != nil {
				t.Fatal("cannot prepare reordered fixture")
			}
			reordered, err := json.Marshal(ordered)
			if err != nil || bytes.Equal(raw, reordered) {
				t.Fatal("cannot reorder fixture")
			}
			rows := []struct {
				name string
				raw  []byte
			}{
				{"leading_space", append([]byte(" "), raw...)},
				{"trailing_lf", append(bytes.Clone(raw), '\n')},
				{"duplicate_member", append([]byte(`{"Version":1,`), raw[1:]...)},
				{"unknown_member", append([]byte(`{"Unknown":0,`), raw[1:]...)},
				{"case_alias", bytes.Replace(raw, []byte(`"Version":1`), []byte(`"version":1`), 1)},
				{"reordered_members", reordered},
				{"alternate_escape", bytes.Replace(raw, []byte("candidate_data"), []byte(`\u0063andidate_data`), 1)},
				{"short_array", bytes.Replace(raw, []byte(`[63,0,1,1,1,1,1,1]`), []byte(`[63,0,1,1,1,1,1]`), 1)},
				{"long_array", bytes.Replace(raw, []byte(`[63,0,1,1,1,1,1,1]`), []byte(`[63,0,1,1,1,1,1,1,0]`), 1)},
				{"missing_member", bytes.Replace(raw, []byte(`,"Settings":[100,8,10,0,64]`), nil, 1)},
				{"truncated", raw[:len(raw)-1]},
				{"oversized", append(bytes.Clone(raw), bytes.Repeat([]byte(" "), sqlEvidenceLimit)...)},
			}
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					if bytes.Equal(raw, row.raw) {
						t.Fatal("fixture mutation did not apply")
					}
					if got, err := ReadSQLEvidence(row.raw); err != errSQLEvidence || got != (SQLEvidence{}) {
						t.Fatal("noncanonical record admitted")
					}
				})
			}
		})
	}
}

func TestSQLEvidenceInvalidMembers(t *testing.T) {
	target, final := sqlEvidenceTestPair(t)
	rows := []struct {
		name string
		edit func(*SQLEvidence)
	}{
		{"version", func(e *SQLEvidence) { e.Version++ }},
		{"operation", func(e *SQLEvidence) { e.Operation = "other/operation" }},
		{"generation", func(e *SQLEvidence) { e.Generation = 1 }},
		{"candidate", func(e *SQLEvidence) { e.Candidate = "other/copy" }},
		{"attempt", func(e *SQLEvidence) { e.Start.Attempt += "a" }},
		{"birth", func(e *SQLEvidence) { e.Start.Birth = strings.TrimSuffix(e.Start.Birth, "32") + "032" }},
		{"pid", func(e *SQLEvidence) { e.Start.PID = 1 }},
		{"started", func(e *SQLEvidence) { e.Start.Started = 0 }},
		{"postgres_version", func(e *SQLEvidence) { e.Reading.Version = 170011 }},
		{"system", func(e *SQLEvidence) { e.Reading.System = "0" + e.Reading.System }},
		{"system_zero", func(e *SQLEvidence) { e.Reading.System = "0" }},
		{"marker_prefix", func(e *SQLEvidence) { e.Reading.Marker = "broken-ABCDEFGHIJKLMNOPQRSTUVWXYZ" }},
		{"marker_length", func(e *SQLEvidence) { e.Reading.Marker += "A" }},
		{"marker_alphabet", func(e *SQLEvidence) { e.Reading.Marker = "update-aBCDEFGHIJKLMNOPQRSTUVWXYZ" }},
		{"directory_relative", func(e *SQLEvidence) { e.Reading.Directory = "cell/copy/pg" }},
		{"directory_unclean", func(e *SQLEvidence) { e.Reading.Directory += "/../pg" }},
		{"directory_invalid_utf8", func(e *SQLEvidence) { e.Reading.Directory += "\xff" }},
		{"directory_nul", func(e *SQLEvidence) { e.Reading.Directory += "\x00" }},
		{"directory_oversized", func(e *SQLEvidence) { e.Reading.Directory += strings.Repeat("a", sqlEvidenceLimit) }},
		{"record_oversized", func(e *SQLEvidence) { e.Reading.Directory += strings.Repeat("<", sqlEvidenceLimit/2) }},
		{"account", func(e *SQLEvidence) { e.Reading.Account = "" }},
		{"backend", func(e *SQLEvidence) { e.Reading.Backend = 1 }},
		{"backend_matches_postmaster", func(e *SQLEvidence) { e.Reading.Backend = e.Start.PID }},
		{"source_core", func(e *SQLEvidence) { e.From.Core = -1 }},
		{"source_sync", func(e *SQLEvidence) { e.From.Sync = -1 }},
		{"observed_core", func(e *SQLEvidence) { e.From.Core, e.Reading.Schemas.Core = 0, 0 }},
		{"observed_sync", func(e *SQLEvidence) { e.From.Sync, e.Reading.Schemas.Sync = 0, 0 }},
		{"downgraded_core", func(e *SQLEvidence) { e.Reading.Schemas.Core = e.From.Core - 1 }},
		{"downgraded_sync", func(e *SQLEvidence) { e.Reading.Schemas.Sync = e.From.Sync - 1 }},
		{"migration_digest", func(e *SQLEvidence) { e.Migration = strings.Repeat("z", 64) }},
		{"unapproved_migration", func(e *SQLEvidence) { e.Migration = "" }},
		{"previous_digest", func(e *SQLEvidence) { e.Previous = "" }},
		{"principal_negative", func(e *SQLEvidence) { e.Reading.Principals[0] = -1 }},
		{"principal_unknown_bit", func(e *SQLEvidence) { e.Reading.Principals[7] = 128 }},
		{"target_missing_proof", func(e *SQLEvidence) { e.Reading.ProofOID = 0 }},
		{"unmeasured_sessions", func(e *SQLEvidence) { e.Reading.OtherSessions = -1 }},
	}
	pastPIDRange := int64(1) << 31
	if int64(int(pastPIDRange)) == pastPIDRange {
		rows = append(rows, struct {
			name string
			edit func(*SQLEvidence)
		}{"pid_range", func(e *SQLEvidence) { e.Start.PID = int(pastPIDRange) }}, struct {
			name string
			edit func(*SQLEvidence)
		}{"backend_range", func(e *SQLEvidence) { e.Reading.Backend = int(pastPIDRange) }})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			e := target
			row.edit(&e)
			if raw, err := e.Bytes(); err != errSQLEvidence || raw != nil {
				t.Fatal("invalid target record admitted")
			}
		})
	}
	for name, edit := range map[string]func(*SQLEvidence){
		"surviving_proof": func(e *SQLEvidence) { e.Reading.ProofOID = 16719 },
		"second_session":  func(e *SQLEvidence) { e.Reading.OtherSessions = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			e := final
			edit(&e)
			if raw, err := e.Bytes(); err != errSQLEvidence || raw != nil {
				t.Fatal("invalid final record admitted")
			}
		})
	}
	t.Run("no_migration_equal_schemas", func(t *testing.T) {
		target.Migration, target.From = "", target.Reading.Schemas
		if _, err := target.Bytes(); err != nil {
			t.Fatal("equal schemas refused without migration")
		}
	})
}

func TestSQLEvidenceFollows(t *testing.T) {
	target, final := sqlEvidenceTestPair(t)
	if !final.Follows(target) {
		t.Fatal("final evidence did not follow exact target")
	}
	t.Run("recovery_start", func(t *testing.T) {
		e := final
		e.Start.Attempt = "attempt_bbbbbbbbbbbbbbbb"
		e.Start.Started++
		e.Start.PID++
		e.Start.Birth = strings.TrimSuffix(e.Start.Birth, "32") + "33"
		if !e.Follows(target) {
			t.Fatal("final evidence from a new permit refused")
		}
	})
	rows := []struct {
		name string
		edit func(*SQLEvidence)
	}{
		{"predecessor", func(e *SQLEvidence) { e.Previous = strings.Repeat("c", 64) }},
		{"operation", func(e *SQLEvidence) { e.Operation += "_other" }},
		{"generation", func(e *SQLEvidence) { e.Generation++ }},
		{"candidate", func(e *SQLEvidence) { e.Candidate += "_other" }},
		{"attempt", func(e *SQLEvidence) { e.Start.Attempt = "attempt_bbbbbbbbbbbbbbbb" }},
		{"birth", func(e *SQLEvidence) { e.Start.Birth = strings.TrimSuffix(e.Start.Birth, "32") + "33" }},
		{"pid", func(e *SQLEvidence) { e.Start.PID++ }},
		{"started", func(e *SQLEvidence) { e.Start.Started++ }},
		{"migration", func(e *SQLEvidence) { e.Migration = strings.Repeat("d", 64) }},
		{"source_core", func(e *SQLEvidence) { e.From.Core-- }},
		{"source_sync", func(e *SQLEvidence) { e.From.Sync-- }},
		{"server_version", func(e *SQLEvidence) { e.Reading.Version++ }},
		{"system", func(e *SQLEvidence) { e.Reading.System = "7371838431487412811" }},
		{"marker", func(e *SQLEvidence) { e.Reading.Marker = "update-BBCDEFGHIJKLMNOPQRSTUVWXYZ" }},
		{"directory", func(e *SQLEvidence) { e.Reading.Directory += "_other" }},
		{"account", func(e *SQLEvidence) { e.Reading.Account += "-other" }},
		{"observed_core", func(e *SQLEvidence) { e.Reading.Schemas.Core++ }},
		{"observed_sync", func(e *SQLEvidence) { e.Reading.Schemas.Sync++ }},
	}
	assertRejected := func(t *testing.T, e SQLEvidence) {
		t.Helper()
		if _, err := e.Bytes(); err != nil {
			t.Fatal("mutated evidence is structurally invalid")
		}
		if e.Follows(target) {
			t.Fatal("final evidence followed a different target")
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			e := final
			row.edit(&e)
			assertRejected(t, e)
		})
	}
	for i, name := range [...]string{"bootstrap", "owner", "server", "worker", "maintenance", "snapshot", "legacy", "migrator"} {
		t.Run("principal_"+name, func(t *testing.T) {
			e := final
			e.Reading.Principals[i]++
			assertRejected(t, e)
		})
	}
	for i, name := range [...]string{"connections", "workers", "wal_senders", "prepared", "locks"} {
		t.Run("setting_"+name, func(t *testing.T) {
			e := final
			e.Reading.Settings[i]++
			assertRejected(t, e)
		})
	}
	t.Run("target_exact_bytes", func(t *testing.T) {
		target := target
		target.Reading.Backend++
		if final.Follows(target) {
			t.Fatal("final evidence accepted different predecessor bytes")
		}
	})
	t.Run("target_phase", func(t *testing.T) {
		e := final
		raw, err := final.Bytes()
		if err != nil {
			t.Fatal("cannot build final predecessor fixture")
		}
		e.Previous = Digest(raw)
		if e.Follows(final) {
			t.Fatal("final evidence followed a final predecessor")
		}
	})
	t.Run("invalid_target", func(t *testing.T) {
		target := target
		target.Previous = ""
		e := final
		e.Previous = Digest(nil)
		if e.Follows(target) {
			t.Fatal("final evidence followed a predecessor with no encoding")
		}
	})
	t.Run("invalid_final", func(t *testing.T) {
		e := final
		e.Reading.Backend = e.Start.PID
		if e.Follows(target) {
			t.Fatal("invalid final evidence followed target")
		}
	})
}
