package lockfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// InstallationRecordMaxBytes bounds installation marker reads and writes.
const InstallationRecordMaxBytes = 65536

var errInstallationRecord = errors.New("installation record refused")

// installationRecordFormat is the one number this program writes and reads.
// Builds before it know only 1. Their commands that open this record refuse
// every other number before they change anything.
//
// Before the first public component set, raise it once more if a release reads
// this number and removes without the mark of a begun removal or without the
// look for an installation inside this one. After that set it is frozen: a new
// number is read by one release before another release writes it, and nothing
// rewrites the record of an installation.
const installationRecordFormat = 2

type installationRecord struct {
	Format         int    `json:"format"`
	Root           string `json:"root"`
	UID            string `json:"uid"`
	InstallationID string `json:"installation_id"`
}

// DecodeInstallationRecord returns the recorded ID for the supplied root and owner.
// The caller is responsible for establishing the physical root and its ownership.
func DecodeInstallationRecord(raw []byte, expectedRoot, expectedUID string) (string, error) {
	if len(raw) > InstallationRecordMaxBytes || !utf8.Valid(raw) || !validInstallationRecordSurrogates(raw) {
		return "", errInstallationRecord
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return "", errInstallationRecord
	}
	fields := make(map[string]string, 4)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return "", errInstallationRecord
		}
		name, ok := key.(string)
		if _, seen := fields[name]; !ok || seen {
			return "", errInstallationRecord
		}
		value, err := decoder.Token()
		if err != nil {
			return "", errInstallationRecord
		}
		switch name {
		case "format":
			if value != json.Number(strconv.Itoa(installationRecordFormat)) {
				return "", errInstallationRecord
			}
			fields[name] = ""
		case "root", "uid", "installation_id":
			str, ok := value.(string)
			if !ok {
				return "", errInstallationRecord
			}
			fields[name] = str
		default:
			return "", errInstallationRecord
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') || len(fields) != 4 {
		return "", errInstallationRecord
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", errInstallationRecord
	}
	root, uid, id := fields["root"], fields["uid"], fields["installation_id"]
	if root != expectedRoot || uid != expectedUID || !validInstallationRecordIdentity(root, uid, id) {
		return "", errInstallationRecord
	}
	return id, nil
}

// EncodeInstallationRecord encodes a validated physical root, owner and installation ID.
func EncodeInstallationRecord(root, uid, id string) ([]byte, error) {
	if !validInstallationRecordIdentity(root, uid, id) {
		return nil, errInstallationRecord
	}
	raw, err := json.Marshal(installationRecord{Format: installationRecordFormat, Root: root, UID: uid, InstallationID: id})
	if err != nil || len(raw) > InstallationRecordMaxBytes {
		return nil, errInstallationRecord
	}
	return raw, nil
}

func validInstallationRecordIdentity(root, uid, id string) bool {
	return utf8.ValidString(root) && strings.IndexByte(root, 0) == -1 &&
		filepath.IsAbs(root) && filepath.Clean(root) == root && filepath.Dir(root) != root &&
		validInstallationRecordUID(uid) && validInstallationRecordID(id)
}

func validInstallationRecordUID(uid string) bool {
	if len(uid) == 0 || uid[0] == '0' {
		return false
	}
	for i := range len(uid) {
		if uid[i] < '0' || uid[i] > '9' {
			return false
		}
	}
	return true
}

func validInstallationRecordID(id string) bool {
	if len(id) < 1 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		b := id[i]
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '_' || b == '-' {
			continue
		}
		return false
	}
	return true
}

// Reject unpaired UTF-16 escapes before encoding/json can replace them with U+FFFD.
func validInstallationRecordSurrogates(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if i == len(raw) {
			return false
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return false
		}
		code, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil || code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		i += 4
		if code >= 0xd800 && code <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}
