package trust

import (
	"context"
	"os"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// ObserveUpdateStatus reads the trust records of a physical root without a lock.
// The observation admits and settles nothing, and only status uses it. It reads
// again on the two reasons that a busy writer causes, as ReadInstallationTrust does.
func ObserveUpdateStatus(ctx context.Context, root, expectedID string) (UpdateObservation, error) {
	return observeUpdateStatus(ctx, root, expectedID, os.Lstat)
}

func observeUpdateStatus(ctx context.Context, root, expectedID string, lstat installationLook) (seen UpdateObservation, err error) {
	var unread string
	for range 8 {
		unread = ""
		err = viewUpdateStatus(root, expectedID, lstat, func(view *installationView, check func(context.Context) error) (err error) {
			seen, err = readUpdateTrust(ctx, view, check, &unread)
			return err
		})
		if ctx.Err() != nil || err != ReasonStateIO && err != ReasonInstallationInvalid {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if expected := seen; err == nil {
		seen.observeNames = func(source, target string, member update.HostMember) (entry, binding update.NextVersion, err error) {
			err = viewUpdateStatus(root, expectedID, lstat, func(view *installationView, check func(context.Context) error) (err error) {
				entry, binding, err = readUpdateNames(ctx, view, expected, source, target, member, check)
				return err
			})
			return entry, binding, err
		}
	} else {
		seen.UnreadRecord = unread
	}
	return seen, err
}

// viewUpdateStatus lends one reading its view and the check for both sides of it.
func viewUpdateStatus(root, expectedID string, lstat installationLook, read func(*installationView, func(context.Context) error) error) error {
	view, err := openInstallationView(root, lstat)
	if err != nil {
		return err
	}
	defer func() { _ = view.release() }()
	return read(view, func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ReasonStateIO
		}
		if view.id != expectedID || !view.matches() || !installationStructureWith(root, lstat, installationFile) {
			return ReasonInstallationInvalid
		}
		return checkInstallationLocks(root)
	})
}
