package trust

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// The kernel link follows this process's loaded file even after its name changes.
// The reader checks the open file. Systems without this link refuse.
const loadedHostLink = "/proc/self/exe"

// ObserveRunningHost checks the loaded service host and journal before the full
// observation of the activated generation. The caller must hold
// .service-host.lock throughout and pass the executable name the kernel gives
// for this process. That name distinguishes generations with identical bytes.
// Commands use ObserveHostStart.
func ObserveRunningHost(ctx context.Context, root, generation, executable string) (HostStart, error) {
	return observeRunningHost(ctx, root, generation, executable, func() (HostIdentity, error) {
		return readLoadedHost(loadedHostLink)
	})
}

func observeRunningHost(ctx context.Context, root, generation, executable string, loaded func() (HostIdentity, error)) (HostStart, error) {
	if ctx.Err() != nil {
		return HostStart{}, ReasonStateIO
	}
	image, err := loaded()
	if err != nil {
		return HostStart{}, ReasonPayloadIdentity
	}
	journal, err := readHostJournal(root)
	if err != nil {
		return HostStart{}, err
	}
	if err := decideHostStart(journal, generation, executable, image); err != nil {
		return HostStart{}, err
	}
	observed, err := observeHostStart(ctx, root, generation, executable)
	if err != nil {
		return HostStart{}, err
	}
	// The full observation read the records again, so the loaded program has to
	// agree with that reading as well.
	if observed.identity.Size != image.Size || observed.identity.Digest != image.Digest {
		return HostStart{}, ReasonPayloadIdentity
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
func readHostJournal(root string) (HandoffJournal, error) {
	var journal HandoffJournal
	err := readInstallation(root, func(string) error {
		var err error
		journal, err = loadHandoff(root)
		return err
	})
	if err != nil {
		return HandoffJournal{}, reasonOf(err)
	}
	return journal, nil
}

// decideHostStart accepts the activated generation's own program. The journal
// reader has verified that previously activated rows have receipts and pairs.
func decideHostStart(journal HandoffJournal, generation, executable string, image HostIdentity) error {
	active := ""
	for name, row := range journal.Generations {
		switch row.State {
		case "activating":
			return ReasonHandoffTransition
		case "activated":
			active = name
		}
	}
	if active == "" {
		return ReasonHandoffTransition
	}
	row := journal.Generations[active]
	if generation == active && recordedHost(row.Receipt, executable, image) {
		return nil
	}
	// The preceding generation's own program refuses until LC-HOST-HANDOVER1.
	if p := row.Predecessor; p.Generation == generation {
		previous := journal.Generations[generation]
		if (previous.State == "superseded" || previous.State == "retired") && previous.Revision == p.Revision &&
			len(previous.Receipt.Args) == 0 && recordedHost(previous.Receipt, executable, image) {
			return ReasonHandoffTransition
		}
	}
	return ReasonPayloadIdentity
}

// The receipt's path distinguishes generations with identical bytes. A
// restart or restore can change device and inode numbers.
func recordedHost(receipt *ActivationReceipt, executable string, image HostIdentity) bool {
	return receipt.Host == executable && receipt.Identity.Size == image.Size && receipt.Identity.Digest == image.Digest
}
