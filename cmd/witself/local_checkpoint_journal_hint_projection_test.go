package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

func TestLocalCheckpointJournalHintProjection(t *testing.T) {
	for _, name := range []string{"busy", "unowned", "unsafe-id", "duplicate", "read-error"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			listing := lcaListed()
			listing.CheckpointJournalRepairSuggested = true
			cell := &lcaCell{t: t, reads: []localcell.Inspection{listing}}
			class := ""
			switch name {
			case "busy", "unowned":
				cell.reads[0].CheckpointListing = name
			case "unsafe-id":
				listing.Manifest.InstallationID = "unsafe!"
				class = "local_checkpoint_metadata_unsupported"
			case "duplicate":
				cell.reads[0].Checkpoints = []localcell.CheckpointSummary{lcaSummary(lcID, true), lcaSummary(lcID, false)}
				class = "local_checkpoint_operation_failed"
			case "read-error":
				cell.failRead, cell.readErr = 1, lcaError{}
				class = "local_checkpoint_operation_failed"
			}
			cb := localCheckpointCallbacksFor(localCheckpointColdV1, func(localCheckpointMode, localCheckpointRequest) (localCheckpointCell, error) { return cell, nil })
			o, f := cb.read(ctx, localCheckpointRequest{})
			if (name == "duplicate" || name == "read-error") && !reflect.DeepEqual(o, localCheckpointObservation{}) {
				t.Fatal("adapter retained a failed checkpoint observation")
			}
			if o.repairSuggested {
				t.Fatal("inspect exposed a hint from a rejected observation")
			}
			// A callback that supplies a true bit despite rejection must still fail closed.
			o.repairSuggested = true
			cb.read = func(context.Context, localCheckpointRequest) (localCheckpointObservation, localCheckpointFailure) {
				return o, f
			}
			if localCheckpointRead(ctx, localCheckpointRequest{}, cb).repairSuggested {
				t.Fatal("inspect exposed a hint from a rejected observation")
			}
			fields := `"after":{"status":"` + name + `"}`
			if class != "" {
				diag := `"failure":{"class":"` + class + `","cleanup_incomplete":false}`
				fields = diag + `,"after":{"status":"unavailable",` + diag + `}`
			}
			var out, stderr bytes.Buffer
			if localCheckpointCommand(ctx, lcArgs("inspect"), cb, &out, &stderr) != 1 {
				t.Fatal("checkpoint exit status changed")
			}
			if stderr.Len() != 0 {
				t.Fatal("checkpoint stderr changed")
			}
			if out.String() != `{"operation":"inspect","outcome":"refused",`+fields+`,"verification":"not_performed","notice":"`+lcNotice+"\"}\n" {
				t.Fatal("a nonhinted receipt changed bytes")
			}
		})
	}
}

func lcHintDocument(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile(commandSurfaceDoc)
	if err != nil {
		t.Fatal("cannot read the documented invocation")
	}
	return strings.ReplaceAll(string(doc), "\r\n", "\n")
}

func TestLocalCheckpointJournalHintDocument(t *testing.T) {
	listing := lcaListed()
	listing.CheckpointJournalRepairSuggested = true
	r := (&lcaCell{reads: []localcell.Inspection{listing}}).run(t, lcArgs("inspect"), 0, "read")
	_, section, _ := strings.Cut(lcHintDocument(t), "\n### Settling a torn checkpoint journal\n\n```text\n")
	command, _, _ := strings.Cut(section, "\n```\n")
	command, ok := strings.CutSuffix(command, " [--timeout=DURATION]")
	if !ok || command != r.NextCommand {
		t.Fatal("hint command diverged from the released invocation")
	}
}

func TestLocalCheckpointJournalHintKeySpellings(t *testing.T) {
	for _, key := range []string{"Next_Action", "next_COMMAND"} {
		if lcaUniqueKeys(json.NewDecoder(strings.NewReader(`{"` + key + `":"value"}`))) {
			t.Fatal("strict receipt decoder admitted a case-folded hint key")
		}
	}
}
