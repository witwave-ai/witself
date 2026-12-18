package localcell

import "golang.org/x/sys/unix"

func renameInstallationMarker(parent int, temporary string) error {
	return unix.Renameat2(parent, temporary, parent, ".witself-installation.json", unix.RENAME_NOREPLACE)
}

func classifyInstallationRename(err error) installationPublishResult {
	switch err {
	case nil:
		return installationPublishOK
	case unix.EEXIST:
		return installationPublishCollision
	case unix.EINVAL, unix.ENOSYS, unix.EOPNOTSUPP:
		return installationPublishUnsupported
	default:
		return installationPublishRenameFailed
	}
}
