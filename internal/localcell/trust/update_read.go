//go:build linux || darwin

package trust

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"github.com/witwave-ai/witself/internal/localcell/update"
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
	UnreadRecord   string // Set only by the passive status observation on an attributed error.
	handoffRecord  updateObservedRecord
	trustRecord    updateObservedRecord
	observeNames   func(string, string, update.HostMember) (update.NextVersion, update.NextVersion, error)
	switchSeal     *updateObservationSeal
	settleHandoff  func() UpdateHandoffSettlement
}

// UpdateHandoffSettlement binds publication evidence to the settled file and callback.
type UpdateHandoffSettlement struct {
	UpdatePublicationEvidence
	issuer *byte
	record updateObservedRecord
	check  func() error
}

// SettleHandoff settles the starting host's observed journal.
func (o UpdateObservation) SettleHandoff() UpdateHandoffSettlement {
	if o.settleHandoff == nil {
		return UpdateHandoffSettlement{UpdatePublicationEvidence: UpdatePublicationEvidence{FirstError: ReasonStateInvalid}}
	}
	return o.settleHandoff()
}

// SettledHandoff decodes the exact settled journal under the current hold.
func (o UpdateObservation) SettledHandoff(settlement UpdateHandoffSettlement) (HandoffJournal, bool) {
	want := UpdatePublicationEvidence{Record: UpdatePublicationHandoff, PriorPresent: true, Holds: true,
		Prior: sha256.Sum256([]byte(o.handoffRecord.bytes)), Stages: UpdatePublicationStages{
			FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true,
		}}
	if o.switchSeal == nil || settlement.issuer != o.switchSeal.issuer || settlement.record != o.handoffRecord ||
		settlement.check == nil || settlement.UpdatePublicationEvidence != want {
		return HandoffJournal{}, false
	}
	journal, err := decodeInstalledHandoff([]byte(o.handoffRecord.bytes))
	if err != nil || settlement.check() != nil {
		return HandoffJournal{}, false
	}
	return journal, true
}

func sealUpdateHandoff(o UpdateObservation, root string, evidence UpdatePublicationEvidence, use func(func() error) error, check func() error) UpdateHandoffSettlement {
	s := UpdateHandoffSettlement{UpdatePublicationEvidence: evidence}
	if evidence.FirstError == nil {
		s.issuer, s.record = o.switchSeal.issuer, o.handoffRecord
		s.check = func() error {
			return use(func() error {
				if err := check(); err != nil {
					return err
				}
				return errors.Join(o.checkUpdateHandoff(root), check())
			})
		}
	}
	return s
}

func (o UpdateObservation) checkUpdateHandoff(root string) error {
	bytes, identity, err := readObservedUpdateRecord(filepath.Join(root, "payload"), "handoff.json")
	if err == nil && o.handoffRecord != (updateObservedRecord{bytes: string(bytes), identity: identity}) {
		return ReasonStateInvalid
	}
	return err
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
func readUpdateTrust(ctx context.Context, view *installationView, revalidate func(context.Context) error, unread ...*string) (UpdateObservation, error) {
	var record string
	if len(unread) != 0 {
		defer func() { *unread[0] = record }()
	}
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
	record = "payload/handoff.json"
	journalBytes, journalID, err := readObservedUpdateRecord(filepath.Join(view.root, "payload"), "handoff.json")
	if err != nil {
		return UpdateObservation{}, err
	}
	journal, err := decodeInstalledHandoff(journalBytes)
	if err != nil {
		return UpdateObservation{}, err
	}
	record = "trust/trust-state.json"
	stateBytes, stateID, err := readObservedUpdateRecord(filepath.Join(view.root, "trust"), "trust-state.json")
	if err != nil {
		return UpdateObservation{}, err
	}
	state, err := decodeObservedUpdateTrust(stateBytes)
	if err != nil {
		return UpdateObservation{}, err
	}
	record = "" // A mismatch has no single record to name.
	if err := admitInstalledRows(journal, state); err != nil {
		return UpdateObservation{}, err
	}
	record = "channel/receipt.json"
	channel, err := ReadChannelReceipt(view.root)
	if err != nil {
		return UpdateObservation{}, err
	}
	record = ""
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
