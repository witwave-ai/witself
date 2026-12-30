package trust

// ManagedInstallation checks for a direct installation by the supplied user,
// recorded in a complete unmanaged receipt. Its component set records the
// original installation across changes to the active generation.
func ManagedInstallation(receipt ChannelReceipt, uid string) error {
	if err := validateChannelReceipt(receipt, false); err != nil {
		return err
	}
	if receipt.Channel != "unmanaged" {
		return ReasonChannelActionRequired
	}
	if len(receipt.OwnedPaths) != 0 {
		return ReasonChannelReceiptInvalid
	}
	if receipt.InstallingIdentity != uid {
		return ReasonChannelReceiptInvalid
	}
	if receipt.ComponentSet == nil {
		return ReasonChannelReceiptInvalid
	}
	return nil
}
