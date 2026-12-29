package trust

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	installerBase64Run    = regexp.MustCompile(`[A-Za-z0-9+/]{60,}={0,2}`)
	errInstallerRootCount = errors.New("expected exactly one installer root line")
)

func readInstallerRoot(source []byte) ([]byte, error) {
	matches := installerBase64Run.FindAll(source, -1)
	if len(matches) != 1 {
		return nil, errInstallerRootCount
	}
	return base64.StdEncoding.Strict().DecodeString(string(matches[0]))
}

func TestInstallerRoots(t *testing.T) {
	t.Parallel()
	block, _ := pem.Decode([]byte(embeddedProductionRoot))
	if block == nil {
		t.Fatal("embedded production root could not be decoded")
	}
	canonical := base64.StdEncoding.EncodeToString(block.Bytes)
	rehearsal := rehearsalKeyIDs()
	for _, file := range []struct{ path, holder, before, after string }{
		{"install.sh", "ws_cs_production_root", "\nws_cs_production_root() {\n  printf '%s\\n' '", "'\n}\n"},
		{"install.ps1", "Get-WSProductionRootSpki", "\nfunction Get-WSProductionRootSpki {\n    return '", "'\n}\n"},
		{"packaging/homebrew/component_set_verifier.rb", "PRODUCTION_ROOT_SPKI", "\n    PRODUCTION_ROOT_SPKI = '", "'.freeze\n"},
	} {
		t.Run(filepath.Base(file.path), func(t *testing.T) {
			source, err := os.ReadFile(filepath.Join("..", "..", "..", file.path))
			if err != nil {
				t.Fatal("installer root source could not be read")
			}
			der, err := readInstallerRoot(source)
			if errors.Is(err, errInstallerRootCount) {
				t.Fatal("expected exactly one installer root line")
			}
			if err != nil {
				t.Fatal("installer root line is not strict base64")
			}
			digest := sha256.Sum256(der)
			if !bytes.Equal(der, block.Bytes) || hex.EncodeToString(digest[:]) != productionRootKeyID ||
				string(installerBase64Run.Find(source)) != canonical {
				t.Fatal("installer root differs from the production root")
			}
			if slices.Contains(rehearsal[:], digest) {
				t.Fatal("installer root is a rehearsal key")
			}
			if !bytes.Contains(bytes.ReplaceAll(source, []byte("\r\n"), []byte("\n")), []byte(file.before+canonical+file.after)) {
				t.Fatal("installer root is not the whole value of its holder")
			}
			uses := 0
			for line := range bytes.SplitSeq(source, []byte("\n")) {
				if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("#")) {
					uses += bytes.Count(line, []byte(file.holder))
				}
			}
			if uses != 2 {
				t.Fatal("installer root holder must occur exactly twice outside comments")
			}
		})
	}
}

func TestInstallerRootReader(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte("A"), 423)
	line := base64.StdEncoding.EncodeToString(key)
	changed := "B" + line[1:]
	secondKey := strings.Repeat(strings.Repeat("B", 64)+"\n", 8) + strings.Repeat("B", 52)
	for _, test := range []struct{ name, source string }{
		{"missing", "no key"},
		{"identical pair", line + "\n" + line},
		{"different pair", line + "\n" + changed},
		{"invalid base64 padding bits", strings.Repeat("A", 61) + "B=="},
		{"split line", line[:282] + "\n" + line[282:]},
		{"second PEM key", line + "\n-----BEGIN PUBLIC KEY-----\n" + secondKey + "\n-----END PUBLIC KEY-----\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := readInstallerRoot([]byte(test.source)); err == nil {
				t.Fatal("installer root reader accepted malformed input")
			}
		})
	}
	for _, ending := range []struct{ name, text string }{{"LF", "\n"}, {"CRLF", "\r\n"}} {
		t.Run(ending.name, func(t *testing.T) {
			der, err := readInstallerRoot([]byte(line + ending.text))
			if err != nil || !bytes.Equal(der, key) {
				t.Fatal("installer root reader refused the correct line")
			}
		})
	}
	der, err := readInstallerRoot([]byte(changed))
	if err != nil || bytes.Equal(der, key) {
		t.Fatal("installer root reader did not preserve a one-character change")
	}
}

func TestInstallerRootCaller(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "install.ps1"))
	if err != nil {
		t.Fatal("PowerShell installer source could not be read")
	}
	const call = "Get-WSVerifiedComponentSet $env:WS_COMPONENT_SET_DIR $env:WS_TRUST_ROOT_PEM_FILE $expectedTag"
	calls := 0
	for line := range bytes.SplitSeq(source, []byte("\n")) {
		if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("#")) {
			calls += bytes.Count(line, []byte("Get-WSVerifiedComponentSet $"))
		}
	}
	if calls != 1 || bytes.Count(source, []byte(call)) != 1 {
		t.Fatal("PowerShell set mode must pass the caller's root override")
	}
}
