package trust

import (
	"context"
	"path"
	"path/filepath"
	"reflect"
)

// HostStart binds a verified generation to the installation that owns it.
type HostStart struct {
	InstallationID string
	Generation     Generation
	// Revision is the activated row's revision in the handoff journal.
	Revision uint64
	// Predecessor is the pair the activated row replaced, empty at first activation.
	Predecessor HandoffPredecessor
	// Handover is the next program's path. No admission accompanies it.
	Handover string
}

// ObserveHostStart checks the selected executable and installation without
// reconciling records. The caller must hold .service-host.lock throughout.
func ObserveHostStart(ctx context.Context, root, generation, executable string) (HostStart, error) {
	observed, err := observeHostStart(ctx, root, generation, executable)
	return observed.HostStart, err
}

// hostStartObservation holds the executable identity for comparison with a
// later observation.
type hostStartObservation struct {
	HostStart
	identity HostIdentity
}

type hostStartRecords struct {
	channel ChannelReceipt
	handoff HandoffJournal
	state   StateSnapshot
	entry   installationEntryFound
}

// observeHostStart reads without fencing or reconciling. Its caller holds
// .service-host.lock, which every installation session also needs, so no
// writer session can be open during the observation.
func observeHostStart(ctx context.Context, root, generation, executable string) (hostStartObservation, error) {
	return observeHostStartWithIdentity(ctx, root, generation, executable, readHostIdentity)
}

func observeHostStartWithIdentity(ctx context.Context, root, generation, executable string, readIdentity func(string) (HostIdentity, error)) (hostStartObservation, error) {
	return observeHostStartWithReaders(ctx, root, generation, executable, readIdentity, ReadChannelReceipt, nil)
}

// A loaded identity opts into the running observation. Named observers do not
// need the entry, even if they use the result to prepare a service launch.
func observeHostStartWithReaders(ctx context.Context, root, generation, executable string, readIdentity func(string) (HostIdentity, error), readChannel func(string) (ChannelReceipt, error), loaded *HostIdentity) (hostStartObservation, error) {
	var zero hostStartObservation
	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}
	if !channelCleanAbsolute(root) {
		return zero, ReasonChannelReceiptInvalid
	}
	if !validGenerationName(generation) {
		return zero, ReasonGenerationInvalid
	}
	var observed hostStartObservation
	err := readInstallation(root, func(installationID string) error {
		var err error
		observed, err = observeInstalledHost(ctx, root, generation, executable, readIdentity, readChannel, loaded)
		observed.InstallationID = installationID
		return err
	})
	if err != nil {
		return zero, err
	}
	return observed, nil
}

func observeInstalledHost(ctx context.Context, root, generation, executable string, readIdentity func(string) (HostIdentity, error), readChannel func(string) (ChannelReceipt, error), loaded *HostIdentity) (hostStartObservation, error) {
	var zero hostStartObservation
	before, err := readHostStartRecords(root, generation, readChannel, loaded != nil)
	if err != nil {
		return zero, err
	}

	g, err := LoadGeneration(root, generation)
	if err != nil {
		return zero, reasonOf(err)
	}
	v := NewVerifier(Options{
		Roots: g.Roots, State: &MemoryState{state: before.state},
		ExpectedTag: g.Tag, OS: g.OS, Arch: g.Arch,
	})
	if out := v.AcceptForOfflineStart(g.Document, g.Envelope); !out.Accepted {
		return zero, out.Reason
	}
	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}
	if err := RecheckGeneration(root, g); err != nil {
		return zero, reasonOf(err)
	}
	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}

	member, ok := hostStartMember(g)
	host := filepath.Join(root, "payload", generation, filepath.FromSlash(g.Host))
	row := before.handoff.Generations[generation]
	receipt := row.Receipt
	if !ok || executable != host || receipt.Version != 1 || receipt.Host != host || len(receipt.Args) != 0 {
		return zero, ReasonPayloadIdentity
	}
	first, err := readIdentity(host)
	// A restart or restore can change the stored device and inode numbers.
	if err != nil || first.Size != receipt.Identity.Size || first.Digest != receipt.Identity.Digest ||
		first.Digest != member.SHA256 || first.Size != int64(member.Size) {
		return zero, ReasonPayloadIdentity
	}

	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}
	if err := RecheckGeneration(root, g); err != nil {
		return zero, reasonOf(err)
	}
	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}
	last, err := readIdentity(host)
	if err != nil || last != first {
		return zero, ReasonPayloadIdentity
	}
	after, err := readHostStartRecords(root, generation, readChannel, loaded != nil)
	if err != nil {
		return zero, err
	}
	if !reflect.DeepEqual(before, after) {
		return zero, ReasonStateInvalid
	}
	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}
	if loaded != nil {
		// The loaded image must agree with the full observation as well as the
		// earlier journal decision.
		if last.Size != loaded.Size || last.Digest != loaded.Digest {
			return zero, ReasonPayloadIdentity
		}
		if !hostEntryMatches(root, before.entry, receipt, predecessorReceipt(before.handoff, *row.Predecessor)) {
			return zero, ReasonEntryInvalid
		}
	}
	return hostStartObservation{HostStart: HostStart{Generation: g, Revision: row.Revision, Predecessor: *row.Predecessor}, identity: last}, nil
}

func readHostStartRecords(root, generation string, readChannel func(string) (ChannelReceipt, error), running bool) (hostStartRecords, error) {
	var records hostStartRecords
	channel, err := readChannel(root)
	if err != nil {
		return records, reasonOf(err)
	}
	if err := checkChannelReceiptOwnership(root, channel); err != nil {
		return records, reasonOf(err)
	}
	journal, err := loadHandoff(root)
	if err != nil {
		return records, reasonOf(err)
	}
	// loadHandoff validates the receipt's generation and permits at most one
	// active record. Require that record here, and refuse any pending intent.
	if journal.Generations[generation].State != "activated" {
		return records, ReasonHandoffTransition
	}
	for _, record := range journal.Generations {
		if record.State == "activating" {
			return records, ReasonHandoffTransition
		}
	}

	state, err := loadTrustState(filepath.Join(root, "trust"), true)
	if err != nil {
		return records, reasonOf(err)
	}
	records = hostStartRecords{channel: channel, handoff: journal, state: state}
	if running {
		records.entry, err = readRunningHostEntry(root)
	}
	return records, err
}

func hostStartMember(g Generation) (InventoryEntry, bool) {
	var member InventoryEntry
	for _, component := range g.Components {
		if component.Component.Role != "service_host" {
			continue
		}
		for _, entry := range component.Component.Inventory {
			if !entry.Executable {
				continue
			}
			if member.Path != "" || path.Join(component.Directory, entry.Path) != g.Host {
				return InventoryEntry{}, false
			}
			member = entry
		}
	}
	return member, member.Path != ""
}
