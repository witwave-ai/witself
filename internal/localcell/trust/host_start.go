package trust

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"reflect"
)

// hostStartObservation holds the executable identity for comparison with a
// later observation.
type hostStartObservation struct {
	identity HostIdentity
}

type hostStartRecords struct {
	channel ChannelReceipt
	handoff HandoffJournal
	state   StateSnapshot
}

// observeHostStart checks a candidate without reconciling or acquiring a
// writer fence. A writer can still change the installation after the final
// reads, including between this observation and a later handoff.
func observeHostStart(ctx context.Context, root, generation, executable string) (hostStartObservation, error) {
	return observeHostStartWithIdentity(ctx, root, generation, executable, readHostIdentity)
}

func observeHostStartWithIdentity(ctx context.Context, root, generation, executable string, readIdentity func(string) (HostIdentity, error)) (hostStartObservation, error) {
	return observeHostStartWithReaders(ctx, root, generation, executable, readIdentity, ReadChannelReceipt)
}

func observeHostStartWithReaders(ctx context.Context, root, generation, executable string, readIdentity func(string) (HostIdentity, error), readChannel func(string) (ChannelReceipt, error)) (hostStartObservation, error) {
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
	if err := checkHostStartFences(root); err != nil {
		return zero, err
	}
	before, err := readHostStartRecords(root, generation, readChannel)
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
	receipt := before.handoff.Generations[generation].Receipt
	if !ok || executable != host || receipt.Version != 1 || receipt.Host != host || len(receipt.Args) != 0 {
		return zero, ReasonPayloadIdentity
	}
	first, err := readIdentity(host)
	if err != nil || first != receipt.Identity || first.Digest != member.SHA256 || first.Size != int64(member.Size) {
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
	after, err := readHostStartRecords(root, generation, readChannel)
	if err != nil {
		return zero, err
	}
	if !reflect.DeepEqual(before, after) {
		return zero, ReasonStateInvalid
	}
	if err := checkHostStartFences(root); err != nil {
		return zero, err
	}
	if ctx.Err() != nil {
		return zero, ReasonStateIO
	}
	return hostStartObservation{identity: last}, nil
}

func readHostStartRecords(root, generation string, readChannel func(string) (ChannelReceipt, error)) (hostStartRecords, error) {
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

	dir := filepath.Join(root, "trust")
	// Use the same private directory policy as activation, including Windows
	// refusal. FileState.Load reads the committed state without creating it.
	if err := privateDirectory(dir, false); err != nil {
		return records, err
	}
	state, err := (&FileState{dir: dir}).Load()
	if err != nil {
		return records, reasonOf(err)
	}
	return hostStartRecords{channel: channel, handoff: journal, state: state}, nil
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

func checkHostStartFences(root string) error {
	for _, name := range []string{
		filepath.Join(root, "payload", ".handoff.lock"),
		filepath.Join(root, "trust", ".trust-state.lock"),
		filepath.Join(root, "channel", ".channel-receipt.lock"),
	} {
		if privatePathComponents(filepath.Dir(name)) != nil {
			return ReasonStateIO
		}
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return ReasonStateIO
		}
	}
	return nil
}
