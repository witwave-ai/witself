package localcell

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func TestInstallationRecordIDEquivalence(t *testing.T) {
	root := "/synthetic/localcell"
	if runtime.GOOS == "windows" {
		root = `C:\synthetic\localcell`
	}
	const uid = "1234"
	decode := func(t *testing.T, original string) (string, error) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"format":          1,
			"root":            root,
			"uid":             uid,
			"installation_id": original,
		})
		if err != nil {
			t.Fatal("could not encode synthetic installation record")
		}
		return lockfile.DecodeInstallationRecord(raw, root, uid)
	}
	checkResult := func(t *testing.T, original, decoded string, accepted bool) {
		t.Helper()
		if accepted && decoded != original {
			t.Fatal("accepted installation ID changed bytes")
		}
		if !accepted && decoded != "" {
			t.Fatal("refusal returned an installation ID")
		}
	}

	t.Run("lengths", func(t *testing.T) {
		rows := 0
		for _, length := range []int{0, 1, 63, 64, 65} {
			original := strings.Repeat("a", length)
			decoded, err := decode(t, original)
			if (err == nil) != drillValidInstallationID(original) {
				t.Fatal("installation ID length acceptance differs from drill")
			}
			checkResult(t, original, decoded, err == nil)
			rows++
		}
		if rows != 5 {
			t.Fatal("unexpected installation ID length row count")
		}
	})
	t.Run("single", func(t *testing.T) {
		rows := 0
		for value := range 256 {
			original := string([]byte{byte(value)})
			decoded, err := decode(t, original)
			if (err == nil) != drillValidInstallationID(original) {
				t.Fatal("single-byte installation ID acceptance differs from drill")
			}
			checkResult(t, original, decoded, err == nil)
			rows++
		}
		if rows != 256 {
			t.Fatal("unexpected single-byte installation ID row count")
		}
	})
	t.Run("suffix", func(t *testing.T) {
		prefix := strings.Repeat("a", 63)
		rows := 0
		for value := range 256 {
			original := prefix + string([]byte{byte(value)})
			decoded, err := decode(t, original)
			if (err == nil) != drillValidInstallationID(original) {
				t.Fatal("installation ID suffix acceptance differs from drill")
			}
			checkResult(t, original, decoded, err == nil)
			rows++
		}
		if rows != 256 {
			t.Fatal("unexpected installation ID suffix row count")
		}
	})
	for _, platform := range []string{"linux", "darwin", "windows"} {
		t.Run(platform, func(t *testing.T) {
			original, err := newLocalCellInstallationID(platform)
			if err != nil {
				t.Fatal("could not allocate a synthetic installation ID")
			}
			decoded, err := decode(t, original)
			if err != nil || !drillValidInstallationID(original) {
				t.Fatal("allocated installation ID refused")
			}
			checkResult(t, original, decoded, true)
		})
	}
}
