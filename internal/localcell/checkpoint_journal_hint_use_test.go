//go:build darwin || linux || windows

package localcell_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
)

func TestLocalCheckpointInspectJournalHintLiveUse(t *testing.T) {
	var raw []byte
	command, _ := releasedCheckpointCommand(t, &raw)
	root, start := localcell.CheckpointHintLiveFixture(t)
	r := command(0, "local", "checkpoint", "inspect", "--root="+root, "--checkpoint-mode=cold-v1")
	if r.NextCommand == "" {
		t.Fatal("inspect omitted the compatible checkpoint tail hint")
	}
	args := strings.Fields(strings.TrimPrefix(r.NextCommand, "witself "))
	for i := range args {
		args[i] = strings.ReplaceAll(args[i], "ABSOLUTE_PATH", root)
	}
	start()
	raw = nil
	command(1, args...)
	const refused = `{"operation":"repair-journal","outcome":"failed","failure":{"class":"local_checkpoint_state_unsupported","cleanup_incomplete":false},"verification":"not_performed","notice":"` + checkpointCommandNotice + `"}` + "\n"
	if !bytes.Equal(raw, []byte(refused)) {
		t.Fatal("repair did not recheck the observed cell")
	}
	data, err := os.ReadFile(filepath.Join(root, "journal", "operations.jsonl"))
	if err != nil {
		t.Fatal("cannot read the journal beside the live server")
	}
	if string(data) != "{" {
		t.Fatal("repair changed bytes beside a live server")
	}
}
