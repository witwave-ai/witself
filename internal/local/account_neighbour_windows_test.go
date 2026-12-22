package local

import (
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

func restrictNeighbourListing(t *testing.T, dir string) func() {
	t.Helper()
	user, err := accountProvisionWindowsUser()
	signInCheck(t, err)
	set := func(deny string) {
		descriptor := accountProvisionWindowsTestDescriptor(t, "D:P"+deny+"(A;;FA;;;"+user.String()+")")
		dacl, _, err := descriptor.DACL()
		signInCheck(t, err)
		signInCheck(t, windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
			nil, nil, dacl, nil))
		runtime.KeepAlive(descriptor)
	}
	// Deny FILE_LIST_DIRECTORY on this directory alone.
	set("(D;;0x1;;;" + user.String() + ")")
	return func() { set("") }
}
