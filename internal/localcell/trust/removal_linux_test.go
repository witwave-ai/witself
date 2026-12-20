package trust

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestRemovalMountStatus(t *testing.T) {
	const mount = unix.STATX_ATTR_MOUNT_ROOT
	for _, row := range []struct {
		name             string
		mask, attributes uint64
		err              error
		mounted          bool
		want             error
	}{
		{"old_kernel", 0, 0, unix.ENOSYS, false, nil},
		{"unreported", 0, mount, nil, false, nil},
		{"ordinary", mount, 0, nil, false, nil},
		{"mount", mount, mount, nil, true, nil},
		{"io_error", 0, 0, unix.EIO, false, unix.EIO},
	} {
		t.Run(row.name, func(t *testing.T) {
			stat := unix.Statx_t{Attributes_mask: row.mask, Attributes: row.attributes}
			if got, err := removalMountStatus(stat, row.err); got != row.mounted || err != row.want {
				t.Fatalf("mount status=(%t,%v), want (%t,%v)", got, err, row.mounted, row.want)
			}
		})
	}
}
