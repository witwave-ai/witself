package trust

import (
	"context"
	"os"
	"sync"
	"sync/atomic"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// WithUpdateHost reads the complete trust records of a starting installation.
// The caller retains its existing host lock and operation pair through return.
// The callback receives detached evidence, a scoped journal check, and a step
// to settle an observed record. Settlement leaves the image choice to the caller.
func WithUpdateHost(ctx context.Context, host *lockfile.Guard, pair UpdateOperationPair, root, expectedID string, work func(UpdateObservation, func(HandoffJournal) error, func(UpdatePublicationRecord) UpdatePublicationEvidence) error) error {
	return withUpdateHost(ctx, host, pair, root, expectedID, work, updateSettlementProbe{})
}

func withUpdateHost(ctx context.Context, host *lockfile.Guard, pair UpdateOperationPair, root, expectedID string, work func(UpdateObservation, func(HandoffJournal) error, func(UpdatePublicationRecord) UpdatePublicationEvidence) error, probe updateSettlementProbe) (result error) {
	if host == nil || missingUpdateOperationPair(pair) || expectedID == "" || work == nil {
		return ReasonInstallationInvalid
	}
	view, err := openInstallationView(root, os.Lstat)
	if err != nil {
		return err
	}
	defer func() { _ = view.release() }()
	location := InstallationFenceLocations(root)[sessionFenceCount-1]
	check := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ReasonStateIO
		}
		if err := revalidateUpdateOperationPair(ctx, pair, root); err != nil {
			return err
		}
		if view.id != expectedID || !view.matches() || !installationStructureWith(root, view.lstat, installationFile) {
			return ReasonInstallationInvalid
		}
		if host.RevalidateAt(ctx, location.Dir, location.Name) != nil {
			return ReasonInstallationInvalid
		}
		return nil
	}
	observation, err := readUpdateTrust(ctx, view, check)
	if err != nil {
		return err
	}

	var mu sync.Mutex
	var closed atomic.Bool
	var failed error
	use := func(step func() error) error {
		mu.Lock()
		defer mu.Unlock()
		if closed.Load() {
			return ReasonInstallationInvalid
		}
		if failed == nil {
			failed = step()
		}
		return failed
	}
	revalidate := func(expected HandoffJournal) error {
		return use(func() error { return revalidateUpdateJournal(ctx, root, expected, check) })
	}
	expectedNames := observation
	observation.observeNames = func(source, target string, member update.HostMember) (entry, binding update.NextVersion, err error) {
		err = use(func() error {
			entry, binding, err = readUpdateNames(ctx, view, expectedNames, source, target, member, check)
			return err
		})
		return entry, binding, err
	}
	probe.update = true
	probe.checkHolds = func() error {
		if pair.PublicationUnproved() {
			return ReasonStateInvalid
		}
		if failed == nil {
			failed = check(ctx)
		}
		return failed
	}
	settle := func(record UpdatePublicationRecord) (evidence UpdatePublicationEvidence) {
		evidence.Record = record
		evidence.FirstError = use(func() error {
			if pair.PublicationAttempted() {
				return ReasonStateInvalid
			}
			observed := observation.trustRecord
			if record == UpdatePublicationHandoff {
				observed = observation.handoffRecord
			}
			return settleObservedUpdateRecord(view, observed, probe, &evidence)
		})
		return evidence
	}

	defer func() {
		closed.Store(true)
		mu.Lock()
		defer mu.Unlock()
		if failed == nil {
			failed = check(context.WithoutCancel(ctx))
		}
		if result == nil {
			result = failed
		}
	}()
	observation.switchSeal = &updateObservationSeal{issuer: new(byte)}
	observation.settleHandoff = func() UpdateHandoffSettlement {
		return sealUpdateHandoff(observation, view.root, settle(UpdatePublicationHandoff), use, probe.checkHolds)
	}
	return work(observation, revalidate, settle)
}
