package trust

// Installation failures distinguish contention and the two sides of publication.
const (
	ReasonInstallationInvalid     Reason = "installation_invalid"
	ReasonInstallationBusy        Reason = "installation_busy"
	ReasonInstallationIncomplete  Reason = "installation_incomplete"
	ReasonInstallationUnconfirmed Reason = "installation_unconfirmed"
)
