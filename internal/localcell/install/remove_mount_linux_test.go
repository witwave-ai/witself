package install

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func TestRemoveMountNamespace(t *testing.T) {
	const child = "removal-mount-child"
	if os.Args[len(os.Args)-1] == child {
		t.Setenv("WITSELF_HOME", t.TempDir())
		t.Setenv("DSH_HOME", t.TempDir())
		root := os.Args[len(os.Args)-2]
		removeUnchanged(t.Context(), t, RemoveRequest{Root: root, InstallationID: removeID}, RemoveForeignContent, "")
		if data, err := os.ReadFile(filepath.Join(root, "home/shared/keep")); err != nil || string(data) != "untouched" {
			t.Fatal("mounted file changed")
		}
		return
	}

	unshare, err := exec.LookPath("unshare")
	args := []string{"--user", "--map-root-user", "--mount"}
	if err != nil || exec.CommandContext(t.Context(), unshare, append(args, "true")...).Run() != nil {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no mount namespace\n", t.Name())
		t.Skip("no mount namespace")
	}
	binary, err := os.Executable()
	removeMust(t, err)
	// The mount owner is namespace root. Installation records reject UID
	// zero, so map back to the original UID in a nested user namespace while
	// retaining the private mount namespace. All paths are positional args.
	const run = `
target="$2/home/shared"
if [ "$1" = bind ]; then
	mount --bind "$2/../outside" "$target" || exit 1
else
	mount -t tmpfs -o mode=0700 tmpfs "$target" || exit 1
fi
trap 'umount "$target" || exit 1' EXIT
printf untouched > "$target/keep" || exit 1
unshare --user --map-user="$3" --map-group="$4" "$5" -test.run='^TestRemoveMountNamespace$' -- "$2" "$6"
`
	for _, kind := range []string{"tmpfs", "bind"} {
		t.Run(kind, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeMust(t, os.MkdirAll(filepath.Join(r.Root, "home/shared"), 0700))
			removeMust(t, os.Mkdir(filepath.Join(filepath.Dir(r.Root), "outside"), 0700))
			cmd := exec.CommandContext(t.Context(), unshare, append(args, "sh", "-c", run, "sh", kind, r.Root,
				strconv.Itoa(os.Geteuid()), strconv.Itoa(os.Getegid()), binary, child)...)
			cmd.Env = []string{"TMPDIR=" + t.TempDir(), "PATH=/usr/bin:/bin"}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("isolated mount test: %v\n%s", err, out)
			}
			removeGone(t, r, "account")
		})
	}
}
