package trust

import "golang.org/x/sys/unix"

// Older kernels may lack statx or the mount-root attribute. The caller
// always compares the device number, even when statx is unavailable.
func removalMountRoot(fd int) (bool, error) {
	var stat unix.Statx_t
	err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS, &stat)
	return removalMountStatus(stat, err)
}

func removalMountStatus(stat unix.Statx_t, err error) (bool, error) {
	if err == unix.ENOSYS {
		return false, nil
	}
	return stat.Attributes_mask&stat.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, err
}
