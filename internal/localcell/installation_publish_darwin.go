package localcell

import "golang.org/x/sys/unix"

func renameInstallationMarker(parent int, temporary string) error {
	return unix.RenameatxNp(parent, temporary, parent, ".witself-installation.json", unix.RENAME_EXCL)
}

func classifyInstallationRename(err error) installationPublishResult {
	switch err {
	case nil:
		return installationPublishOK
	case unix.EEXIST:
		return installationPublishCollision
	case unix.ENOTSUP, unix.EINVAL:
		return installationPublishUnsupported
	default:
		return installationPublishRenameFailed
	}
}
