//go:build linux || darwin

package trust

import (
	"bytes"
	"path/filepath"
	"slices"
	"testing"
)

func TestHandoffWriterBytesSteps(t *testing.T) {
	root := filepath.Join(installationParent(t), "cell")
	createTestInstallation(t, root)
	payload := filepath.Join(root, "payload")
	// The space after the first colon: marshaling a value cannot produce it.
	data := []byte(`{"version": 1,"revision":1,"generations":{}}`)
	var steps []string
	err := withWriterSession(t.Context(), root, func(s *writerSession) error {
		s.observe = func(step string) { steps = append(steps, step) }
		return s.writeRecordBytes(t.Context(), payload, "handoff.json", data)
	})
	if err != nil {
		t.Fatal("exact-bytes write of handoff.json: the session refused it")
	}
	if !slices.Equal(steps, []string{"temporary handoff.json", "rename handoff.json", "published handoff.json"}) {
		t.Fatal("exact-bytes write of handoff.json: the observed steps differ from those of a marshaled write")
	}
	var got []byte
	if withPrivateRecordBytes(payload, "handoff.json", func(b []byte) error {
		got = bytes.Clone(b)
		return nil
	}) != nil {
		t.Fatal("exact-bytes write of handoff.json: the record could not be read back")
	}
	if !bytes.Equal(got, data) {
		t.Fatal("exact-bytes write of handoff.json: the record does not hold the exact bytes")
	}
}
