package trust

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	handoffV2TestName    = "stable-1-aaaaaaaaaaaaaaaa"
	handoffV2TestHistory = "stable-2-bbbbbbbbbbbbbbbb"
)

func handoffV2TestAnchor() handoffV2Anchor {
	return handoffV2Anchor{strings.Repeat("a", 64), strings.Repeat("b", 64)}
}

func handoffV2TestReceipt(name string) *ActivationReceipt {
	return &ActivationReceipt{
		Version: 1, Generation: name, Host: "",
		Identity: HostIdentity{}, ActivatedAt: time.Time{},
	}
}

func handoffV2TestJournal() handoffV2Journal {
	return handoffV2Journal{2, 9, map[string]handoffV2Row{
		handoffV2TestName: {
			state: "activated", receipt: handoffV2TestReceipt(handoffV2TestName), revision: 5,
			predecessor: &handoffV2Predecessor{handoffV2TestHistory, 2}, anchor: handoffV2TestAnchor(),
		},
	}}
}

func handoffV2TestJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal("synthetic JSON construction failed")
	}
	return data
}

// This fixture spells the wire contract independently of the codec.
func handoffV2TestDocument(t *testing.T, j handoffV2Journal) []byte {
	t.Helper()
	type object = map[string]any
	rows := make(object)
	for name, row := range j.generations {
		var receipt, predecessor any
		if r := row.receipt; r != nil {
			receipt = object{
				"version": r.Version, "generation": r.Generation, "host": r.Host, "args": r.Args,
				"identity": object{
					"device": r.Identity.Device, "inode": r.Identity.Inode,
					"size": r.Identity.Size, "digest": r.Identity.Digest,
				},
				"activated_at": r.ActivatedAt,
			}
		}
		if p := row.predecessor; p != nil {
			predecessor = object{"generation": p.generation, "activation_revision": p.revision}
		}
		rows[name] = object{
			"state": row.state, "receipt": receipt, "activation_revision": row.revision,
			"predecessor": predecessor, "update_binding": row.binding,
			"staging_anchor": object{"document": row.anchor.document, "installed": row.anchor.installed},
		}
	}
	return handoffV2TestJSON(t, object{"version": j.version, "revision": j.revision, "generations": rows})
}

func handoffV2TestEdit(t *testing.T, data []byte, path []string, edit func(map[string]json.RawMessage) []byte) []byte {
	t.Helper()
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		t.Fatal("synthetic object construction failed")
	}
	if len(path) == 0 {
		return edit(object)
	}
	object[path[0]] = handoffV2TestEdit(t, object[path[0]], path[1:], edit)
	// Marshal validates RawMessage. All edits made through this helper are
	// syntactically valid, including duplicate keys.
	return handoffV2TestJSON(t, object)
}

func handoffV2TestRejectDecode(t *testing.T, data []byte, reason string) {
	t.Helper()
	got, err := decodeHandoffV2(data)
	if err != ReasonStateInvalid || got.version != 0 || got.revision != 0 || got.generations != nil {
		t.Fatal(reason)
	}
}

func handoffV2TestRejectEncode(t *testing.T, j handoffV2Journal) {
	t.Helper()
	if got, err := encodeHandoffV2(j); err != ReasonStateInvalid || got != nil {
		t.Fatal("encoding must reject the journal without partial bytes")
	}
}

func handoffV2TestRoundTrip(t *testing.T, j handoffV2Journal) {
	t.Helper()
	wire := handoffV2TestDocument(t, j)
	encoded, err := encodeHandoffV2(j)
	if err != nil {
		t.Fatal("encoding rejected a valid journal")
	}
	fromEncoded, err := decodeHandoffV2(encoded)
	if err != nil || !bytes.Equal(handoffV2TestDocument(t, fromEncoded), wire) {
		t.Fatal("encoding must match the independent wire fixture")
	}
	decoded, err := decodeHandoffV2(wire)
	if err != nil {
		t.Fatal("decoding rejected the independent wire fixture")
	}
	// A parsed offset can use a different Location with the same representation.
	for name, row := range j.generations {
		want, got := row.receipt, decoded.generations[name].receipt
		if want != nil && (got == nil || !got.ActivatedAt.Equal(want.ActivatedAt) ||
			!reflect.DeepEqual(got.Args, want.Args) || got.Identity != want.Identity) {
			t.Fatal("decoding changed the receipt")
		}
	}
	if !bytes.Equal(handoffV2TestDocument(t, decoded), wire) {
		t.Fatal("decoding changed the wire representation")
	}
}

func TestHandoffV2ExactMembers(t *testing.T) {
	j := handoffV2TestJournal()
	valid := handoffV2TestDocument(t, j)
	handoffV2TestRoundTrip(t, j)
	rowPath := []string{"generations", handoffV2TestName}
	levels := []struct {
		name   string
		path   []string
		fields []string
	}{
		{"journal", nil, []string{"version", "revision", "generations"}},
		{"generations", []string{"generations"}, []string{handoffV2TestName}},
		{"row", rowPath, []string{"state", "receipt", "activation_revision", "predecessor", "update_binding", "staging_anchor"}},
		{"predecessor", append(slices.Clone(rowPath), "predecessor"), []string{"generation", "activation_revision"}},
		{"anchor", append(slices.Clone(rowPath), "staging_anchor"), []string{"document", "installed"}},
		{"receipt", append(slices.Clone(rowPath), "receipt"), []string{"version", "generation", "host", "args", "identity", "activated_at"}},
		{"identity", append(slices.Clone(rowPath), "receipt", "identity"), []string{"device", "inode", "size", "digest"}},
	}
	for _, level := range levels {
		t.Run(level.name, func(t *testing.T) {
			check := func(t *testing.T, edit func(map[string]json.RawMessage) []byte) {
				t.Helper()
				wire := handoffV2TestEdit(t, valid, level.path, edit)
				handoffV2TestRejectDecode(t, wire, "decoding must reject the malformed object")
			}
			t.Run("unknown", func(t *testing.T) {
				check(t, func(object map[string]json.RawMessage) []byte {
					object["extra"] = json.RawMessage("null")
					return handoffV2TestJSON(t, object)
				})
			})
			// The subtest's own t keeps a failure here from ending the whole run.
			refuse := func(t *testing.T, edit func(map[string]json.RawMessage) []byte) {
				t.Helper()
				wire := handoffV2TestEdit(t, valid, level.path, edit)
				handoffV2TestRejectDecode(t, wire, "decoding must reject the additional member")
			}
			t.Run("unknown-value", func(t *testing.T) {
				refuse(t, func(object map[string]json.RawMessage) []byte {
					object["extra"] = json.RawMessage(`"value"`)
					return handoffV2TestJSON(t, object)
				})
			})
			for _, member := range level.fields {
				t.Run(member, func(t *testing.T) {
					if level.name != "generations" && member != "staging_anchor" {
						t.Run("omitted", func(t *testing.T) {
							check(t, func(object map[string]json.RawMessage) []byte {
								delete(object, member)
								return handoffV2TestJSON(t, object)
							})
						})
					}
					t.Run("case", func(t *testing.T) {
						check(t, func(object map[string]json.RawMessage) []byte {
							object[strings.ToUpper(member)] = object[member]
							delete(object, member)
							return handoffV2TestJSON(t, object)
						})
					})
					// Struct decoding matches names without case, so the variant
					// carries a value the member itself could hold. It is never
					// null, which a different check refuses.
					t.Run("case-beside", func(t *testing.T) {
						refuse(t, func(object map[string]json.RawMessage) []byte {
							value := object[member]
							if bytes.Equal(value, []byte("null")) {
								value = json.RawMessage("[]")
							}
							object[strings.ToUpper(member[:1])+member[1:]] = value
							return handoffV2TestJSON(t, object)
						})
					})
					for _, escaped := range []bool{false, true} {
						label, key := "duplicate", strconv.Quote(member)
						if escaped {
							label = "escaped-duplicate"
							key = fmt.Sprintf(`"\u%04x%s"`, member[0], member[1:])
						}
						t.Run(label, func(t *testing.T) {
							check(t, func(object map[string]json.RawMessage) []byte {
								data := handoffV2TestJSON(t, object)
								return fmt.Appendf(data[:len(data)-1], ",%s:%s}", key, object[member])
							})
						})
					}
					literals := map[string]json.RawMessage{"wrong-type": json.RawMessage("true")}
					if member != "args" && member != "update_binding" {
						literals["null"] = json.RawMessage("null")
					}
					for label, raw := range literals {
						t.Run(label, func(t *testing.T) {
							check(t, func(object map[string]json.RawMessage) []byte {
								object[member] = raw
								return handoffV2TestJSON(t, object)
							})
						})
					}
				})
			}
		})
	}
	t.Run("missing-staging-anchor", func(t *testing.T) {
		data := handoffV2TestEdit(t, valid, rowPath, func(object map[string]json.RawMessage) []byte {
			delete(object, "staging_anchor")
			return handoffV2TestJSON(t, object)
		})
		handoffV2TestRejectDecode(t, data, "missing staging_anchor must be rejected")
	})

	t.Run("escaped-keys-and-json-whitespace", func(t *testing.T) {
		wire := bytes.ReplaceAll(valid, []byte(`"staging_anchor"`), []byte(`"staging_\u0061nchor"`))
		wire = append(wire, '\t', ' ', '\r', '\n')
		if _, err := decodeHandoffV2(wire); err != nil {
			t.Fatal("decoded key spelling and trailing JSON whitespace must be accepted")
		}
	})

	// encoding/json leaves a zero unchanged when it reads null, so each of these
	// documents would otherwise decode as the legal journal it was made from.
	nullForZero := func(t *testing.T, j handoffV2Journal, path []string, member string) {
		t.Helper()
		wire := handoffV2TestDocument(t, j)
		if _, err := decodeHandoffV2(wire); err != nil {
			t.Fatal("the fixture must decode while the member holds a zero")
		}
		data := handoffV2TestEdit(t, wire, path, func(object map[string]json.RawMessage) []byte {
			if zero := string(object[member]); zero != "0" && zero != `""` {
				t.Fatal("synthetic null site must hold a zero")
			}
			object[member] = json.RawMessage("null")
			return handoffV2TestJSON(t, object)
		})
		handoffV2TestRejectDecode(t, data, "null must be rejected where a zero is legal")
	}
	t.Run("null-for-zero-journal-revision", func(t *testing.T) {
		nullForZero(t, handoffV2Journal{2, 0, map[string]handoffV2Row{}}, nil, "revision")
	})
	for _, state := range []string{"staged", "activating", "faulted", "activated"} {
		row := handoffV2Row{state: state, anchor: handoffV2TestAnchor()}
		if state != "staged" {
			row.predecessor = &handoffV2Predecessor{}
		}
		if state == "activated" {
			row.receipt, row.revision = handoffV2TestReceipt(handoffV2TestName), 5
		}
		j := handoffV2Journal{2, 9, map[string]handoffV2Row{handoffV2TestName: row}}
		if state != "activated" {
			t.Run("null-for-zero-"+state+"-own-revision", func(t *testing.T) {
				nullForZero(t, j, rowPath, "activation_revision")
			})
		}
		if state != "staged" {
			pair := append(slices.Clone(rowPath), "predecessor")
			for _, member := range []string{"generation", "activation_revision"} {
				t.Run("null-for-zero-"+state+"-pair-"+member, func(t *testing.T) {
					nullForZero(t, j, pair, member)
				})
			}
		}
	}

	// The time parser takes a zone hour of 24, which no encoder can write back.
	for name, tc := range map[string]struct {
		zone     string
		offset   int
		accepted bool
	}{
		"east-23": {"+23:59", 23*3600 + 59*60, true},
		"west-23": {"-23:59", -23*3600 - 59*60, true},
		"east-24": {"+24:00", 24 * 3600, false},
		"west-24": {"-24:00", -24 * 3600, false},
	} {
		t.Run("receipt-zone-"+name, func(t *testing.T) {
			j := handoffV2TestJournal()
			r := j.generations[handoffV2TestName].receipt
			r.ActivatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			control := handoffV2TestDocument(t, j)
			if _, err := decodeHandoffV2(control); err != nil {
				t.Fatal("the fixture must decode before its zone changes")
			}
			site := []byte(`"2026-01-02T03:04:05Z"`)
			if bytes.Count(control, site) != 1 {
				t.Fatal("synthetic zone replacement site missing")
			}
			wire := bytes.Replace(control, site, []byte(`"2026-01-02T03:04:05`+tc.zone+`"`), 1)
			r.ActivatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("", tc.offset))
			if !tc.accepted {
				handoffV2TestRejectDecode(t, wire, "decoding must reject a receipt time that cannot be encoded")
				handoffV2TestRejectEncode(t, j)
				return
			}
			if !bytes.Equal(handoffV2TestDocument(t, j), wire) {
				t.Fatal("synthetic zone must match the independent wire fixture")
			}
			handoffV2TestRoundTrip(t, j)
		})
	}

	changes := []struct{ name, before, after string }{
		{"old-version", `"version":2`, `"version":1`},
		{"unknown-version", `"version":2`, `"version":3`},
		{"bad-receipt-version", `"version":1`, `"version":2`},
		{"null-argument", `"args":null`, `"args":["first",null]`},
		{"non-string-argument", `"args":null`, `"args":[0]`},
		{"wrong-argument-container", `"args":null`, `"args":{}`},
		{"binding-number", `"update_binding":null`, `"update_binding":1`},
		{"binding-empty", `"update_binding":null`, `"update_binding":""`},
		{"binding-uppercase", `"update_binding":null`, `"update_binding":"` + strings.Repeat("A", 64) + `"`},
		{"anchor-document-short", `"document":"` + j.generations[handoffV2TestName].anchor.document + `"`, `"document":"a"`},
		{"anchor-installed-nonhex", `"installed":"` + j.generations[handoffV2TestName].anchor.installed + `"`, `"installed":"` + strings.Repeat("g", 64) + `"`},
		{"identity-device-string", `"device":0`, `"device":"0"`},
		{"identity-inode-negative", `"inode":0`, `"inode":-1`},
		{"identity-size-fraction", `"size":0`, `"size":0.5`},
		{"invalid-time", `"activated_at":"0001-01-01T00:00:00Z"`, `"activated_at":"yesterday"`},
		{"invalid-utf8", `"host":""`, "\"host\":\"\xff\""},
		{"high-surrogate", `"host":""`, `"host":"\uD800"`},
		{"low-surrogate", `"host":""`, `"host":"\uDC00"`},
		{"reversed-surrogates", `"host":""`, `"host":"\uDC00\uD800"`},
		{"broken-escape", `"host":""`, `"host":"\q"`},
		{"unescaped-control", `"host":""`, "\"host\":\"\x01\""},
	}
	for _, tc := range changes {
		t.Run(tc.name, func(t *testing.T) {
			if !bytes.Contains(valid, []byte(tc.before)) {
				t.Fatal("synthetic replacement site missing")
			}
			data := bytes.Replace(valid, []byte(tc.before), []byte(tc.after), 1)
			handoffV2TestRejectDecode(t, data, "decoding must reject the changed member")
		})
	}
	t.Run("surrogate-pair", func(t *testing.T) {
		data := bytes.Replace(valid, []byte(`"host":""`), []byte(`"host":"\uD83D\uDE03"`), 1)
		j, err := decodeHandoffV2(data)
		if err != nil || j.generations[handoffV2TestName].receipt.Host != "😃" {
			t.Fatal("decoding must preserve a valid surrogate pair")
		}
	})
	for name, wire := range map[string][]byte{
		"empty": nil, "top-null": []byte("null"), "top-array": []byte("[]"),
		"truncated": valid[:len(valid)-1], "trailing-value": append(bytes.Clone(valid), []byte(" false")...),
		"trailing-non-json-space": append(bytes.Clone(valid), '\v'),
	} {
		t.Run(name, func(t *testing.T) {
			handoffV2TestRejectDecode(t, wire, "decoding must reject malformed or trailing material")
		})
	}

	for name, args := range map[string][]string{
		"nil": nil, "empty": {}, "strings": {"", "β", "a\x00b", "\n\t", "<>&", "😃", "last"},
	} {
		t.Run("args-"+name, func(t *testing.T) {
			j := handoffV2TestJournal()
			r := j.generations[handoffV2TestName].receipt
			r.Args = args
			r.ActivatedAt = time.Date(2026, 1, 2, 3, 4, 5, 600700800, time.FixedZone("", 90*60))
			r.Identity = HostIdentity{Device: ^uint64(0), Inode: 9, Size: -1, Digest: "opaque receipt string"}
			handoffV2TestRoundTrip(t, j)
		})
	}
	for name, set := range map[string]func(*ActivationReceipt){
		"host":   func(r *ActivationReceipt) { r.Host = "\xff" },
		"digest": func(r *ActivationReceipt) { r.Identity.Digest = "\xff" },
		"arg":    func(r *ActivationReceipt) { r.Args = []string{"\xff"} },
		"time":   func(r *ActivationReceipt) { r.ActivatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
	} {
		t.Run("encode-invalid-"+name, func(t *testing.T) {
			j := handoffV2TestJournal()
			set(j.generations[handoffV2TestName].receipt)
			handoffV2TestRejectEncode(t, j)
		})
	}
}

func TestHandoffV2States(t *testing.T) {
	t.Run("bootstrap", func(t *testing.T) {
		handoffV2TestRoundTrip(t, handoffV2Journal{2, 0, map[string]handoffV2Row{}})
	})
	for _, state := range []string{"staged", "activating", "faulted", "activated", "superseded", "retired"} {
		for _, bound := range []bool{false, true} {
			if state == "staged" && bound {
				continue
			}
			label := state + "-ordinary"
			if bound {
				label = state + "-bound"
			}
			t.Run(label, func(t *testing.T) {
				j := handoffV2TestJournal()
				row := j.generations[handoffV2TestName]
				row.state = state
				switch state {
				case "staged":
					row.receipt, row.revision, row.predecessor = nil, 0, nil
				case "activating", "faulted":
					row.receipt, row.revision, row.predecessor = nil, 0, &handoffV2Predecessor{}
				case "activated":
					row.predecessor = &handoffV2Predecessor{}
				case "superseded", "retired":
					j.generations[handoffV2TestHistory] = handoffV2Row{
						state: "activated", receipt: handoffV2TestReceipt(handoffV2TestHistory), revision: 8,
						predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor(),
					}
				}
				if bound {
					binding := strings.Repeat("c", 64)
					row.binding = &binding
				}
				j.generations[handoffV2TestName] = row
				handoffV2TestRoundTrip(t, j)

				path := []string{"generations", handoffV2TestName}
				wire := handoffV2TestDocument(t, j)
				omitted := handoffV2TestEdit(t, wire, path, func(object map[string]json.RawMessage) []byte {
					delete(object, "update_binding")
					return handoffV2TestJSON(t, object)
				})
				handoffV2TestRejectDecode(t, omitted, "update_binding omission must be rejected")
			})
		}
	}

	t.Run("historical-claims-are-unresolved", func(t *testing.T) {
		j := handoffV2TestJournal()
		history := handoffV2TestHistory
		pending := "stable-3-cccccccccccccccc"
		faulted := "stable-4-dddddddddddddddd"
		j.generations[history] = handoffV2Row{
			state: "retired", revision: 4, receipt: handoffV2TestReceipt(history),
			predecessor: &handoffV2Predecessor{"stable-5-eeeeeeeeeeeeeeee", 3}, anchor: handoffV2TestAnchor(),
		}
		j.generations[pending] = handoffV2Row{
			state: "activating", predecessor: &handoffV2Predecessor{history, 7}, anchor: handoffV2TestAnchor(),
		}
		j.generations[faulted] = handoffV2Row{
			state: "faulted", predecessor: &handoffV2Predecessor{history, 7}, anchor: handoffV2TestAnchor(),
		}
		handoffV2TestRoundTrip(t, j)
	})

	staged := handoffV2Row{state: "staged", anchor: handoffV2TestAnchor()}
	activating := handoffV2Row{state: "activating", predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor()}
	faulted := activating
	faulted.state = "faulted"
	activated := handoffV2TestJournal().generations[handoffV2TestName]
	binding := strings.Repeat("c", 64)
	cases := []struct {
		name   string
		row    handoffV2Row
		change func(*handoffV2Row)
	}{
		{"unknown-state", staged, func(r *handoffV2Row) { r.state = "active" }},
		{"differently-cased-state", staged, func(r *handoffV2Row) { r.state = "Staged" }},
		{"staged-receipt", staged, func(r *handoffV2Row) { r.receipt = activated.receipt }},
		{"staged-own", staged, func(r *handoffV2Row) { r.revision = 1 }},
		{"staged-predecessor", staged, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{} }},
		{"staged-binding", staged, func(r *handoffV2Row) { r.binding = &binding }},
		{"activating-receipt", activating, func(r *handoffV2Row) { r.receipt = activated.receipt }},
		{"activating-own", activating, func(r *handoffV2Row) { r.revision = 1 }},
		{"activating-null-predecessor", activating, func(r *handoffV2Row) { r.predecessor = nil }},
		{"activating-predecessor-at-j", activating, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{handoffV2TestHistory, 9} }},
		{"activating-predecessor-after-j", activating, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{handoffV2TestHistory, 10} }},
		{"faulted-receipt", faulted, func(r *handoffV2Row) { r.receipt = activated.receipt }},
		{"faulted-own", faulted, func(r *handoffV2Row) { r.revision = 1 }},
		{"faulted-null-predecessor", faulted, func(r *handoffV2Row) { r.predecessor = nil }},
		{"completed-null-receipt", activated, func(r *handoffV2Row) { r.receipt = nil }},
		{"completed-other-receipt", activated, func(r *handoffV2Row) { r.receipt = handoffV2TestReceipt(handoffV2TestHistory) }},
		{"completed-receipt-version-zero", activated, func(r *handoffV2Row) {
			r.receipt = handoffV2TestReceipt(handoffV2TestName)
			r.receipt.Version = 0
		}},
		{"completed-receipt-version-two", activated, func(r *handoffV2Row) {
			r.receipt = handoffV2TestReceipt(handoffV2TestName)
			r.receipt.Version = 2
		}},
		{"completed-own-zero", activated, func(r *handoffV2Row) { r.revision = 0 }},
		{"completed-own-after-j", activated, func(r *handoffV2Row) { r.revision = 10 }},
		{"completed-predecessor-at-own", activated, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{handoffV2TestHistory, 5} }},
		{"completed-predecessor-after-own", activated, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{handoffV2TestHistory, 6} }},
		{"half-pair-zero", activated, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{handoffV2TestHistory, 0} }},
		{"half-pair-empty", activated, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{"", 2} }},
		{"bad-predecessor-name", activated, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{"invalid", 2} }},
		{"self-predecessor", activated, func(r *handoffV2Row) { r.predecessor = &handoffV2Predecessor{handoffV2TestName, 2} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := tc.row
			tc.change(&row)
			j := handoffV2Journal{2, 9, map[string]handoffV2Row{handoffV2TestName: row}}
			message := "decoding must reject the invalid state combination"
			if tc.name == "activating-null-predecessor" {
				message = "activating with explicit null predecessor must be rejected"
			}
			handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), message)
			handoffV2TestRejectEncode(t, j)
		})
	}

	refuse := func(t *testing.T, j handoffV2Journal, reason string) {
		t.Helper()
		t.Run("decode", func(t *testing.T) {
			handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), reason)
		})
		t.Run("encode", func(t *testing.T) { handoffV2TestRejectEncode(t, j) })
	}
	const maximum = ^uint64(0)
	for _, tc := range []struct {
		name     string
		state    string
		journal  uint64
		own      uint64
		pair     uint64 // Zero selects the empty pair.
		accepted bool
	}{
		{"faulted-pair-two-below", "faulted", 9, 0, 7, true},
		{"faulted-pair-one-below", "faulted", 9, 0, 8, false},
		{"faulted-pair-at-journal", "faulted", 9, 0, 9, false},
		{"faulted-pair-above-journal", "faulted", 9, 0, 10, false},
		{"faulted-pair-maximum", "faulted", 9, 0, maximum, false},
		{"faulted-journal-one-empty-pair", "faulted", 1, 0, 0, false},
		{"faulted-journal-two-empty-pair", "faulted", 2, 0, 0, true},
		{"faulted-journal-two-pair-one", "faulted", 2, 0, 1, false},
		{"faulted-journal-three-pair-one", "faulted", 3, 0, 1, true},
		{"faulted-journal-three-pair-two", "faulted", 3, 0, 2, false},
		{"faulted-journal-maximum-empty-pair", "faulted", maximum, 0, 0, true},
		{"faulted-journal-maximum-pair-two-below", "faulted", maximum, 0, maximum - 2, true},
		{"faulted-journal-maximum-pair-one-below", "faulted", maximum, 0, maximum - 1, false},
		{"faulted-journal-maximum-pair-at-journal", "faulted", maximum, 0, maximum, false},
		{"activating-pair-one-below", "activating", 9, 0, 8, true},
		{"activating-pair-at-journal", "activating", 9, 0, 9, false},
		{"activating-journal-one-empty-pair", "activating", 1, 0, 0, true},
		{"activating-journal-one-pair-one", "activating", 1, 0, 1, false},
		{"activating-near-maximum-pair-one-below", "activating", maximum - 1, 0, maximum - 2, true},
		{"activating-near-maximum-pair-at-journal", "activating", maximum - 1, 0, maximum - 1, false},
		{"completed-journal-one-own-one", "activated", 1, 1, 0, true},
		{"completed-own-one", "activated", 9, 1, 0, true},
		{"completed-own-one-pair-one", "activated", 9, 1, 1, false},
		{"completed-own-at-journal-pair-one-below", "activated", 9, 9, 8, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := handoffV2Row{
				state: tc.state, revision: tc.own, predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor(),
			}
			if tc.pair != 0 {
				row.predecessor = &handoffV2Predecessor{handoffV2TestHistory, tc.pair}
			}
			if tc.state == "activated" {
				row.receipt = handoffV2TestReceipt(handoffV2TestName)
			}
			j := handoffV2Journal{2, tc.journal, map[string]handoffV2Row{handoffV2TestName: row}}
			if tc.accepted {
				handoffV2TestRoundTrip(t, j)
				return
			}
			refuse(t, j, "decoding must reject a revision on the wrong side of its bound")
		})
	}

	// Two rows leave no visiting order that could change the outcome, and each
	// refused census differs from an accepted one in a single member.
	third := "stable-3-cccccccccccccccc"
	completed := func(name, state string, revision uint64) handoffV2Row {
		return handoffV2Row{
			state: state, receipt: handoffV2TestReceipt(name), revision: revision,
			predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor(),
		}
	}
	for _, tc := range []struct {
		name     string
		state    string
		revision uint64
		accepted bool
	}{
		{"one-active-one-older", "superseded", 4, true},
		{"two-active", "activated", 4, false},
		{"active-ties-history", "superseded", 5, false},
		{"active-not-greatest", "superseded", 6, false},
	} {
		t.Run("two-row-census-"+tc.name, func(t *testing.T) {
			j := handoffV2Journal{2, 9, map[string]handoffV2Row{
				handoffV2TestName:    completed(handoffV2TestName, "activated", 5),
				handoffV2TestHistory: completed(handoffV2TestHistory, tc.state, tc.revision),
			}}
			if tc.accepted {
				handoffV2TestRoundTrip(t, j)
				return
			}
			refuse(t, j, "decoding must reject the two row census in every order")
		})
	}
	// Keeping the last historical revision instead of the greatest is wrong only
	// in some visiting orders. Map order is random, so repeat both directions.
	t.Run("greatest-of-several-repeated", func(t *testing.T) {
		const repetitions = 512
		j := handoffV2Journal{2, 9, map[string]handoffV2Row{
			handoffV2TestName:    completed(handoffV2TestName, "activated", 5),
			handoffV2TestHistory: completed(handoffV2TestHistory, "superseded", 3),
			third:                completed(third, "retired", 4),
		}}
		handoffV2TestRoundTrip(t, j)
		j.generations[handoffV2TestHistory] = completed(handoffV2TestHistory, "superseded", 6)
		wire := handoffV2TestDocument(t, j)
		for range repetitions {
			handoffV2TestRejectDecode(t, wire, "decoding must compare the greatest historical revision")
			handoffV2TestRejectEncode(t, j)
		}
	})

	for name, j := range map[string]handoffV2Journal{
		"row-at-bootstrap": {2, 0, map[string]handoffV2Row{handoffV2TestName: staged}},
		"invalid-row-name": {2, 9, map[string]handoffV2Row{"invalid": staged}},
		"wrong-version":    {0, 9, map[string]handoffV2Row{}},
	} {
		t.Run(name, func(t *testing.T) {
			handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), "decoding must reject the invalid journal")
			handoffV2TestRejectEncode(t, j)
		})
	}
	t.Run("nil-rows", func(t *testing.T) {
		handoffV2TestRejectEncode(t, handoffV2Journal{version: 2})
	})
}

func TestHandoffV2Limits(t *testing.T) {
	t.Run("bytes", func(t *testing.T) {
		if maxStateBytes != 8388608 {
			t.Fatal("the byte limit must be exactly 8 MiB")
		}
		j := handoffV2TestJournal()
		r := j.generations[handoffV2TestName].receipt
		r.Host = "\u2028\nβ"
		room := maxStateBytes - len(handoffV2TestDocument(t, j))
		r.Host += strings.Repeat("<", room/6) + strings.Repeat("x", room%6)
		if size := len(handoffV2TestDocument(t, j)); size != maxStateBytes {
			t.Fatal("synthetic escaped fixture must be exactly at the byte limit")
		}
		handoffV2TestRoundTrip(t, j)
		wire := handoffV2TestDocument(t, j)
		handoffV2TestRejectDecode(t, append(wire, ' '), "one extra whitespace byte must exceed the decoder limit")
		r.Host += "x"
		handoffV2TestRejectEncode(t, j)
		handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), "one extra encoded byte must exceed the decoder limit")
	})
	t.Run("bytes-with-several-generations", func(t *testing.T) {
		j := handoffV2TestJournal()
		for _, name := range []string{handoffV2TestHistory, "stable-3-cccccccccccccccc"} {
			j.generations[name] = handoffV2Row{state: "staged", anchor: handoffV2TestAnchor()}
		}
		r := j.generations[handoffV2TestName].receipt
		r.Host = strings.Repeat("x", maxStateBytes-len(handoffV2TestDocument(t, j)))
		if size := len(handoffV2TestDocument(t, j)); size != maxStateBytes {
			t.Fatal("synthetic three row fixture must be exactly at the byte limit")
		}
		handoffV2TestRoundTrip(t, j)
		r.Host += "x"
		handoffV2TestRejectEncode(t, j)
		handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), "one byte past an exact fit with several rows must be rejected")
	})
	for field, set := range map[string]func(*handoffV2Row, string){
		"document":  func(r *handoffV2Row, s string) { r.anchor.document = s },
		"installed": func(r *handoffV2Row, s string) { r.anchor.installed = s },
		"binding":   func(r *handoffV2Row, s string) { r.binding = &s },
	} {
		alphabet := strings.Repeat("0123456789abcdef", 4)
		for _, tc := range []struct {
			name     string
			value    string
			accepted bool
		}{
			{"every-digit", alphabet, true},
			{"length-63", alphabet[:63], false},
			{"length-65", alphabet + "0", false},
			{"before-0", alphabet[:63] + "/", false},
			{"after-9", alphabet[:63] + ":", false},
			{"before-a", alphabet[:63] + "`", false},
			{"after-f", alphabet[:63] + "g", false},
			{"uppercase", alphabet[:63] + "F", false},
		} {
			t.Run("opaque-"+field+"-"+tc.name, func(t *testing.T) {
				j := handoffV2TestJournal()
				row := j.generations[handoffV2TestName]
				set(&row, tc.value)
				j.generations[handoffV2TestName] = row
				if tc.accepted {
					handoffV2TestRoundTrip(t, j)
					return
				}
				handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), "decoding must reject the opaque string")
				handoffV2TestRejectEncode(t, j)
			})
		}
	}
	t.Run("escape-accounting-and-empty-args", func(t *testing.T) {
		j := handoffV2TestJournal()
		r := j.generations[handoffV2TestName].receipt
		r.Identity.Digest = "\x01\b\f\n\r\t\\\"<>&\u2028\u2029é"
		for _, args := range [][]string{{}, {"", "😀", "\x00", "a\tb"}} {
			r.Host = ""
			r.Args = args
			r.Host = strings.Repeat("x", maxStateBytes-len(handoffV2TestDocument(t, j)))
			handoffV2TestRoundTrip(t, j)
			r.Host += "x"
			handoffV2TestRejectEncode(t, j)
		}
	})
	t.Run("rows", func(t *testing.T) {
		j := handoffV2Journal{2, 1, make(map[string]handoffV2Row)}
		for i := range 1024 {
			name := fmt.Sprintf("stable-%d-aaaaaaaaaaaaaaaa", i+1)
			j.generations[name] = handoffV2Row{state: "staged", anchor: handoffV2TestAnchor()}
		}
		handoffV2TestRoundTrip(t, j)
		j.generations[handoffV2TestHistory] = handoffV2Row{state: "staged", anchor: handoffV2TestAnchor()}
		handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), "one extra row must exceed the decoder limit")
		handoffV2TestRejectEncode(t, j)
	})
	t.Run("depth", func(t *testing.T) {
		nested := func(depth int) []byte {
			return []byte(strings.Repeat("[", depth) + "null" + strings.Repeat("]", depth))
		}
		if localJSONProfile(nested(64)) != nil || localJSONProfile(nested(65)) != ReasonStateInvalid {
			t.Fatal("synthetic nesting must straddle the local profile limit")
		}
		// No schema-valid v2 object can reach this depth. Put the nested
		// value in a known member and require rejection at both depths.
		wire := handoffV2TestDocument(t, handoffV2TestJournal())
		for _, depth := range []int{64, 65} {
			data := bytes.Replace(wire, []byte(`"args":null`), append([]byte(`"args":`), nested(depth-4)...), 1)
			if (localJSONProfile(data) == nil) != (depth == 64) {
				t.Fatal("embedded nesting must straddle the local profile limit")
			}
			handoffV2TestRejectDecode(t, data, "nested argument arrays must be rejected")
		}
	})
	for _, field := range []string{"revision", "activation_revision", "device", "inode"} {
		for name, number := range map[string]string{
			"negative": "-1", "negative-zero": "-0", "overflow": "18446744073709551616",
			"fraction": "1.0", "exponent": "1e0", "leading-zero": "01",
		} {
			t.Run(field+"-"+name, func(t *testing.T) {
				wire := handoffV2TestDocument(t, handoffV2TestJournal())
				pattern := fmt.Sprintf(`"%s":`, field)
				start := bytes.Index(wire, []byte(pattern)) + len(pattern)
				end := start
				for end < len(wire) && wire[end] >= '0' && wire[end] <= '9' {
					end++
				}
				if start == end {
					t.Fatal("synthetic number replacement site missing")
				}
				data := append(bytes.Clone(wire[:start]), number...)
				data = append(data, wire[end:]...)
				handoffV2TestRejectDecode(t, data, "decoding must reject invalid unsigned integer syntax or range")
			})
		}
	}
	t.Run("nonpending-maximum", func(t *testing.T) {
		j := handoffV2TestJournal()
		j.revision = ^uint64(0)
		r := j.generations[handoffV2TestName]
		r.revision = j.revision
		r.predecessor.revision = j.revision - 1
		j.generations[handoffV2TestName] = r
		handoffV2TestRoundTrip(t, j)
	})
	t.Run("pending-at-maximum", func(t *testing.T) {
		j := handoffV2Journal{2, ^uint64(0), map[string]handoffV2Row{
			handoffV2TestName: {state: "activating", predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor()},
		}}
		handoffV2TestRejectDecode(t, handoffV2TestDocument(t, j), "activating at maximum journal revision must be rejected")
		handoffV2TestRejectEncode(t, j)
		j.revision--
		handoffV2TestRoundTrip(t, j)
	})
	t.Run("revision-ties-and-activation-counts", func(t *testing.T) {
		j := handoffV2TestJournal()
		other := "stable-3-cccccccccccccccc"
		j.generations[handoffV2TestHistory] = handoffV2Row{
			state: "superseded", receipt: handoffV2TestReceipt(handoffV2TestHistory),
			revision: 4, predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor(),
		}
		j.generations[other] = handoffV2Row{
			state: "retired", receipt: handoffV2TestReceipt(other),
			revision: 4, predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor(),
		}
		handoffV2TestRoundTrip(t, j)
		for _, mode := range []string{"greatest-tie", "active-not-greatest", "no-active", "two-active", "two-activating"} {
			t.Run(mode, func(t *testing.T) {
				bad := handoffV2Journal{2, j.revision, maps.Clone(j.generations)}
				r := bad.generations[handoffV2TestHistory]
				switch mode {
				case "greatest-tie":
					r.revision = 5
				case "active-not-greatest":
					r.revision = 6
				case "no-active":
					delete(bad.generations, handoffV2TestName)
				case "two-active":
					r.state = "activated"
				case "two-activating":
					r = handoffV2Row{state: "activating", predecessor: &handoffV2Predecessor{}, anchor: handoffV2TestAnchor()}
					bad.generations[other] = r
				}
				bad.generations[handoffV2TestHistory] = r
				handoffV2TestRejectDecode(t, handoffV2TestDocument(t, bad), "decoding must reject the invalid revision or activation census")
				handoffV2TestRejectEncode(t, bad)
			})
		}
	})
}

type handoffV2SourceViolation struct {
	file string
	kind string
}

func handoffV2ScanSources(files map[string]*ast.File) []handoffV2SourceViolation {
	const codec = "handoff_v2.go"
	// Exactly these two names, never a pattern.
	authorized := map[string]bool{"handoff_v2_test.go": true, "handoff_bridge.go": true}

	var violations []handoffV2SourceViolation
	deny := func(name, kind string) {
		violations = append(violations, handoffV2SourceViolation{name, kind})
	}
	source := files[codec]
	names := make(map[string]bool)
	addName := func(id *ast.Ident) {
		names[id.Name] = true
		if ast.IsExported(id.Name) || id.Name == "init" {
			deny(codec, "export-or-init")
		}
	}
	for _, decl := range source.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			addName(decl.Name)
			if decl.Recv != nil {
				deny(codec, "method")
			}
		case *ast.GenDecl:
			if decl.Tok == token.VAR {
				deny(codec, "global-variable")
			}
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					addName(spec.Name)
				case *ast.ValueSpec:
					for _, id := range spec.Names {
						addName(id)
					}
				case *ast.ImportSpec:
					if spec.Name != nil || (spec.Path.Value != `"bytes"` &&
						spec.Path.Value != `"encoding/json"` && spec.Path.Value != `"unicode/utf8"`) {
						deny(codec, "import")
					}
				}
			}
		}
	}
	ast.Inspect(source, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.GoStmt, *ast.SendStmt:
			deny(codec, "side-effect")
		case *ast.Field:
			for _, name := range node.Names {
				if ast.IsExported(name.Name) {
					deny(codec, "exported-field")
				}
			}
		case *ast.CallExpr:
			switch fn := node.Fun.(type) {
			case *ast.Ident:
				switch fn.Name {
				case "len", "make", "max", "uint64", "validGenerationName", "localJSONProfile":
				default:
					if !names[fn.Name] {
						deny(codec, "call")
					}
				}
			case *ast.SelectorExpr:
				pkg, ok := fn.X.(*ast.Ident)
				if !ok || pkg.Obj != nil {
					deny(codec, "call")
					break
				}
				switch pkg.Name + "." + fn.Sel.Name {
				case "bytes.Equal", "json.Marshal", "json.Unmarshal", "utf8.ValidString":
				default:
					deny(codec, "call")
				}
			case *ast.ArrayType:
				element, ok := fn.Elt.(*ast.Ident)
				if !ok || fn.Len != nil || element.Name != "byte" {
					deny(codec, "call")
				}
			default:
				deny(codec, "call")
			}
		}
		return true
	})
	for name, file := range files {
		if name == codec || authorized[name] {
			continue
		}
		kind := "ordinary-reference"
		if strings.HasSuffix(name, "_test.go") {
			kind = "other-test-reference"
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if id, ok := node.(*ast.Ident); ok && names[id.Name] {
				deny(name, kind)
			}
			return true
		})
	}
	return violations
}

func TestHandoffV2Isolated(t *testing.T) {
	parse := func(t *testing.T, name string, source any) *ast.File {
		t.Helper()
		file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
		if err != nil {
			t.Fatalf("source parse failed in %s", name)
		}
		return file
	}
	t.Run("package-sources", func(t *testing.T) {
		entries, err := os.ReadDir(".")
		if err != nil {
			t.Fatal("package sources are unavailable")
		}
		files := make(map[string]*ast.File)
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
				files[entry.Name()] = parse(t, entry.Name(), nil)
			}
		}
		if files["handoff_v2.go"] == nil || files["handoff_v2_test.go"] == nil {
			t.Fatal("codec and authorized test sources must both be scanned")
		}
		for _, violation := range handoffV2ScanSources(files) {
			t.Errorf("source isolation violation in %s (%s)", violation.file, violation.kind)
		}
	})
	fixture := map[string]*ast.File{
		"handoff_v2.go":      parse(t, "handoff_v2.go", "package trust; func decodeHandoffV2() {}"),
		"handoff_v2_test.go": parse(t, "handoff_v2_test.go", "package trust; func allowed() { decodeHandoffV2() }"),
		"ordinary.go":        parse(t, "ordinary.go", "package trust; const text = \"decodeHandoffV2\""),
		"other_test.go":      parse(t, "other_test.go", "package trust; func unrelatedTest() {}"),
	}
	t.Run("clean-fixture", func(t *testing.T) {
		if got := handoffV2ScanSources(fixture); len(got) != 0 {
			t.Fatal("clean isolation fixture must pass")
		}
	})
	t.Run("ordinary-reference-fixture", func(t *testing.T) {
		files := maps.Clone(fixture)
		const name = "ordinary_windows.go"
		files[name] = parse(t, name, "//go:build windows\n\npackage trust; func forbidden() { decodeHandoffV2() }")
		want := []handoffV2SourceViolation{{name, "ordinary-reference"}}
		if got := handoffV2ScanSources(files); !reflect.DeepEqual(got, want) {
			t.Fatal("forbidden ordinary reference must be detected")
		}
	})
	t.Run("other-test-reference-fixture", func(t *testing.T) {
		files := maps.Clone(fixture)
		const name = "another_plan9_test.go"
		files[name] = parse(t, name, "//go:build plan9\n\npackage trust; func forbiddenTest() { decodeHandoffV2() }")
		want := []handoffV2SourceViolation{{name, "other-test-reference"}}
		if got := handoffV2ScanSources(files); !reflect.DeepEqual(got, want) {
			t.Fatal("forbidden reference from another test must be detected")
		}
	})
	t.Run("authorized-bridge-fixture", func(t *testing.T) {
		files := maps.Clone(fixture)
		const name = "handoff_bridge.go"
		files[name] = parse(t, name, "package trust; func allowedBridge() { decodeHandoffV2() }")
		var want []handoffV2SourceViolation
		if got := handoffV2ScanSources(files); !reflect.DeepEqual(got, want) {
			t.Fatal("the bridge's reference must be authorized")
		}
	})
	t.Run("near-name-fixture", func(t *testing.T) {
		files := maps.Clone(fixture)
		const name = "handoff_bridge_extra.go"
		files[name] = parse(t, name, "package trust; func forbidden() { decodeHandoffV2() }")
		want := []handoffV2SourceViolation{{name, "ordinary-reference"}}
		if got := handoffV2ScanSources(files); !reflect.DeepEqual(got, want) {
			t.Fatal("a name that only resembles the bridge's must be refused")
		}
	})
	for name, tc := range map[string]struct{ code, kind string }{
		"export":        {"func Exported() {}", "export-or-init"},
		"init":          {"func init() {}", "export-or-init"},
		"mutable-state": {"var global = 1", "global-variable"},
		"io-import":     {`import "os"`, "import"},
		"io-call":       {"func read() { readPrivateJSON() }", "call"},
		"legacy-reader": {"func read() { decodePrivateJSON() }", "call"},
	} {
		t.Run(name, func(t *testing.T) {
			files := maps.Clone(fixture)
			const codec = "handoff_v2.go"
			files[codec] = parse(t, codec, "package trust; "+tc.code)
			want := []handoffV2SourceViolation{{codec, tc.kind}}
			if got := handoffV2ScanSources(files); !reflect.DeepEqual(got, want) {
				t.Fatal("forbidden codec declaration or call must be detected")
			}
		})
	}
}
