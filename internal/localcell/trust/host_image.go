package trust

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// The kernel link follows this process's loaded file even after its name changes.
// The reader checks the open file. Systems without this link refuse.
const loadedHostLink = "/proc/self/exe"

const (
	// ReasonHandoverRepeated refuses a second replacement in one start.
	ReasonHandoverRepeated Reason = "handover_repeated"
	// ReasonHandoverFailed refuses an unusable target or a failed replacement.
	ReasonHandoverFailed Reason = "handover_failed"
)

type hostJournalRead struct {
	id      string
	journal HandoffJournal
}

// ObserveRunningHost checks the loaded host under the caller's lifetime lock.
// The caller passes the executable name the kernel gives for this process,
// which distinguishes generations with identical bytes. A handover result
// permits only replacement with the named program. Commands use ObserveHostStart.
func ObserveRunningHost(ctx context.Context, root, generation, executable string, marked bool) (HostStart, error) {
	return observeRunningHost(ctx, root, generation, executable, marked, func() (HostIdentity, error) {
		return readLoadedHost(loadedHostLink)
	})
}

func observeRunningHost(ctx context.Context, root, generation, executable string, marked bool, loaded func() (HostIdentity, error)) (HostStart, error) {
	if ctx.Err() != nil {
		return HostStart{}, ReasonStateIO
	}
	image, err := loaded()
	if err != nil {
		return HostStart{}, ReasonPayloadIdentity
	}
	before, err := readHostJournal(root)
	if err != nil {
		return HostStart{}, err
	}
	target, err := decideHostStart(before.journal, generation, executable, image, marked)
	if err != nil {
		return HostStart{}, err
	}
	if target != nil {
		return checkHandover(root, before, target)
	}
	observed, err := observeHostStartWithReaders(ctx, root, generation, executable, readHostIdentity, ReadChannelReceipt, &image)
	if err != nil {
		return HostStart{}, err
	}
	return observed.HostStart, nil
}

func readLoadedHost(name string) (HostIdentity, error) {
	f, err := os.Open(name) // follows the link and opens close-on-exec
	if err != nil {
		return HostIdentity{}, ReasonPayloadIdentity
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !privateOwned(info) || info.Size() > MaxArchiveBytes {
		return HostIdentity{}, ReasonPayloadIdentity
	}
	image, err := hostFileIdentity(f, info)
	if err != nil {
		return HostIdentity{}, ReasonPayloadIdentity
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))
	if err != nil || n != info.Size() {
		return HostIdentity{}, ReasonPayloadIdentity
	}
	after, err := f.Stat()
	if err != nil {
		return HostIdentity{}, ReasonPayloadIdentity
	}
	again, err := hostFileIdentity(f, after)
	if err != nil || again != image || after.Size() != info.Size() {
		return HostIdentity{}, ReasonPayloadIdentity
	}
	image.Size, image.Digest = info.Size(), hex.EncodeToString(h.Sum(nil))
	return image, nil
}

// readHostJournal checks the installation's structure around one journal read.
// The channel receipt and trust state are checked by metadata alone.
func readHostJournal(root string) (hostJournalRead, error) {
	var result hostJournalRead
	err := readInstallation(root, func(id string) error {
		result.id = id
		var err error
		result.journal, err = loadHandoff(root)
		return err
	})
	if err != nil {
		return hostJournalRead{}, reasonOf(err)
	}
	return result, nil
}

func settledHostActivation(journal HandoffJournal) (string, HandoffRecord, error) {
	active := ""
	for name, row := range journal.Generations {
		switch row.State {
		case "activating":
			return "", HandoffRecord{}, ReasonHandoffTransition
		case "activated":
			active = name
		}
	}
	if active == "" {
		return "", HandoffRecord{}, ReasonHandoffTransition
	}
	return active, journal.Generations[active], nil
}

// decideHostStart returns S's receipt only when the caller must hand over.
// Two nil results mean that the full observation must follow.
func decideHostStart(journal HandoffJournal, generation, executable string, image HostIdentity, marked bool) (*ActivationReceipt, error) {
	active, row, err := settledHostActivation(journal)
	if err != nil {
		return nil, err
	}
	if generation == active && recordedHost(row.Receipt, executable, image) {
		return nil, nil
	}
	if p := row.Predecessor; p.Generation == generation {
		if previous := predecessorReceipt(journal, *p); previous != nil &&
			len(previous.Args) == 0 && recordedHost(previous, executable, image) {
			if marked {
				return nil, ReasonHandoverRepeated
			}
			return row.Receipt, nil
		}
	}
	return nil, ReasonPayloadIdentity
}

func predecessorReceipt(journal HandoffJournal, predecessor HandoffPredecessor) *ActivationReceipt {
	row := journal.Generations[predecessor.Generation]
	if (row.State == "superseded" || row.State == "retired") && row.Revision == predecessor.Revision {
		return row.Receipt
	}
	return nil
}

func hostEntryMatches(root string, entry installationEntryFound, active, previous *ActivationReceipt) bool {
	if entry.kind != installationEntryValid {
		return false
	}
	for _, receipt := range []*ActivationReceipt{active, previous} {
		if receipt == nil || !handoverReceipt(root, receipt) {
			continue
		}
		member, ok := strings.CutPrefix(receipt.Host, root+string(filepath.Separator))
		if ok && entry.text == filepath.ToSlash(member) {
			return true
		}
	}
	return false
}

func handoverReceipt(root string, receipt *ActivationReceipt) bool {
	dir := filepath.Join(root, "payload", receipt.Generation) + string(filepath.Separator)
	return len(receipt.Args) == 0 && filepath.IsAbs(receipt.Host) &&
		filepath.Clean(receipt.Host) == receipt.Host && strings.HasPrefix(receipt.Host, dir)
}

func checkHandover(root string, before hostJournalRead, receipt *ActivationReceipt) (HostStart, error) {
	if !handoverReceipt(root, receipt) {
		return HostStart{}, ReasonHandoverFailed
	}
	image, err := readHostIdentity(receipt.Host)
	if err != nil || !recordedHost(receipt, receipt.Host, image) {
		return HostStart{}, ReasonHandoverFailed
	}
	after, err := readHostJournal(root)
	if err != nil {
		return HostStart{}, err
	}
	if !reflect.DeepEqual(before, after) {
		return HostStart{}, ReasonStateInvalid
	}
	return HostStart{Handover: receipt.Host}, nil
}

// The receipt's path distinguishes generations with identical bytes. A
// restart or restore can change device and inode numbers.
func recordedHost(receipt *ActivationReceipt, executable string, image HostIdentity) bool {
	return receipt.Host == executable && receipt.Identity.Size == image.Size && receipt.Identity.Digest == image.Digest
}
