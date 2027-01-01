package update

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func moveTicketFixture() MoveTicket {
	ticket := MoveTicket{
		Version: 1, InstallationID: "lc_1", OperationID: "update_1", Generation: 5, Root: "/local/cell",
		OldMove: DataMove{From: "pg", To: "source/pg"}, NewMove: DataMove{From: "copy/pg", To: "pg"},
		Lineage: "lineage_1", OldData: "data_a", NewData: "data_b", OldInventory: strings.Repeat("a", 64),
		OldState: MoveSourceExact, OldControl: strings.Repeat("c", 64),
		NewInventory: strings.Repeat("b", 64), Witness: strings.Repeat("d", 64),
		Target: ManifestTuple{"postgres (PostgreSQL) 16.10", "witself-server 1.2.3", "witself-worker 1.2.3", 24},
	}
	ticket.Final.Attempt = "attempt_abcdefghijklmnop"
	ticket.Final.Digest = strings.Repeat("e", 64)
	return ticket
}

func TestMoveTicketCanonical(t *testing.T) {
	const prefix = `{"Version":1,"Generation":5,"InstallationID":"lc_1","OperationID":"update_1","Root":"/local/cell","Lineage":"lineage_1",` +
		`"OldMove":{"From":"pg","To":"source/pg"},"NewMove":{"From":"copy/pg","To":"pg"},` +
		`"OldData":"data_a","NewData":"data_b","OldControl":"`
	suffix := `,"NewInventory":"` + strings.Repeat("b", 64) + `","Witness":"` + strings.Repeat("d", 64) +
		`","Final":{"Attempt":"attempt_abcdefghijklmnop","Digest":"` + strings.Repeat("e", 64) +
		`"},"Target":{"postgresql_version":"postgres (PostgreSQL) 16.10",` +
		`"server_version":"witself-server 1.2.3","worker_version":"witself-worker 1.2.3","last_verified_schema_version":24}}`
	for _, row := range []struct {
		state, inventory, image string
	}{
		{MoveSourceExact, strings.Repeat("a", 64), `,"OldState":"exact","OldInventory":"` + strings.Repeat("a", 64) + `"`},
		{MoveSourceDiffers, "", `,"OldState":"differs"`},
	} {
		t.Run(row.state, func(t *testing.T) {
			ticket := moveTicketFixture()
			ticket.OldState, ticket.OldInventory = row.state, row.inventory
			want := prefix + strings.Repeat("c", 64) + `"` + row.image + suffix
			raw, err := ticket.Canonical()
			if err != nil || string(raw) != want {
				t.Fatalf("canonical image differs: %v", err)
			}
			got, err := ReadMoveTicket(raw)
			raw[0] = '!'
			if err != nil || got != ticket {
				t.Fatalf("decoded ticket differs: %v", err)
			}
			again, err := got.Canonical()
			if err != nil || string(again) != want {
				t.Fatalf("canonical image changed after altering returned bytes: %v", err)
			}
		})
	}
}

func TestMoveTicketEvidenceFormat(t *testing.T) {
	for _, row := range []struct {
		name, invalid string
		member        func(*MoveTicket) *string
	}{
		{"witness", strings.Repeat("D", 64), func(m *MoveTicket) *string { return &m.Witness }},
		{"final_attempt", "attempt_abcdefghijklmn01", func(m *MoveTicket) *string { return &m.Final.Attempt }},
		{"final_digest", strings.Repeat("g", 64), func(m *MoveTicket) *string { return &m.Final.Digest }},
	} {
		for _, form := range []struct{ name, value string }{{"empty", ""}, {"invalid", row.invalid}} {
			t.Run(row.name+"/"+form.name, func(t *testing.T) {
				ticket := moveTicketFixture()
				member := row.member(&ticket)
				if form.name == "invalid" && len(*member) != len(form.value) {
					t.Fatal("invalid fixture has the wrong length")
				}
				*member = form.value
				if ticket.Valid() {
					t.Error("Valid accepted a malformed evidence member")
				}
				if raw, err := ticket.Canonical(); err != ErrMoveTicket || raw != nil {
					t.Errorf("Canonical accepted a malformed evidence member: %v", err)
				}
				image, err := json.Marshal(ticket)
				if err != nil {
					t.Fatal(err)
				}
				if got, err := ReadMoveTicket(image); err != ErrMoveTicket || got != (MoveTicket{}) {
					t.Errorf("ReadMoveTicket accepted a malformed evidence member: %v", err)
				}
			})
		}
	}
}

func TestMoveTicketRefuses(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*MoveTicket)
	}{
		{"version", func(m *MoveTicket) { m.Version++ }},
		{"generation", func(m *MoveTicket) { m.Generation = 1 }},
		{"installation", func(m *MoveTicket) { m.InstallationID = "" }},
		{"operation", func(m *MoveTicket) { m.OperationID = "../other" }},
		{"lineage", func(m *MoveTicket) { m.Lineage = "" }},
		{"old_data", func(m *MoveTicket) { m.OldData = "" }},
		{"new_data", func(m *MoveTicket) { m.NewData = "" }},
		{"relative_root", func(m *MoveTicket) { m.Root = "local/cell" }},
		{"filesystem_root", func(m *MoveTicket) { m.Root = "/" }},
		{"unclean_root", func(m *MoveTicket) { m.Root = "/local/other/../cell" }},
		{"nul_root", func(m *MoveTicket) { m.Root += "\x00" }},
		{"invalid_utf8_root", func(m *MoveTicket) { m.Root += "\xff" }},
		{"old_move_from", func(m *MoveTicket) { m.OldMove.From = "copy/pg" }},
		{"old_move_to", func(m *MoveTicket) { m.OldMove.To = "pg" }},
		{"new_move_from", func(m *MoveTicket) { m.NewMove.From = "source/pg" }},
		{"new_move_to", func(m *MoveTicket) { m.NewMove.To = "source/pg" }},
		{"identical_data_ids", func(m *MoveTicket) { m.NewData = m.OldData }},
		{"identical_inventory_digests", func(m *MoveTicket) { m.NewInventory = m.OldInventory }},
		{"invalid_old_digest", func(m *MoveTicket) { m.OldInventory = "missing" }},
		{"invalid_old_control", func(m *MoveTicket) { m.OldControl = "" }},
		{"invalid_old_state", func(m *MoveTicket) { m.OldState = "unknown" }},
		{"invalid_new_digest", func(m *MoveTicket) { m.NewInventory = strings.Repeat("B", 64) }},
		{"missing_postgres_version", func(m *MoveTicket) { m.Target.PostgreSQLVersion = "" }},
		{"long_postgres_version", func(m *MoveTicket) { m.Target.PostgreSQLVersion = strings.Repeat("x", 1025) }},
		{"untrimmed_server_version", func(m *MoveTicket) { m.Target.ServerVersion += " " }},
		{"multiline_server_version", func(m *MoveTicket) { m.Target.ServerVersion += "\n4" }},
		{"nul_worker_version", func(m *MoveTicket) { m.Target.WorkerVersion += "\x00" }},
		{"invalid_utf8_worker_version", func(m *MoveTicket) { m.Target.WorkerVersion += "\xff" }},
		{"invalid_core_schema", func(m *MoveTicket) { m.Target.LastVerifiedSchemaVersion = -1 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ticket := moveTicketFixture()
			tt.change(&ticket)
			if raw, err := ticket.Canonical(); err != ErrMoveTicket || raw != nil {
				t.Fatalf("invalid ticket encoded: %v", err)
			}
		})
	}
}

func TestReadMoveTicketOldState(t *testing.T) {
	ticket := moveTicketFixture()
	exact, err := ticket.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	digestMember := []byte(`,"OldInventory":"` + ticket.OldInventory + `"`)
	for _, row := range []struct {
		name string
		raw  []byte
	}{
		{"exact_without_inventory", bytes.Replace(exact, digestMember, nil, 1)},
		{"differs_with_inventory", bytes.Replace(exact, []byte(`"OldState":"exact"`), []byte(`"OldState":"differs"`), 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := ReadMoveTicket(row.raw); err != ErrMoveTicket || got != (MoveTicket{}) {
				t.Fatal("reader accepted a contradictory retained-source inventory")
			}
		})
	}
}

func TestReadMoveTicketRequiresCanonicalImage(t *testing.T) {
	ticket := moveTicketFixture()
	raw, err := ticket.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		image []byte
	}{
		{"duplicate", append([]byte(`{"Version":1,`), raw[1:]...)},
		{"unknown", append([]byte(`{"other":1,`), raw[1:]...)},
		{"wrong_case", bytes.Replace(raw, []byte(`"Version":`), []byte(`"VERSION":`), 1)},
		{"missing_zero_field", bytes.Replace(bytes.Replace(raw, []byte(`:24`), []byte(`:0`), 1), []byte(`,"last_verified_schema_version":0`), nil, 1)},
		{"wrong_type", bytes.Replace(raw, []byte(`"Generation":5`), []byte(`"Generation":"5"`), 1)},
		{"invalid_utf8", bytes.Replace(raw, []byte(ticket.Root), []byte("/local/\xff"), 1)},
		{"identical_data_ids", bytes.Replace(raw, []byte(ticket.NewData), []byte(ticket.OldData), 1)},
		{"identical_inventory_digests", bytes.Replace(raw, []byte(ticket.NewInventory), []byte(ticket.OldInventory), 1)},
		{"reordered", bytes.Replace(raw, []byte(`"Version":1,"Generation":5`), []byte(`"Generation":5,"Version":1`), 1)},
		{"whitespace", append([]byte{' '}, raw...)},
		{"truncation", raw[:len(raw)-1]},
		{"extra_document", append(bytes.Clone(raw), []byte(`{}`)...)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := ReadMoveTicket(tt.image); err != ErrMoveTicket || got != (MoveTicket{}) {
				t.Fatalf("noncanonical ticket decoded: %v", err)
			}
		})
	}
}

func TestReadMoveTicketEvidenceImage(t *testing.T) {
	ticket := moveTicketFixture()
	raw, err := ticket.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	attempt := `"Attempt":"` + ticket.Final.Attempt + `"`
	digest := `"Digest":"` + ticket.Final.Digest + `"`
	for _, row := range []struct {
		name, from, to string
		decodes        bool
	}{
		{"missing_witness", `,"Witness":"` + ticket.Witness + `"`, "", false},
		{"missing_final", `,"Final":{` + attempt + "," + digest + `}`, "", false},
		{"missing_attempt", attempt + ",", "", false},
		{"missing_digest", "," + digest, "", false},
		{"repeated_attempt", attempt, attempt + "," + attempt, true},
		{"repeated_digest", digest, digest + "," + digest, true},
		{"unknown_final_member", attempt, attempt + `,"Other":""`, true},
		{"wrong_case_attempt", `"Attempt":`, `"attempt":`, true},
		{"wrong_case_digest", `"Digest":`, `"digest":`, true},
		{"reordered_final_members", attempt + "," + digest, digest + "," + attempt, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if bytes.Count(raw, []byte(row.from)) != 1 {
				t.Fatal("evidence member anchor does not match once")
			}
			image := bytes.Replace(raw, []byte(row.from), []byte(row.to), 1)
			if row.decodes {
				var decoded MoveTicket
				if err := json.Unmarshal(image, &decoded); err != nil || decoded != ticket || !decoded.Valid() {
					t.Fatalf("noncanonical image did not decode to the original valid ticket: %v", err)
				}
			}
			if got, err := ReadMoveTicket(image); err != ErrMoveTicket || got != (MoveTicket{}) {
				t.Errorf("ReadMoveTicket accepted a noncanonical evidence image: %v", err)
			}
		})
	}
}

func TestDecideLandingTable(t *testing.T) {
	type placement [3]LandingPlace
	// Column order is {}, R, S, RS, C, RC, SC, RSC. Each set contains
	// the sync proofs of the root, source and copy parents, respectively.
	steps := map[placement][8]LandingStep{
		{LandOld, LandAbsent, LandNew}: {LandMoveFirst, LandMoveFirst, LandMoveFirst, LandMoveFirst, LandMoveFirst, LandMoveFirst, LandMoveFirst, LandMoveFirst},
		{LandAbsent, LandOld, LandNew}: {LandSyncFirst, LandSyncFirst, LandSyncFirst, LandMoveSecond, LandSyncFirst, LandSyncFirst, LandSyncFirst, LandMoveSecond},
		{LandNew, LandOld, LandAbsent}: {LandSyncSecond, LandSyncSecond, LandSyncSecond, LandSyncSecond, LandSyncSecond, Landed, LandSyncSecond, Landed},
	}
	stepNames := [...]string{LandRefuse: "refuse", LandMoveFirst: "first_move", LandSyncFirst: "first_durability",
		LandMoveSecond: "second_move", LandSyncSecond: "second_durability", Landed: "landed"}
	states := [...]LandingPlace{LandAbsent, LandOld, LandNew, LandOther, LandUnreadable}
	ticket := moveTicketFixture()
	for _, root := range states {
		for _, source := range states {
			for _, copyPlace := range states {
				for proof, want := range steps[placement{root, source, copyPlace}] {
					t.Run(fmt.Sprintf("%s/%d%d%d-%d", stepNames[want], root, source, copyPlace, proof), func(t *testing.T) {
						var wantErr error
						switch {
						case root == LandUnreadable || source == LandUnreadable || copyPlace == LandUnreadable:
							wantErr = ErrLandingUnreadable
						case want == LandRefuse:
							wantErr = ErrLandingArrangement
						}
						got, err := DecideLanding(ticket, LandingObservation{root, source, copyPlace, LandingSync(proof)})
						if got != want || err != wantErr {
							t.Fatalf("decision = (%d, %v), want (%d, %v)", got, err, want, wantErr)
						}
					})
				}
			}
		}
	}
}

func TestDecideLandingRefusesInvalidEvidence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*MoveTicket, *LandingObservation)
		want   LandingRefusal
	}{
		{"ambiguous_ticket", func(m *MoveTicket, _ *LandingObservation) { m.NewInventory = m.OldInventory }, ErrMoveTicket},
		{"unknown_sync_bit", func(_ *MoveTicket, o *LandingObservation) { o.Synced = 1 << 3 }, ErrLandingSyncProof},
		{"unknown_place", func(_ *MoveTicket, o *LandingObservation) { o.Root = LandOther + 1 }, ErrLandingUnreadable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ticket := moveTicketFixture()
			view := LandingObservation{Root: LandOld, Source: LandAbsent, Copy: LandNew}
			tt.change(&ticket, &view)
			if got, err := DecideLanding(ticket, view); got != LandRefuse || err != tt.want {
				t.Fatalf("decision = (%d, %v), want refusal %v", got, err, tt.want)
			}
		})
	}
}
