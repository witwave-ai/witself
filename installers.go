package witself

import _ "embed"

// InstallSh and InstallPS1 are the published installers, byte for byte.
// "witself update" runs the one of its platform, so an update downloads,
// verifies, tests and restores exactly as an installation does.
var (
	//go:embed install.sh
	InstallSh string
	//go:embed install.ps1
	InstallPS1 string
)
