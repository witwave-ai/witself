package lockfile

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallationRecordCodec(t *testing.T) {
	root := "/synthetic/localcell"
	if runtime.GOOS == "windows" {
		root = `C:\synthetic\localcell`
	}
	const (
		uid     = "1234"
		id      = "Lc_0-Z9"
		refused = "installation record refused"
		limit   = 65536
	)
	quote := func(t *testing.T, value string) string {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal("could not construct synthetic JSON string")
		}
		return string(raw)
	}
	wire := func(format, root, uid, id string) []byte {
		return []byte(`{"format":` + format + `,"root":` + root + `,"uid":` + uid + `,"installation_id":` + id + `}`)
	}
	rootJSON, uidJSON, idJSON := quote(t, root), quote(t, uid), quote(t, id)
	base := string(wire("2", rootJSON, uidJSON, idJSON))
	checkRead := func(t *testing.T, raw []byte, root, uid, want, row string) {
		t.Helper()
		got, err := DecodeInstallationRecord(raw, root, uid)
		if want == "" {
			if err == nil || err.Error() != refused || got != "" {
				t.Fatalf("read refusal violated the result or diagnostic contract (%s)", row)
			}
		} else if err != nil || got != want {
			t.Fatalf("successful read violated the result contract (%s)", row)
		}
	}
	checkWrite := func(t *testing.T, root, uid, id, row string) {
		t.Helper()
		raw, err := EncodeInstallationRecord(root, uid, id)
		if err == nil || err.Error() != refused || raw != nil {
			t.Fatalf("write refusal violated the result or diagnostic contract (%s)", row)
		}
	}
	checkIdentityRefusal := func(t *testing.T, root, uid, id, row string) {
		t.Helper()
		checkRead(t, wire("2", quote(t, root), quote(t, uid), quote(t, id)), root, uid, "", row)
		checkWrite(t, root, uid, id, row)
	}

	t.Run("round_trip", func(t *testing.T) {
		for _, row := range []struct{ label, id string }{
			{"unix allocation shape", "lc_abcdefghijklmnop"},
			{"windows allocation shape", "lcqrstuvwxyz234567"},
		} {
			raw, err := EncodeInstallationRecord(root, uid, row.id)
			if err != nil || len(raw) == 0 {
				t.Fatalf("could not encode allocation shape (%s)", row.label)
			}
			checkRead(t, raw, root, uid, row.id, row.label)
		}
	})
	t.Run("field_order", func(t *testing.T) {
		// Escaped keys and escaped ASCII in an ID decode to their exact string values.
		raw := []byte(`{ "installation\u005fid":"L\u0063_0-Z9", "uid":` + uidJSON + `, "root":` + rootJSON + `, "\u0066ormat":2 }`)
		checkRead(t, raw, root, uid, id, "reordered escaped keys")
		checkRead(t, []byte(base), root, uid, id, "independently generated order")
	})
	t.Run("format", func(t *testing.T) {
		for _, row := range []struct{ label, value string }{
			{"zero", "0"}, {"before the first public set", "1"}, {"next", "3"}, {"negative", "-1"},
			{"fraction", "2.0"}, {"exponent", "2e0"}, {"quoted", `"2"`},
			{"null", "null"}, {"boolean", "true"}, {"array", "[2]"}, {"object", `{"value":2}`},
		} {
			checkRead(t, wire(row.value, rootJSON, uidJSON, idJSON), root, uid, "", row.label)
		}
	})
	t.Run("older_programs", func(t *testing.T) {
		// v0.0.346 and v0.0.347 accept a record only when its format is the number 1. This is their rule.
		accepted := func(raw []byte) bool {
			var fields map[string]any
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			return decoder.Decode(&fields) == nil && fields["format"] == json.Number("1")
		}
		before := wire("1", rootJSON, uidJSON, idJSON)
		raw, err := EncodeInstallationRecord(root, uid, id)
		if err != nil || string(raw) != base {
			t.Fatal("the written record differs from the fixed example")
		}
		if !accepted(before) || accepted(raw) {
			t.Fatal("an older program can open an installation of this one")
		}
		checkRead(t, before, root, uid, "", "record of a build before the first public set")
	})
	t.Run("shape", func(t *testing.T) {
		for _, row := range []struct{ label, raw string }{
			{"empty input", ""}, {"whitespace only", " \r\n"}, {"null input", "null"},
			{"scalar input", idJSON}, {"array input", "[" + base + "]"}, {"empty object", "{}"},
			{"missing format", `{"root":` + rootJSON + `,"uid":` + uidJSON + `,"installation_id":` + idJSON + `}`},
			{"missing root", `{"format":2,"uid":` + uidJSON + `,"installation_id":` + idJSON + `}`},
			{"missing uid", `{"format":2,"root":` + rootJSON + `,"installation_id":` + idJSON + `}`},
			{"missing id", `{"format":2,"root":` + rootJSON + `,"uid":` + uidJSON + `}`},
			{"unknown replacement", strings.Replace(base, `"root":`, `"other":`, 1)},
			{"extra field", base[:len(base)-1] + `,"other":"value"}`},
			{"missing close", base[:len(base)-1]}, {"extra comma", base[:len(base)-1] + ",}"},
			{"missing colon", strings.Replace(base, `"root":`, `"root" `, 1)},
			{"malformed number", string(wire("02", rootJSON, uidJSON, idJSON))},
			{"malformed escape", string(wire("2", rootJSON, uidJSON, `"bad\q"`))},
			{"root null", string(wire("2", "null", uidJSON, idJSON))},
			{"root array", string(wire("2", "[]", uidJSON, idJSON))},
			{"uid null", string(wire("2", rootJSON, "null", idJSON))},
			{"uid number", string(wire("2", rootJSON, "1234", idJSON))},
			{"id null", string(wire("2", rootJSON, uidJSON, "null"))},
			{"id object", string(wire("2", rootJSON, uidJSON, `{"value":"a"}`))},
		} {
			checkRead(t, []byte(row.raw), root, uid, "", row.label)
		}
		prefix := rootJSON[:len(rootJSON)-1]
		for _, row := range []struct{ label, ending string }{
			{"invalid UTF-8", "\xff"},
			{"unpaired high surrogate", `\uD800`},
			{"unpaired low surrogate", `\uDC00`},
		} {
			checkRead(t, wire("2", prefix+row.ending+`"`, uidJSON, idJSON), root+"\uFFFD", uid, "", row.label)
		}
		checkRead(t, wire("2", prefix+`\uD83D\uDE00"`, uidJSON, idJSON), root+"\U0001F600", uid, id, "paired surrogates")
		checkRead(t, wire("2", prefix+`\uFFFD"`, uidJSON, idJSON), root+"\uFFFD", uid, id, "explicit replacement character")
	})
	t.Run("duplicate", func(t *testing.T) {
		for _, row := range []struct{ label, key, escaped, value string }{
			{"format", "format", `\u0066ormat`, "2"},
			{"root", "root", `r\u006fot`, rootJSON},
			{"uid", "uid", `u\u0069d`, uidJSON},
			{"id", "installation_id", `installation\u005fid`, idJSON},
		} {
			checkRead(t, []byte(base[:len(base)-1]+`,"`+row.key+`":`+row.value+`}`), root, uid, "", row.label+" repeated")
			checkRead(t, []byte(base[:len(base)-1]+`,"`+row.escaped+`":`+row.value+`}`), root, uid, "", row.label+" escaped repeat")
		}
	})
	t.Run("key_case", func(t *testing.T) {
		for _, row := range []struct{ label, key, alias, value string }{
			{"format", "format", "Format", "2"},
			{"root", "root", "ROOT", rootJSON},
			{"uid", "uid", "UID", uidJSON},
			{"id", "installation_id", "Installation_ID", idJSON},
		} {
			folded := strings.Replace(base, `"`+row.key+`":`, `"`+row.alias+`":`, 1)
			checkRead(t, []byte(folded), root, uid, "", row.label+" folded replacement")
			checkRead(t, []byte(base[:len(base)-1]+`,"`+row.alias+`":`+row.value+`}`), root, uid, "", row.label+" folded extra key")
		}
	})
	t.Run("trailing", func(t *testing.T) {
		checkRead(t, []byte(" \t"+base+"\n\r "), root, uid, id, "JSON whitespace")
		for _, row := range []struct{ label, suffix string }{
			{"second object", " " + base}, {"second null", "\nnull"},
			{"second number", " 1"}, {"junk", " ?"}, {"comma", ","}, {"non-JSON whitespace", "\u00a0"},
		} {
			checkRead(t, []byte(base+row.suffix), root, uid, "", row.label)
		}
	})
	t.Run("root", func(t *testing.T) {
		sep := string(filepath.Separator)
		for _, row := range []struct{ label, path string }{
			{"empty root", ""}, {"relative root", "synthetic" + sep + "localcell"},
			{"filesystem root", filepath.VolumeName(root) + sep}, {"trailing separator", root + sep},
			{"dot segment", root + sep + "." + sep + "child"},
			{"parent segment", root + sep + "child" + sep + ".."},
			{"repeated separator", root + sep + sep + "child"},
			{"embedded NUL", root + "\x00"}, {"invalid UTF-8 input", root + "\xff"},
		} {
			checkIdentityRefusal(t, row.path, uid, id, row.label)
		}
		checkRead(t, []byte(base), root+"-different", uid, "", "different canonical root")
		checkRead(t, []byte(base), strings.ToUpper(root), uid, "", "case difference")
		checkRead(t, []byte(base), root+sep, uid, "", "unclean expected root")
		checkRead(t, wire("2", quote(t, root+sep), uidJSON, idJSON), root, uid, "", "unclean recorded root")
	})
	t.Run("uid", func(t *testing.T) {
		for _, row := range []struct{ label, uid string }{
			{"empty uid", ""}, {"root uid", "0"}, {"leading zero", "01"},
			{"plus sign", "+1"}, {"minus sign", "-1"}, {"fraction", "1.0"},
			{"leading whitespace", " 1"}, {"trailing whitespace", "1 "},
			{"non-ASCII digit", "\u0661"}, {"embedded NUL", "1\x00"},
		} {
			checkIdentityRefusal(t, root, row.uid, id, row.label)
		}
		checkRead(t, []byte(base), root, "1235", "", "different canonical uid")
		checkRead(t, []byte(base), root, "0"+uid, "", "noncanonical expected uid")
	})
	t.Run("id", func(t *testing.T) {
		for _, row := range []struct{ label, id string }{
			{"empty id", ""}, {"overlong id", strings.Repeat("a", 65)},
			{"period", "a.b"}, {"trailing space", "a "}, {"leading space", " a"},
			{"slash", "a/b"}, {"backslash", `a\b`}, {"embedded NUL", "a\x00"},
			{"non-ASCII letter", "\u00e9"}, {"invalid UTF-8 input", "\xff"},
		} {
			checkIdentityRefusal(t, root, uid, row.id, row.label)
		}
		for _, row := range []struct{ label, id string }{
			{"one byte", "_"}, {"sixty-four bytes", strings.Repeat("Aa0-", 16)},
		} {
			checkRead(t, wire("2", rootJSON, uidJSON, quote(t, row.id)), root, uid, row.id, row.label)
			raw, err := EncodeInstallationRecord(root, uid, row.id)
			if err != nil {
				t.Fatalf("could not encode boundary ID (%s)", row.label)
			}
			checkRead(t, raw, root, uid, row.id, row.label)
		}
	})
	t.Run("read_bound", func(t *testing.T) {
		atLimit := []byte("\n" + base + strings.Repeat(" ", limit-len(base)-1))
		overLimit := append([]byte("\t"), atLimit...)
		if len(atLimit) != 65536 || len(overLimit) != 65537 {
			t.Fatal("synthetic read bounds have the wrong byte counts")
		}
		checkRead(t, atLimit, root, uid, id, "inclusive padded read limit")
		checkRead(t, overLimit, root, uid, "", "oversized padded read")

		stem := rootJSON[:len(rootJSON)-1]
		padding := strings.Repeat("a", limit-len(base))
		longRoot := wire("2", stem+padding+`"`, uidJSON, idJSON)
		longerRoot := wire("2", stem+padding+`a"`, uidJSON, idJSON)
		if len(longRoot) != 65536 || len(longerRoot) != 65537 {
			t.Fatal("synthetic root read bounds have the wrong byte counts")
		}
		checkRead(t, longRoot, root+padding, uid, id, "inclusive root read limit")
		checkRead(t, longerRoot, root+padding+"a", uid, "", "oversized root read")
	})
	t.Run("write_bound", func(t *testing.T) {
		const escape = `\u0026`
		padding := strings.Repeat("a", limit-len(base)-len(escape))
		stem := rootJSON[:len(rootJSON)-1] + padding
		atLimitRoot, overLimitRoot := root+padding+"&", root+padding+"a&"
		atLimit := wire("2", stem+escape+`"`, uidJSON, idJSON)
		overLimit := wire("2", stem+"a"+escape+`"`, uidJSON, idJSON)
		if len(atLimit) != 65536 || len(overLimit) != 65537 || len(overLimitRoot) >= limit {
			t.Fatal("synthetic encoded root write bounds have the wrong byte counts")
		}
		raw, err := EncodeInstallationRecord(atLimitRoot, uid, id)
		if err != nil || len(raw) != len(atLimit) {
			t.Fatal("inclusive write limit violated the byte count or result contract")
		}
		checkRead(t, raw, atLimitRoot, uid, id, "inclusive write limit")
		checkWrite(t, overLimitRoot, uid, id, "oversized escaped write")
	})
}
