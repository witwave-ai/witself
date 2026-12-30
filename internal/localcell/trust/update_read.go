//go:build linux || darwin

package trust

import (
	"context"
	"errors"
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
	handoffRecord  updateObservedRecord
	trustRecord    updateObservedRecord
	switchSeal     *updateObservationSeal
}

type updateObservationSeal struct {
	issuer         *byte
	fields         [32]byte
	handoff, trust updateObservedRecord
}

type updateObservedRecord struct {
	bytes    string
	identity UpdateFileIdentity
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
	journalBytes, journalID, err := readObservedUpdateRecord(filepath.Join(view.root, "payload"), "handoff.json")
	if err != nil {
		return UpdateObservation{}, err
	}
	journal, err := decodeInstalledHandoff(journalBytes)
	if err != nil {
		return UpdateObservation{}, err
	}
	stateBytes, stateID, err := readObservedUpdateRecord(filepath.Join(view.root, "trust"), "trust-state.json")
	if err != nil {
		return UpdateObservation{}, err
	}
	state, err := decodeObservedUpdateTrust(stateBytes)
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
		handoffRecord: updateObservedRecord{bytes: string(journalBytes), identity: journalID},
		trustRecord:   updateObservedRecord{bytes: string(stateBytes), identity: stateID},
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

type updateObservedRecordOps struct {
	privateRecordOps
	identity UpdateFileIdentity
}

func (o *updateObservedRecordOps) inspectHandle(handle privateRecordHandle) (privateRecordInfo, error) {
	info, err := o.privateRecordOps.inspectHandle(handle)
	o.identity = UpdateFileIdentity{Device: info.identity[0], Inode: info.identity[1]}
	return info, err
}

func readObservedUpdateRecord(dir, name string) ([]byte, UpdateFileIdentity, error) {
	ops, err := newPrivateRecordOps(dir, true)
	if err != nil {
		return nil, UpdateFileIdentity{}, err
	}
	defer func() { _ = ops.close() }()
	observed := updateObservedRecordOps{privateRecordOps: ops}
	b, err := readPrivateRecord(&observed, name)
	if errors.Is(err, os.ErrNotExist) {
		err = ReasonInstallationInvalid
	}
	return b, observed.identity, err
}

func decodeObservedUpdateTrust(b []byte) (StateSnapshot, error) {
	var state StateSnapshot
	if StrictProfile(b) != nil || decodePrivateJSON(b, &state) != nil ||
		state.FormatVersion != 1 || state.Releases == nil || state.Installed == nil {
		return StateSnapshot{}, ReasonStateInvalid
	}
	return state, nil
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
