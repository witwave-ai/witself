package localcell

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestInstallationPublishErrors(t *testing.T) {
	testInstallationPublishErrors(t, []installationPublishErrorCase{
		{"eexist", unix.EEXIST, installationPublishCollision},
		{"enotsup", unix.ENOTSUP, installationPublishUnsupported},
		{"einval", unix.EINVAL, installationPublishUnsupported},
		{"eperm", unix.EPERM, installationPublishRenameFailed},
		{"eio", unix.EIO, installationPublishRenameFailed},
	})
}
