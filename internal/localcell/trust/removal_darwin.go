package trust

// Darwin uses the device comparison on the opened directory.
func removalMountRoot(int) (bool, error) { return false, nil }
