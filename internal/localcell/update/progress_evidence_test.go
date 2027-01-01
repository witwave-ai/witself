package update

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestDecodeProgressEvidenceDispatch(t *testing.T) {
	for _, number := range []int{-1, 0, 19} {
		t.Run(fmt.Sprint(number), func(t *testing.T) {
			defer func() {
				if recover() != nil {
					t.Fatal("out-of-range number was indexed")
				}
			}()
			if kind := ProgressEvidenceKind(number); kind != "" {
				t.Fatal("out-of-range number returned a kind")
			}
			if result, ok := DecodeProgressEvidence(number, "", nil); ok || result != (ProgressEvidence{}) {
				t.Fatal("out-of-range number accepted")
			}
		})
	}
	for _, row := range []struct {
		name, kind string
		body       []byte
	}{
		{"neighbor", "prepared", nil},
		{"unknown", "unknown", nil},
		{"empty", "prepare", []byte{}},
		{"object", "prepare", []byte(`{}`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if result, ok := DecodeProgressEvidence(1, row.kind, row.body); ok || result != (ProgressEvidence{}) {
				t.Fatal("wrong kind or body accepted")
			}
		})
	}
	t.Run("nil", func(t *testing.T) {
		if result, ok := DecodeProgressEvidence(1, "prepare", nil); !ok || result != (ProgressEvidence{}) {
			t.Fatal("nil proof did not decode as empty evidence")
		}
	})
	t.Run("acknowledgment", func(t *testing.T) {
		if result, ok := DecodeProgressEvidence(6, "host-absence", []byte(`{"private":true}`)); !ok || result != (ProgressEvidence{Acknowledgment: true}) {
			t.Fatal("private acknowledgment was not designated")
		}
	})
}

func TestDecodeProgressEvidenceCanonicalBody(t *testing.T) {
	digest := strings.Repeat("f", 64)
	for _, row := range []struct{ name, body string }{
		{"omitted", `{"version":1}`},
		{"extra", fmt.Sprintf(`{"version":1,"witness":%q,"extra":true}`, digest)},
		{"duplicate", fmt.Sprintf(`{"version":1,"version":1,"witness":%q}`, digest)},
		{"order", fmt.Sprintf(`{"witness":%q,"version":1}`, digest)},
		{"whitespace", fmt.Sprintf(`{"version":1, "witness":%q}`, digest)},
		{"spelling", fmt.Sprintf(`{"Version":1,"witness":%q}`, digest)},
		{"trailing_space", fmt.Sprintf(`{"version":1,"witness":%q} `, digest)},
		{"trailing_object", fmt.Sprintf(`{"version":1,"witness":%q}{}`, digest)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if result, ok := DecodeProgressEvidence(10, "copy-witness", []byte(row.body)); ok || result != (ProgressEvidence{}) {
				t.Fatal("noncanonical body accepted")
			}
		})
	}
}

func TestDecodeProgressEvidenceMembers(t *testing.T) {
	const attempt, other = "attempt_eeeeeeeeeeeeeeee", "attempt_ffffffffffffffff"
	digest := strings.Repeat("c", 64)
	short, upper := digest[:63], strings.ToUpper(digest)
	one := []byte{0x80}
	type change struct {
		name string
		body any
	}
	for _, row := range []struct {
		number  int
		kind    string
		good    any
		changes []change
	}{
		{10, "copy-witness", copyProgressEvidence{1, digest}, []change{
			{"version", copyProgressEvidence{2, digest}},
			{"witness_short", copyProgressEvidence{1, short}},
			{"witness_upper", copyProgressEvidence{1, upper}},
		}},
		{12, "migration-measured", migrationProgressEvidence{1, attempt, other, one}, []change{
			{"version", migrationProgressEvidence{2, attempt, other, one}},
			{"postmaster", migrationProgressEvidence{1, "bad", other, one}},
			{"migrator", migrationProgressEvidence{1, attempt, "bad", one}},
			{"measured_null", migrationProgressEvidence{1, attempt, other, nil}},
			{"measured_empty", migrationProgressEvidence{1, attempt, other, []byte{}}},
		}},
		{14, "programs-permitted", programsProgressEvidence{1, attempt, other}, []change{
			{"version", programsProgressEvidence{2, attempt, other}},
			{"server", programsProgressEvidence{1, "bad", other}},
			{"worker", programsProgressEvidence{1, attempt, "bad"}},
			{"equal", programsProgressEvidence{1, attempt, attempt}},
		}},
		{16, "health-evidence", healthProgressEvidence{1, digest, one}, []change{
			{"version", healthProgressEvidence{2, digest, one}},
			{"sql_target_short", healthProgressEvidence{1, short, one}},
			{"sql_target_upper", healthProgressEvidence{1, upper, one}},
			{"live_null", healthProgressEvidence{1, digest, nil}},
			{"live_empty", healthProgressEvidence{1, digest, []byte{}}},
			{"live_too_long", healthProgressEvidence{1, digest, make([]byte, 16385)}},
		}},
		{17, "commit-verified", commitProgressEvidence{1, 1, digest, digest}, []change{
			{"version", commitProgressEvidence{2, 1, digest, digest}},
			{"revision", commitProgressEvidence{1, 0, digest, digest}},
			{"binding_short", commitProgressEvidence{1, 1, short, digest}},
			{"binding_upper", commitProgressEvidence{1, 1, upper, digest}},
			{"receipt_short", commitProgressEvidence{1, 1, digest, short}},
			{"receipt_upper", commitProgressEvidence{1, 1, digest, upper}},
		}},
		{18, "data-landed", landingProgressEvidence{1, digest}, []change{
			{"version", landingProgressEvidence{2, digest}},
			{"ticket_short", landingProgressEvidence{1, short}},
			{"ticket_upper", landingProgressEvidence{1, upper}},
		}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			good, err := json.Marshal(row.good)
			if _, ok := DecodeProgressEvidence(row.number, row.kind, good); err != nil || !ok {
				t.Fatal("valid body refused")
			}
			for _, change := range row.changes {
				t.Run(change.name, func(t *testing.T) {
					raw, err := json.Marshal(change.body)
					if err != nil || bytes.Equal(raw, good) {
						t.Fatal("body change did not produce distinct canonical bytes")
					}
					if result, ok := DecodeProgressEvidence(row.number, row.kind, raw); ok || result != (ProgressEvidence{}) {
						t.Fatal("invalid member accepted")
					}
				})
			}
		})
	}
}

func TestDecodeProgressEvidenceOwnsBytes(t *testing.T) {
	digest := strings.Repeat("c", 64)
	migration := []byte{0x80}
	liveLimit := bytes.Repeat([]byte{0, 0xff}, 8192)
	for _, row := range []struct {
		number int
		kind   string
		body   any
		want   []byte
		claim  func(ProgressEvidence) []byte
	}{
		{12, "migration-measured", migrationProgressEvidence{1, "attempt_eeeeeeeeeeeeeeee", "attempt_ffffffffffffffff", migration}, migration,
			func(result ProgressEvidence) []byte { return result.Migration.Measured }},
		{16, "health-evidence", healthProgressEvidence{1, digest, liveLimit}, liveLimit,
			func(result ProgressEvidence) []byte { return result.Health.Live }},
	} {
		t.Run(row.kind, func(t *testing.T) {
			raw, err := json.Marshal(row.body)
			first, ok := DecodeProgressEvidence(row.number, row.kind, raw)
			second, again := DecodeProgressEvidence(row.number, row.kind, raw)
			clear(raw)
			if err != nil || !ok || !again || !bytes.Equal(row.claim(first), row.want) {
				t.Fatal("opaque bytes at the valid boundary were refused or changed")
			}
			row.claim(first)[0] ^= 1
			if !bytes.Equal(row.claim(second), row.want) {
				t.Fatal("decodes share mutable bytes")
			}
		})
	}
}

func TestMigratedProgress(t *testing.T) {
	const postmaster, migrator = "attempt_eeeeeeeeeeeeeeee", "attempt_ffffffffffffffff"
	measured := []byte{0, 0x80, 0xff}
	t.Run("canonical", func(t *testing.T) {
		const want = `{"version":1,"postmaster":"attempt_eeeeeeeeeeeeeeee","migrator":"attempt_ffffffffffffffff","measured":"AID/"}`
		kind, body, err := MigratedProgress(postmaster, migrator, measured)
		if err != nil || kind != "migration-measured" || string(body) != want {
			t.Fatal("builder did not return the canonical migration progress")
		}
	})
	for _, row := range []struct {
		name                 string
		postmaster, migrator string
		measured             []byte
	}{
		{"postmaster", "bad", migrator, measured},
		{"migrator", postmaster, "bad", measured},
		{"measured_nil", postmaster, migrator, nil},
		{"measured_empty", postmaster, migrator, []byte{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind, body, err := MigratedProgress(row.postmaster, row.migrator, row.measured)
			if err == nil || kind != "" || body != nil {
				t.Fatal("builder returned progress with an invalid migration member")
			}
		})
	}
}

func TestProgramsProgress(t *testing.T) {
	const server, worker = "attempt_eeeeeeeeeeeeeeee", "attempt_ffffffffffffffff"
	t.Run("canonical", func(t *testing.T) {
		const want = `{"version":1,"server":"attempt_eeeeeeeeeeeeeeee","worker":"attempt_ffffffffffffffff"}`
		kind, body, err := ProgramsProgress(server, worker)
		if err != nil || kind != "programs-permitted" || string(body) != want {
			t.Fatal("builder did not return the canonical programs progress")
		}
	})
	for _, row := range []struct{ name, server, worker string }{
		{"server", "bad", worker},
		{"worker", server, "bad"},
		{"equal", server, server},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind, body, err := ProgramsProgress(row.server, row.worker)
			if err == nil || kind != "" || body != nil {
				t.Fatal("builder returned progress with an invalid program attempt")
			}
		})
	}
}

func TestHealthProgress(t *testing.T) {
	digest := strings.Repeat("c", 64)
	live := []byte{0, 0x80, 0xff}
	t.Run("canonical", func(t *testing.T) {
		const want = `{"version":1,"sql_target":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","live":"AID/"}`
		kind, body, err := HealthProgress(digest, live)
		if err != nil || kind != "health-evidence" || string(body) != want {
			t.Fatal("builder did not return the canonical health progress")
		}
	})
	for _, row := range []struct {
		name, digest string
		live         []byte
	}{
		{"sql_target_short", digest[:63], live},
		{"live_nil", digest, nil},
		{"live_too_long", digest, make([]byte, 16385)},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind, body, err := HealthProgress(row.digest, row.live)
			if err == nil || kind != "" || body != nil {
				t.Fatal("builder returned progress with an invalid health member")
			}
		})
	}
}

func TestCommitProgress(t *testing.T) {
	binding, receipt := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Run("canonical", func(t *testing.T) {
		const revision = ^uint64(0)
		want := fmt.Sprintf(`{"version":1,"journal_revision":18446744073709551615,"binding":%q,"receipt":%q}`, binding, receipt)
		kind, body, err := CommitProgress(revision, binding, receipt)
		if err != nil || kind != "commit-verified" || string(body) != want {
			t.Fatal("builder did not return the canonical commit progress")
		}
	})
	for _, row := range []struct {
		name             string
		revision         uint64
		binding, receipt string
	}{
		{"revision", 0, binding, receipt},
		{"binding", 1, strings.ToUpper(binding), receipt},
		{"receipt", 1, binding, receipt[:63]},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind, body, err := CommitProgress(row.revision, row.binding, row.receipt)
			if err == nil || kind != "" || body != nil {
				t.Fatal("builder returned progress with an invalid commit member")
			}
		})
	}
}

func TestLandedProgress(t *testing.T) {
	ticket := strings.Repeat("c", 64)
	t.Run("canonical", func(t *testing.T) {
		want := fmt.Sprintf(`{"version":1,"ticket":%q}`, ticket)
		kind, body, err := LandedProgress(ticket)
		if err != nil || kind != "data-landed" || string(body) != want {
			t.Fatal("builder did not return the canonical landing progress")
		}
	})
	t.Run("ticket", func(t *testing.T) {
		kind, body, err := LandedProgress(strings.ToUpper(ticket))
		if err == nil || kind != "" || body != nil {
			t.Fatal("builder returned progress with an invalid landing ticket")
		}
	})
}

func TestCopyProgress(t *testing.T) {
	witness := strings.Repeat("a", 64)
	t.Run("canonical", func(t *testing.T) {
		want := fmt.Sprintf(`{"version":1,"witness":%q}`, witness)
		kind, body, err := CopyProgress(witness)
		if err != nil || kind != "copy-witness" || string(body) != want {
			t.Fatal("builder did not return the canonical copy progress")
		}
	})
	for _, row := range []struct {
		name, witness string
	}{
		{"empty", ""},
		{"short", witness[:63]},
		{"uppercase", strings.ToUpper(witness)},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind, body, err := CopyProgress(row.witness)
			if err == nil || kind != "" || body != nil {
				t.Fatal("builder returned progress with an invalid copy witness")
			}
		})
	}
}
