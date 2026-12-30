//go:build linux || darwin

package trust

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
)

// UpdateFileIdentity identifies a file in an observation without retaining a handle.
type UpdateFileIdentity struct {
	Device uint64
	Inode  uint64
}

// UpdateObservation is private evidence of one complete trust read. Its values
// are detached from installed records and any session verification state.
type UpdateObservation struct {
	Root           string
	InstallationID string
	UID            int
	RootIdentity   UpdateFileIdentity
	MarkerIdentity UpdateFileIdentity
	Journal        HandoffJournal
	Trust          StateSnapshot
	Channel        ChannelReceipt
	Activated      string
	Activating     string
}

// readUpdateTrust reads under existing ownership. The caller supplies the pinned
// installation and read-only validation for its holds. Root and marker identity
// and the full journal let a caller join entry and service-binding observations
// under the same uninterrupted holds. Fresh decodes own all nested storage.
func readUpdateTrust(ctx context.Context, view *installationView, revalidate func(context.Context) error) (UpdateObservation, error) {
	if err := revalidate(ctx); err != nil {
		return UpdateObservation{}, err
	}
	rootID, err := updateReadIdentity(view.dir)
	if err != nil {
		return UpdateObservation{}, err
	}
	markerID, err := updateReadIdentity(view.marker)
	if err != nil {
		return UpdateObservation{}, err
	}
	journal, err := loadHandoff(view.root)
	if err != nil {
		return UpdateObservation{}, err
	}
	state, err := loadTrustState(filepath.Join(view.root, "trust"), true)
	if err != nil {
		return UpdateObservation{}, err
	}
	if err := admitInstalledRows(journal, state); err != nil {
		return UpdateObservation{}, err
	}
	channel, err := ReadChannelReceipt(view.root)
	if err != nil {
		return UpdateObservation{}, err
	}
	if err := checkChannelReceiptOwnership(view.root, channel); err != nil {
		return UpdateObservation{}, err
	}
	result := UpdateObservation{
		Root: view.root, InstallationID: view.id, UID: os.Geteuid(),
		RootIdentity: rootID, MarkerIdentity: markerID,
		Journal: journal, Trust: state, Channel: channel,
	}
	for name, row := range journal.Generations {
		switch row.State {
		case "activated":
			result.Activated = name
		case "activating":
			result.Activating = name
		}
	}
	if err := revalidate(ctx); err != nil {
		return UpdateObservation{}, err
	}
	return result, nil
}

func revalidateUpdateJournal(ctx context.Context, root string, expected HandoffJournal, check func(context.Context) error) error {
	if err := check(ctx); err != nil {
		return err
	}
	actual, err := loadHandoff(root)
	if err != nil {
		return err
	}
	if err := check(ctx); err != nil {
		return err
	}
	if !reflect.DeepEqual(actual, expected) {
		return ReasonStateInvalid
	}
	return nil
}

func updateReadIdentity(file *os.File) (UpdateFileIdentity, error) {
	info, err := file.Stat()
	if err != nil {
		return UpdateFileIdentity{}, ReasonInstallationInvalid
	}
	identity, err := hostFileIdentity(file, info)
	if err != nil {
		return UpdateFileIdentity{}, ReasonInstallationInvalid
	}
	return UpdateFileIdentity{Device: identity.Device, Inode: identity.Inode}, nil
}
