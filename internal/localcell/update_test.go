//go:build linux

package localcell

import (
	"os"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

func TestUpdateTxnWrittenHealthProof(t *testing.T) {
	const healthRevision = updateTxnEventLimit - 2
	writer, updateTxnTestHealthProof := newUpdateProgressHealthFixture(t, healthRevision)
	for _, event := range writer.events[:healthRevision] {
		updateHoldCheck(t, writer.append(t, event, progressTestLine(event)))
	}
	seen, err := writer.observe(t)
	updateHoldCheck(t, err)
	proof := seen.progress.entries[healthRevision-1].proof
	envelope, err := os.ReadFile(writer.path("proof", healthRevision))
	updateHoldCheck(t, err)
	if proof != update.Digest(envelope) || proof != updateTxnTestHealthProof {
		t.Fatal("written health proof differs from the event and the portable fixture")
	}

	input := updateTxnFixture(healthRevision)
	input.progress.entries[healthRevision-1].proof = proof
	updateTxnObserve(&input, updateTxnRowActivated)
	updateTxnWant(t, updateTxnEvaluateContinuous(input), updateTxnRollForward, updateHealthVerified, updateTxnCommitObserved)
}
