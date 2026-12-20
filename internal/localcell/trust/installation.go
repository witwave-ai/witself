package trust

// Installation failures distinguish contention and the two sides of publication.
//
// ReasonInstallationIncomplete means that this call did not finish. Another
// creator may have taken over a root that was still empty, so the result gives
// no right to remove the directory.
const (
	ReasonInstallationInvalid     Reason = "installation_invalid"
	ReasonInstallationBusy        Reason = "installation_busy"
	ReasonInstallationIncomplete  Reason = "installation_incomplete"
	ReasonInstallationUnconfirmed Reason = "installation_unconfirmed"
)
