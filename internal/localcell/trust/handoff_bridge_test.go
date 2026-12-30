package trust

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	bridgeTestFirst  = "stable-1-aaaaaaaaaaaaaaaa"
	bridgeTestSecond = "stable-2-bbbbbbbbbbbbbbbb"
	bridgeTestThird  = "stable-3-cccccccccccccccc"
)

// Every digest is 64 times one digit, so a swapped member is visible.
func bridgeTestDigest(digit string) string { return strings.Repeat(digit, 64) }

func bridgeTestReceipt(name string) *ActivationReceipt {
	return &ActivationReceipt{
		Version: 1, Generation: name, Host: "bin/host", Args: []string{"serve", "--quiet"},
		Identity:    HostIdentity{Device: 7, Inode: 13, Size: 42, Digest: bridgeTestDigest("9")},
		ActivatedAt: time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC),
	}
}

func TestHandoffBridgeRoundTrip(t *testing.T) {
	anchor := HandoffAnchor{Document: bridgeTestDigest("a"), Installed: bridgeTestDigest("b")}
	binding, activeBinding := bridgeTestDigest("c"), bridgeTestDigest("d")
	past := func(state string) HandoffRecord {
		return HandoffRecord{
			State: state, Receipt: bridgeTestReceipt(bridgeTestFirst), Revision: 5,
			Predecessor: &HandoffPredecessor{Generation: bridgeTestThird, Revision: 3}, UpdateBinding: &binding, StagingAnchor: anchor,
		}
	}
	// A superseded or retired row needs an activated one with a later revision.
	active := HandoffRecord{
		State: "activated", Receipt: bridgeTestReceipt(bridgeTestSecond), Revision: 7,
		Predecessor: &HandoffPredecessor{Generation: bridgeTestFirst, Revision: 5}, UpdateBinding: &activeBinding, StagingAnchor: anchor,
	}
	for _, row := range []struct {
		state       string
		generations map[string]HandoffRecord
	}{
		{"staged", map[string]HandoffRecord{bridgeTestFirst: {State: "staged", StagingAnchor: anchor}}},
		{"activating", map[string]HandoffRecord{bridgeTestFirst: {
			State: "activating", Predecessor: &HandoffPredecessor{Generation: bridgeTestThird, Revision: 8}, StagingAnchor: anchor,
		}}},
		{"activated", map[string]HandoffRecord{bridgeTestSecond: active}},
		{"superseded", map[string]HandoffRecord{bridgeTestFirst: past("superseded"), bridgeTestSecond: active}},
		{"retired", map[string]HandoffRecord{bridgeTestFirst: past("retired"), bridgeTestSecond: active}},
		{"faulted", map[string]HandoffRecord{bridgeTestFirst: {
			State: "faulted", Predecessor: &HandoffPredecessor{Generation: bridgeTestThird, Revision: 7}, StagingAnchor: anchor,
		}}},
	} {
		t.Run(row.state, func(t *testing.T) {
			want := HandoffJournal{Version: 2, Revision: 9, Generations: row.generations}
			// A refused encode leaves no bytes, which decode to the zero journal,
			// so the comparison also catches a conversion that the codec refuses.
			data, encodeErr := encodeHandoffJournal(want)
			got, decodeErr := decodeHandoffJournal(data)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round trip of state %s: the decoded journal differs from the original", row.state)
			}
			if encodeErr != nil || decodeErr != nil || got.Version != 2 {
				t.Fatalf("round trip of state %s: a conversion failed or lost version 2", row.state)
			}
		})
	}
	old := HandoffJournal{Version: 1, Revision: 9, Generations: map[string]HandoffRecord{bridgeTestSecond: active}}
	if data, err := encodeHandoffJournal(old); err != ReasonStateInvalid || data != nil {
		t.Fatal("version 1 journal: encoding must refuse it although its rows are valid")
	}
}

func TestHandoffBridgeEmptyBytes(t *testing.T) {
	data, err := encodeHandoffJournal(HandoffJournal{Version: 2, Revision: 0, Generations: map[string]HandoffRecord{}})
	if err != nil {
		t.Fatal("empty journal: encoding refused it")
	}
	if string(data) != `{"generations":{},"revision":0,"version":2}` {
		t.Fatal("empty journal: the encoded bytes differ from the literal")
	}
}

// TestHandoffBridgeDecodedMapNonNil pins M563.2(d): a decoded journal's
// Generations map is never nil. Callers test the error or the map's length.
func TestHandoffBridgeDecodedMapNonNil(t *testing.T) {
	// The empty journal has zero rows but still decodes to a non-nil map.
	data, err := encodeHandoffJournal(HandoffJournal{Version: 2, Generations: map[string]HandoffRecord{}})
	if err != nil {
		t.Fatalf("empty journal encode refused: %s", reasonOf(err))
	}
	got, err := decodeHandoffJournal(data)
	if err != nil {
		t.Fatalf("empty journal decode refused: %s", reasonOf(err))
	}
	if got.Generations == nil {
		t.Fatal("decoded journal map is nil for the empty journal")
	}
}

func TestHandoffBridgeMultiRowBytes(t *testing.T) {
	binding := bridgeTestDigest("0")
	journal := HandoffJournal{Version: 2, Revision: 9, Generations: map[string]HandoffRecord{
		// The first activation of an installation records the empty pair.
		bridgeTestFirst: {
			State: "activated", Receipt: bridgeTestReceipt(bridgeTestFirst), Revision: 5,
			Predecessor: &HandoffPredecessor{}, UpdateBinding: &binding,
			StagingAnchor: HandoffAnchor{Document: bridgeTestDigest("a"), Installed: bridgeTestDigest("b")},
		},
		bridgeTestSecond: {
			State:         "staged",
			StagingAnchor: HandoffAnchor{Document: bridgeTestDigest("c"), Installed: bridgeTestDigest("d")},
		},
		bridgeTestThird: {
			State: "activating", Predecessor: &HandoffPredecessor{Generation: bridgeTestFirst, Revision: 5},
			StagingAnchor: HandoffAnchor{Document: bridgeTestDigest("e"), Installed: bridgeTestDigest("f")},
		},
	}}
	// Written from the encoder's rules: maps in key order, the receipt in the
	// order of its struct. Only the digests are spelled by repetition.
	literal := `{"generations":{` +
		`"stable-1-aaaaaaaaaaaaaaaa":{"activation_revision":5,` +
		`"predecessor":{"activation_revision":0,"generation":""},` +
		`"receipt":{"version":1,"generation":"stable-1-aaaaaaaaaaaaaaaa","host":"bin/host","args":["serve","--quiet"],` +
		`"identity":{"device":7,"inode":13,"size":42,"digest":"` + bridgeTestDigest("9") + `"},"activated_at":"2026-12-01T02:03:04Z"},` +
		`"staging_anchor":{"document":"` + bridgeTestDigest("a") + `","installed":"` + bridgeTestDigest("b") + `"},` +
		`"state":"activated","update_binding":"` + bridgeTestDigest("0") + `"},` +
		`"stable-2-bbbbbbbbbbbbbbbb":{"activation_revision":0,"predecessor":null,"receipt":null,` +
		`"staging_anchor":{"document":"` + bridgeTestDigest("c") + `","installed":"` + bridgeTestDigest("d") + `"},` +
		`"state":"staged","update_binding":null},` +
		`"stable-3-cccccccccccccccc":{"activation_revision":0,` +
		`"predecessor":{"activation_revision":5,"generation":"stable-1-aaaaaaaaaaaaaaaa"},"receipt":null,` +
		`"staging_anchor":{"document":"` + bridgeTestDigest("e") + `","installed":"` + bridgeTestDigest("f") + `"},` +
		`"state":"activating","update_binding":null}` +
		`},"revision":9,"version":2}`
	data, err := encodeHandoffJournal(journal)
	if err != nil {
		t.Fatal("journal of three rows: encoding refused it")
	}
	if string(data) != literal {
		t.Fatal("journal of three rows: the encoded bytes differ from the literal")
	}
	got, err := decodeHandoffJournal([]byte(literal))
	if err != nil {
		t.Fatal("journal of three rows: decoding refused the literal")
	}
	if !reflect.DeepEqual(got, journal) {
		t.Fatal("journal of three rows: the decoded literal differs from the original")
	}
}

func TestHandoffBridgeRefusals(t *testing.T) {
	anchor := HandoffAnchor{Document: bridgeTestDigest("a"), Installed: bridgeTestDigest("b")}
	t.Run("encode-wrong-version", func(t *testing.T) {
		if data, err := encodeHandoffJournal(HandoffJournal{Version: 1, Generations: nil}); err != ReasonStateInvalid || data != nil {
			t.Fatal("encode-wrong-version: a version 1 journal without a map must be refused")
		}
		// The codec refuses the nil map above by itself. Nothing but its version
		// is wrong with this one.
		if data, err := encodeHandoffJournal(HandoffJournal{Version: 1, Generations: map[string]HandoffRecord{}}); err != ReasonStateInvalid || data != nil {
			t.Fatal("encode-wrong-version: an otherwise valid version 1 journal must be refused")
		}
	})
	t.Run("encode-generations-nil", func(t *testing.T) {
		if data, err := encodeHandoffJournal(HandoffJournal{Version: 2, Generations: nil}); err != ReasonStateInvalid || data != nil {
			t.Fatal("encode-generations-nil: a journal without a map must be refused")
		}
	})
	t.Run("encode-bad-anchor", func(t *testing.T) {
		bad := HandoffAnchor{Document: strings.Repeat("a", 63), Installed: anchor.Installed}
		journal := HandoffJournal{Version: 2, Revision: 1, Generations: map[string]HandoffRecord{bridgeTestFirst: {State: "staged", StagingAnchor: bad}}}
		if data, err := encodeHandoffJournal(journal); err != ReasonStateInvalid || data != nil {
			t.Fatal("encode-bad-anchor: a document digest of 63 characters must be refused")
		}
	})
	t.Run("encode-non-ascii-name", func(t *testing.T) {
		const name = "stable-1-aaaaaaaaaaaaaaa\u00e9"
		journal := HandoffJournal{Version: 2, Revision: 1, Generations: map[string]HandoffRecord{name: {State: "staged", StagingAnchor: anchor}}}
		if data, err := encodeHandoffJournal(journal); err != ReasonStateInvalid || data != nil {
			t.Fatal("encode-non-ascii-name: an invalid generation name must be refused")
		}
	})
	t.Run("decode-wrong-version", func(t *testing.T) {
		got, err := decodeHandoffJournal([]byte(`{"generations":{},"revision":0,"version":1}`))
		if err != ReasonStateInvalid || !reflect.DeepEqual(got, HandoffJournal{}) {
			t.Fatal("decode-wrong-version: version 1 bytes must be refused with a zero journal")
		}
	})
	t.Run("decode-unknown-member", func(t *testing.T) {
		got, err := decodeHandoffJournal([]byte(`{"generations":{},"revision":0,"version":2,"extra":true}`))
		if err != ReasonStateInvalid || !reflect.DeepEqual(got, HandoffJournal{}) {
			t.Fatal("decode-unknown-member: an unknown member must be refused with a zero journal")
		}
	})
	t.Run("decode-missing-member", func(t *testing.T) {
		got, err := decodeHandoffJournal([]byte(`{"generations":{},"version":2}`))
		if err != ReasonStateInvalid || !reflect.DeepEqual(got, HandoffJournal{}) {
			t.Fatal("decode-missing-member: a missing revision must be refused with a zero journal")
		}
	})
	t.Run("decode-invalid-json", func(t *testing.T) {
		got, err := decodeHandoffJournal([]byte("not json"))
		if err != ReasonStateInvalid || !reflect.DeepEqual(got, HandoffJournal{}) {
			t.Fatal("decode-invalid-json: bytes that are not JSON must be refused with a zero journal")
		}
	})
}

func TestHandoffBridgeVersionProbe(t *testing.T) {
	// The bytes that version 1 writes, with their other members.
	version1 := func(revision uint64, generations map[string]HandoffRecord) string {
		data, err := json.Marshal(HandoffJournal{Version: 1, Revision: revision, Generations: generations})
		if err != nil {
			t.Fatal("version 1 journal: the fixture could not be marshaled")
		}
		return string(data)
	}
	for _, row := range []struct {
		name, data string
		want       bool
	}{
		{"version-1", `{"version":1}`, true},
		{"version-1-space", `{"version": 1}`, true},
		{"version-1-two-spaces", `{"version":  1}`, true},
		{"version-1-tab", "{\"version\":\t1}", true},
		{"version-1-newline", "{\"version\":\n1}", true},
		{"version-1-space-after", `{"version":1 }`, true},
		{"version-1-newline-after", "{\"version\":1\n}", true},
		{"version-1-spaces-everywhere", `{ "version" : 1 }`, true},
		{"version-1-journal-empty", version1(0, map[string]HandoffRecord{}), true},
		{"version-1-journal-one-row", version1(1, map[string]HandoffRecord{bridgeTestFirst: {State: "staged"}}), true},
		{"empty-object", `{}`, false},
		{"version-2", `{"version":2}`, false},
		{"version-string", `{"version":"1"}`, false},
		{"version-float", `{"version":1.0}`, false},
		{"version-exp", `{"version":1e0}`, false},
		{"version-leading-zero", `{"version":01}`, false},
		{"missing-version", `{"other":1}`, false},
		{"top-level-array", `[]`, false},
		{"duplicate-version", `{"version":1,"version":1}`, false},
		{"invalid-utf8", "{\"a\":\"\xff\",\"version\":1}", false},
		{"version-2-journal", `{"generations":{},"revision":0,"version":2}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if handoffVersionProbe([]byte(row.data)) != row.want {
				t.Fatalf("version probe of %s: the answer must be %t", row.name, row.want)
			}
		})
	}
}

// TestHandoffJournalCodecExclusivity refuses any non-test source file that
// names the bridge's codec entries outside the small closed set of production
// files that may call them, and any that reads or writes handoff.json through
// encoding/json. It replaces TestHandoffBridgeDark now that the first callers
// have landed.
func TestHandoffJournalCodecExclusivity(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("package sources are unavailable")
	}
	bridgeAllowed := map[string]bool{
		"handoff.go":              true,
		"handoff_bridge.go":       true,
		"installation_initial.go": true,
	}
	probeAllowed := map[string]bool{
		"handoff.go":        true,
		"handoff_bridge.go": true,
	}
	bytesWriteAllowed := map[string]bool{
		"binding_unix.go":  true,
		"handoff.go":       true,
		"session_state.go": true,
	}
	bridgeRead := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		// Files behind any build constraint are parsed too.
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("source parse failed in %s", name)
		}
		if name == "handoff_bridge.go" {
			bridgeRead = true
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok {
				switch id.Name {
				case "encodeHandoffJournal", "decodeHandoffJournal":
					if !bridgeAllowed[name] {
						t.Errorf("%s names the bridge's %s: only handoff.go, installation_initial.go and handoff_bridge.go may", name, id.Name)
					}
				case "handoffVersionProbe":
					if !probeAllowed[name] {
						t.Errorf("%s names the probe %s: only handoff.go and handoff_bridge.go may", name, id.Name)
					}
				case "writeJSONBytesRecord":
					if !bytesWriteAllowed[name] {
						t.Errorf("%s names the exact-bytes write %s: only handoff.go, session_state.go and binding_unix.go may", name, id.Name)
					}
				case "writeRecordBytes":
					if name != "session_state.go" && name != "handoff.go" {
						t.Errorf("%s names the session's exact-bytes write %s: only session_state.go and handoff.go may", name, id.Name)
					}
				}
			}
			// The bridge is the only non-test path that may marshal or
			// unmarshal a HandoffJournal. A non-bridge non-test file that
			// calls encoding/json's Marshal or Unmarshal on the type is a
			// second codec by another name and is refused (M560 D.1 note,
			// R2 §8 source-test control).
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			// The JSON record helpers marshal or unmarshal the value they
			// are given, so a call with the journal's name is the same
			// second codec whatever the value's type is.
			if helper := jsonRecordHelper(call); helper != "" && namesJournalFile(call) {
				t.Errorf("%s gives handoff.json to %s: only loadHandoff and saveHandoff may read or write the journal, through the bridge", name, helper)
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "json" || (sel.Sel.Name != "Marshal" && sel.Sel.Name != "Unmarshal") {
				return true
			}
			if name == "handoff_bridge.go" {
				return true
			}
			for _, arg := range call.Args {
				if journalExpression(arg) {
					t.Errorf("%s calls json.%s on a HandoffJournal: only handoff_bridge.go may", name, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if !bridgeRead {
		t.Fatal("handoff_bridge.go was not among the scanned sources")
	}
}

// jsonRecordHelper returns the name of the called helper that reads or writes a
// private record through encoding/json, or "" for any other call.
func jsonRecordHelper(call *ast.CallExpr) string {
	var name string
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
	}
	switch name {
	case "writeRecord", "writeJSONRecord", "readPrivateJSON":
		return name
	}
	return ""
}

// namesJournalFile reports whether an argument of the call holds the literal
// "handoff.json". A name that reaches the call through a variable or a constant
// is not caught.
func namesJournalFile(call *ast.CallExpr) bool {
	found := false
	for _, arg := range call.Args {
		ast.Inspect(arg, func(node ast.Node) bool {
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if text, err := strconv.Unquote(lit.Value); err == nil && text == "handoff.json" {
					found = true
				}
			}
			return !found
		})
	}
	return found
}

// journalExpression reports whether the given expression refers to a
// HandoffJournal by its composite literal or by a unary address or a star
// dereference of one. A variable whose type the walker cannot resolve is not
// caught; this guard is deliberate on composite literals so a one-line
// mutation such as json.Marshal(HandoffJournal{}) is refused.
func journalExpression(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.CompositeLit:
		return journalType(e.Type)
	case *ast.UnaryExpr:
		return journalExpression(e.X)
	case *ast.StarExpr:
		return journalExpression(e.X)
	}
	return false
}

func journalType(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "HandoffJournal"
	case *ast.StarExpr:
		return journalType(e.X)
	}
	return false
}

func TestHandoffWriterBytesRefused(t *testing.T) {
	checks := 0
	check := func(string) error {
		checks++
		return nil
	}
	if err := writeJSONBytesRecord(t.TempDir(), "a/b.json", ".handoff-tmp-", []byte("{}"), check); err != ReasonStateIO || checks != 0 {
		t.Fatal("record write: a name with a directory must be refused before any step")
	}
	observed := 0
	record := func(string) { observed++ }
	err := (&writerSession{observe: record}).writeRecordBytes(context.Background(), t.TempDir(), "a/b.json", []byte("{}"))
	if err != ReasonStateIO || observed != 0 {
		t.Fatal("session write: a refused name must not be observed or published")
	}
}

func TestHandoffBridgeAnchors(t *testing.T) {
	installed := InstalledRecord{RootSequence: 3, DelegationSequence: 7}
	anchor := HandoffAnchor{Document: strings.Repeat("a", 64), Installed: installedCommitment(installed)}
	state := StateSnapshot{
		RootSequence: 3, DelegationSequence: 7,
		Installed: map[string]InstalledRecord{anchor.Document: installed},
	}
	if !HandoffAnchorPresent(anchor) || !HandoffAnchorAdmitted(anchor, state) {
		t.Fatal("anchors at the exact floors were refused")
	}
	for _, test := range []struct {
		name string
		edit func(*HandoffAnchor, *StateSnapshot)
	}{
		{"document_anchor", func(a *HandoffAnchor, _ *StateSnapshot) { a.Document = strings.Repeat("b", 64) }},
		{"installed_anchor", func(a *HandoffAnchor, _ *StateSnapshot) { a.Installed = strings.Repeat("c", 64) }},
		{"installed_record", func(a *HandoffAnchor, s *StateSnapshot) {
			r := s.Installed[a.Document]
			r.ReleaseTag = "changed"
			s.Installed[a.Document] = r
		}},
		{"root_floor", func(_ *HandoffAnchor, s *StateSnapshot) { s.RootSequence-- }},
		{"delegation_floor", func(_ *HandoffAnchor, s *StateSnapshot) { s.DelegationSequence-- }},
	} {
		t.Run(test.name, func(t *testing.T) {
			badAnchor, badState := anchor, state
			badState.Installed = maps.Clone(state.Installed)
			test.edit(&badAnchor, &badState)
			if !HandoffAnchorPresent(badAnchor) || HandoffAnchorAdmitted(badAnchor, badState) {
				t.Fatal("changed anchor evidence admitted")
			}
		})
	}
	t.Run("document_format", func(t *testing.T) {
		bad := anchor
		bad.Document = strings.ToUpper(bad.Document)
		if HandoffAnchorPresent(bad) {
			t.Fatal("malformed document anchor accepted")
		}
	})
	t.Run("installed_format", func(t *testing.T) {
		bad := anchor
		bad.Installed = bad.Installed[:63]
		if HandoffAnchorPresent(bad) {
			t.Fatal("malformed installed anchor accepted")
		}
	})
	t.Run("missing_record", func(t *testing.T) {
		bad := HandoffAnchor{Document: strings.Repeat("b", 64), Installed: installedCommitment(InstalledRecord{})}
		if HandoffAnchorAdmitted(bad, state) {
			t.Fatal("absence of an installed record admitted as the zero record")
		}
	})
}

func bridgeTestJournal(t *testing.T) HandoffJournal {
	t.Helper()
	anchor := HandoffAnchor{Document: bridgeTestDigest("a"), Installed: bridgeTestDigest("b")}
	active := bridgeTestReceipt(bridgeTestFirst)
	active.Args = []string{"<first>"}
	binding := strings.Repeat("c", 64)
	older := bridgeTestReceipt(bridgeTestSecond)
	older.Args = nil
	b, err := encodeHandoffJournal(HandoffJournal{Version: 2, Revision: 9, Generations: map[string]HandoffRecord{
		bridgeTestFirst: {
			State: "activated", Revision: 5, Receipt: active, UpdateBinding: &binding, StagingAnchor: anchor,
			Predecessor: &HandoffPredecessor{Generation: bridgeTestSecond, Revision: 2},
		},
		bridgeTestSecond: {
			State: "superseded", Revision: 2, Receipt: older, Predecessor: &HandoffPredecessor{}, StagingAnchor: anchor,
		},
	}})
	if err != nil {
		t.Fatal("bridge fixture could not be encoded")
	}
	j, err := decodeHandoffJournal(b)
	if err != nil {
		t.Fatal("bridge fixture was refused")
	}
	return j
}

func TestHandoffBridgeCanonical(t *testing.T) {
	canonical := func(t *testing.T, j HandoffJournal) string {
		t.Helper()
		got, err := HandoffCanonical(j)
		if err != nil {
			t.Fatal("valid journal did not yield canonical bytes")
		}
		return got
	}
	remaining := func(t *testing.T, image, source, target string) string {
		t.Helper()
		got, err := HandoffRemaining(image, source, target)
		if err != nil {
			t.Fatal("valid image did not yield its remaining rows")
		}
		return got
	}
	j := bridgeTestJournal(t)
	all := canonical(t, j)
	other := remaining(t, all, bridgeTestFirst, "")

	t.Run("exclude_source", func(t *testing.T) {
		changed := bridgeTestJournal(t)
		changed.Revision++
		changed.Generations[bridgeTestFirst].Receipt.Args[0] = ""
		changedAll := canonical(t, changed)
		if changedAll == all {
			t.Fatal("full image omitted participant or journal revision")
		}
		if remaining(t, changedAll, bridgeTestFirst, "") != other {
			t.Fatal("remaining rows included the source or journal revision")
		}
	})
	t.Run("exclude_target", func(t *testing.T) {
		neither := remaining(t, all, bridgeTestFirst, bridgeTestSecond)
		changed := bridgeTestJournal(t)
		changed.Generations[bridgeTestSecond].Receipt.Args = []string{""}
		if remaining(t, canonical(t, changed), bridgeTestFirst, bridgeTestSecond) != neither {
			t.Fatal("remaining rows included the target")
		}
	})
	t.Run("preserve_arguments", func(t *testing.T) {
		changed := bridgeTestJournal(t)
		changed.Generations[bridgeTestSecond].Receipt.Args = []string{}
		if remaining(t, canonical(t, changed), bridgeTestFirst, "") == other {
			t.Fatal("remaining rows collapsed null and empty receipt arguments")
		}
	})
	t.Run("canonical_order", func(t *testing.T) {
		var outer map[string]json.RawMessage
		if json.Unmarshal([]byte(all), &outer) != nil || remaining(t, all, "", "") != string(outer["generations"]) {
			t.Fatal("remaining rows differ from the canonical row bytes")
		}
	})
	t.Run("validate_complete_image", func(t *testing.T) {
		changed := bridgeTestJournal(t)
		delete(changed.Generations, bridgeTestFirst)
		if got, err := HandoffCanonical(changed); err != ReasonStateInvalid || got != "" {
			t.Fatal("invalid full image committed")
		}
	})
	t.Run("detached", func(t *testing.T) {
		changed := bridgeTestJournal(t)
		image := canonical(t, changed)
		row := changed.Generations[bridgeTestFirst]
		row.Receipt.Args[0] = "changed"
		row.Receipt.Identity.Size++
		*row.Predecessor = HandoffPredecessor{}
		*row.UpdateBinding = strings.Repeat("d", 64)
		delete(changed.Generations, bridgeTestSecond)
		if image != all || other != remaining(t, image, bridgeTestFirst, "") {
			t.Fatal("encoded evidence changed with the source")
		}
	})
}

func TestHandoffBridgeSignedHost(t *testing.T) {
	document, err := os.ReadFile(filepath.Join("testdata", "vectors", "positive-built-dist.json"))
	if err != nil {
		t.Fatal("signed fixture unavailable")
	}
	set, err := ParseComponentSet(document)
	if err != nil {
		t.Fatal("signed fixture could not be parsed")
	}
	g, err := generationMetadata(set, set.Platforms[0].Components, digestBytes(document), "linux", "amd64")
	if err != nil {
		t.Fatal("signed fixture metadata could not be projected")
	}
	member, err := HandoffSignedHost(g)
	sum := sha256.Sum256(document)
	wantAnchor := hex.EncodeToString(sum[:])
	wantName := "stable-1-" + wantAnchor[:16]
	data := sha256.Sum256([]byte("data"))
	want := HandoffHostMember{
		Generation: wantName, Document: wantAnchor, Path: "bin/service_host",
		Role: "service_host", Digest: hex.EncodeToString(data[:]), Size: 4,
	}
	if err != nil || member != want {
		t.Fatal("entry evidence differs from the signed fixture")
	}
	t.Run("host_path", func(t *testing.T) {
		g.Host += "-other"
		if _, err := HandoffSignedHost(g); err != ReasonGenerationInvalid {
			t.Fatal("signed member accepted against a different host path")
		}
	})
}

func TestHandoffBridgeReceipt(t *testing.T) {
	root := t.TempDir()
	member := HandoffHostMember{Generation: bridgeTestFirst, Path: "bin/host", Role: "service_host", Size: 4, Digest: strings.Repeat("f", 64)}
	receipt := ActivationReceipt{
		Version: 1, Generation: bridgeTestFirst,
		Host:     filepath.Join(root, "payload", bridgeTestFirst, "service_host", "bin", "host"),
		Identity: HostIdentity{Size: 4, Digest: member.Digest},
	}
	if !HandoffReceiptMatches(root, &receipt, member) {
		t.Fatal("exact receipt with null arguments refused")
	}
	receipt.Args = []string{}
	if !HandoffReceiptMatches(root, &receipt, member) {
		t.Fatal("exact receipt with empty arguments refused")
	}
	for _, test := range []struct {
		name string
		edit func(*ActivationReceipt)
	}{
		{"arguments", func(r *ActivationReceipt) { r.Args = []string{""} }},
		{"path", func(r *ActivationReceipt) { r.Host += "-other" }},
		{"size", func(r *ActivationReceipt) { r.Identity.Size++ }},
		{"digest", func(r *ActivationReceipt) { r.Identity.Digest = strings.Repeat("e", 64) }},
		{"version", func(r *ActivationReceipt) { r.Version++ }},
		{"generation", func(r *ActivationReceipt) {
			r.Generation = bridgeTestSecond
			r.Host = filepath.Join(root, "payload", r.Generation, "service_host", "bin", "host")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := receipt
			test.edit(&bad)
			if HandoffReceiptMatches(root, &bad, member) {
				t.Fatal("receipt with different executable evidence accepted")
			}
		})
	}
}

func TestHandoffReceiptIdentity(t *testing.T) {
	t.Run("legacy", func(t *testing.T) {
		receipt := bridgeTestReceipt(bridgeTestFirst)
		wire := `{"version":1,"generation":"stable-1-aaaaaaaaaaaaaaaa","host":"bin/host","args":["serve","--quiet"],` +
			`"identity":{"device":7,"inode":13,"size":42,"digest":"` + bridgeTestDigest("9") + `"},"activated_at":"2026-12-01T02:03:04Z"}`
		digest := sha256.Sum256([]byte(wire))
		if HandoffReceiptIdentity(receipt) != hex.EncodeToString(digest[:]) {
			t.Fatal("receipt identity changed from SHA-256 over legacy JSON")
		}
	})
	t.Run("missing", func(t *testing.T) {
		if HandoffReceiptIdentity(nil) != "" {
			t.Fatal("absent receipt has an identity")
		}
	})
	t.Run("unencodable", func(t *testing.T) {
		receipt := bridgeTestReceipt(bridgeTestFirst)
		receipt.ActivatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		if HandoffReceiptIdentity(receipt) != "" {
			t.Fatal("unencodable receipt has an identity")
		}
	})
}
