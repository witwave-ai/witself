package localcell

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestInstallationPublishErrors(t *testing.T) {
	testInstallationPublishErrors(t, []installationPublishErrorCase{
		{"eexist", unix.EEXIST, installationPublishCollision},
		{"einval", unix.EINVAL, installationPublishUnsupported},
		{"enosys", unix.ENOSYS, installationPublishUnsupported},
		{"eopnotsupp", unix.EOPNOTSUPP, installationPublishUnsupported},
		{"eperm", unix.EPERM, installationPublishRenameFailed},
		{"eio", unix.EIO, installationPublishRenameFailed},
	})
}
