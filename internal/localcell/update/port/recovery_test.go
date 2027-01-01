package port

import "testing"

func TestPortRecoveryDeclarations(t *testing.T) {
	assertPortDeclarations(t, "recovery.go", []string{
		`"context"`, `"time"`, `"github.com/witwave-ai/witself/internal/localcell/update"`,
	}, map[string][]string{
		"Fence": {"struct", "Generation int", "OperationID string", "Since time.Time"},
		"Prefix": {"struct", "InstallationID string", "Owner update.OwnerEvidence",
			"Absent bool", "Competing bool", "CleanupOnly bool", "TornOpener bool", "TornTail bool", "UpdateComplete bool",
			"Operation string", "Step string", "UpdateID string", "ClosureID string", "ClosureLine string", "Tail string",
			"CompleteBytes int64", "Length int64", "Padding int64", "Digest [32]byte", "Lines []string", "Fence *Fence"},
		"Versions": {"struct", "PostgreSQL string", "Server string", "Worker string"},
		"Recovery": {"struct", "ReadPrefix func(context.Context) (Prefix, error)",
			"Normalize func(context.Context, Subject) (Opening, error)",
			"ReadPhysical func(context.Context, Subject, update.NextSelection, Shortage) (Physical, error)",
			"Settle func(context.Context, Subject, update.NextFacts) (Settlement, error)",
			"Forward func(context.Context, Subject, update.NextFacts, Shortage, func(Switch) (update.HandoffSelection, error)) (Forwarded, error)",
			"ReadTargetVersions func(context.Context) (Versions, error)", "UseTarget func(context.Context, Target) error",
			"DecideAbort func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error",
			"BackOut func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error",
			"DisposeAbortReserve func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error",
			"ReadSwitch func(context.Context, Subject) (Switch, error)"},
	})
}
