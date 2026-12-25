// Package servicebinding holds the form of the record that names the generation
// of an installation's service. The record selects nothing: the journal alone
// says which generation is activated.
//
// The package works on bytes: it opens no file, takes no path and knows no root.
// Nothing in it runs when a program starts, so it has no package-level variable,
// and a refusal is a boolean, not an error value.
package servicebinding

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// FileName is the record's name in the installation's service folder.
const FileName = "binding.json"

// MaxBytes bounds the record's bytes.
const MaxBytes = 4096

// Record names one generation by its name and by its own activation revision.
// Revision is the record's own and says nothing about the generation. It is
// written as record_revision, because binding_revision already means the service
// descriptor's revision in other records.
type Record struct {
	Generation         string
	ActivationRevision uint64
	Revision           uint64
}

// Encode returns the record's one form in bytes. It refuses what Decode refuses.
func Encode(record Record) ([]byte, bool) {
	if !ValidGeneration(record.Generation) || record.ActivationRevision == 0 || record.Revision == 0 {
		return nil, false
	}
	return fmt.Appendf(nil, `{"version":1,"generation":"%s","activation_revision":%d,"record_revision":%d}`,
		record.Generation, record.ActivationRevision, record.Revision), true
}

// Decode accepts one JSON object with exactly the four members, in any order,
// and white space around it.
//
// Invalid UTF-8 and lone surrogates need no check of their own. The decoder puts
// a replacement character in their place, which neither a member's name nor a
// generation's name can hold.
func Decode(raw []byte) (Record, bool) {
	if len(raw) > MaxBytes {
		return Record{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return Record{}, false
	}
	var record Record
	seen := make(map[string]bool, 4)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return Record{}, false
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return Record{}, false
		}
		seen[name] = true
		value, err := decoder.Token()
		if err != nil {
			return Record{}, false
		}
		switch name {
		case "version":
			ok = value == json.Number("1")
		case "generation":
			record.Generation, _ = value.(string)
			ok = ValidGeneration(record.Generation)
		case "activation_revision":
			record.ActivationRevision, ok = revision(value)
		case "record_revision":
			record.Revision, ok = revision(value)
		default:
			ok = false
		}
		if !ok {
			return Record{}, false
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') || len(seen) != 4 {
		return Record{}, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Record{}, false
	}
	return record, true
}

// revision accepts a plain decimal integer from 1 to the greatest value.
func revision(value json.Token) (uint64, bool) {
	number, _ := value.(json.Number)
	n, err := strconv.ParseUint(number.String(), 10, 64)
	return n, err == nil && n != 0
}

// ValidGeneration reports whether the name has the form of a generation's name:
// stable, a sequence of 1 to 20 digits that does not begin with zero, and 16
// lower-case hexadecimal digits, each part after a hyphen. The packages that
// read the journal and map a generation's members hold the same form as a
// pattern of their own.
func ValidGeneration(name string) bool {
	rest, stable := strings.CutPrefix(name, "stable-")
	sequence, digest, _ := strings.Cut(rest, "-")
	return stable && len(sequence) >= 1 && len(sequence) <= 20 && sequence[0] != '0' && strings.Trim(sequence, "0123456789") == "" &&
		len(digest) == 16 && strings.Trim(digest, "0123456789abcdef") == ""
}
