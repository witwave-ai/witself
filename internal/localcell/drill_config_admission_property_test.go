//go:build linux || windows

package localcell

import (
	"strings"
	"testing"
)

const startupMain = "pg/postgresql.conf"

var drillStartupPolicyFiles = [...]struct {
	name, path, unsafe, reason string
}{
	{"automatic", startupAuto, "port = 21101\n", "auto_conf"},
	{"main", startupMain, "include 'extra.conf'\n", "external_include"},
}

func drillStartupOpenObserved(stack string) bool {
	return strings.HasPrefix(stack, "drillCopyOpen|drillCopyOpenRetry.func1|") && strings.Contains(stack, "drillReadStartup|")
}

func testDrillStartupPolicyFiles(t *testing.T) {
	t.Run("policy_files", func(t *testing.T) {
		for index, file := range drillStartupPolicyFiles {
			t.Run(file.name, func(t *testing.T) {
				for _, row := range []struct{ name, failure string }{
					{"readable", "startup policy missed the verified " + file.name + " bytes"},
					{"absent", "startup opened or refused the absent " + file.name + " file"},
					{"read_failed", "startup used a policy verdict after the " + file.name + " read failed"},
				} {
					t.Run(row.name, func(t *testing.T) {
						contents := "# first line\n" + file.unsafe
						r, root := drillStartupFixture(t, func(c *Cell) {
							checkpointWrite(t, c, drillStartupPolicyFiles[1-index].path, "# other\n")
							switch row.name {
							case "readable":
								checkpointWrite(t, c, file.path, contents)
							case "read_failed":
								checkpointWrite(t, c, file.path, contents+"# trailing line\n")
							}
						}, nil)
						before := checkpointTreeState(t, r.c)
						opens, read, shortened := 0, false, false
						ctx := drillStartupProbe{r.ctx, func(stack string) {
							if drillStartupOpenObserved(stack) {
								opens++
							}
							if !strings.HasPrefix(stack, "checkpointContextReader.Read|") || !strings.Contains(stack, "drillReadStartupFile|") {
								return
							}
							read = true
							if row.name == "read_failed" && !shortened && opens == index+1 {
								shortened = true
								leaf := drillSequenceID + "/" + drillReserveClone + "/" + file.path
								drillCopyProofTruncate(t, root, leaf, int64(len(contents)))
								key := "recovery/" + leaf
								entry := before[key]
								entry.data, entry.size = contents, int64(len(contents))
								before[key] = entry
							}
						}}
						s, err := drillStartupAdmit(ctx, r, r.lock)
						drillStartupClose(t, s)
						switch row.name {
						case "readable":
							drillAssert(t, opens == 2 && s == nil && err == (drillStartupError{reason: file.reason}), row.failure)
						case "absent":
							drillAssert(t, opens == 1 && read && s != nil && err == nil, row.failure)
						case "read_failed":
							drillAssert(t, shortened && opens == index+1 && s == nil && err == (drillStartupError{reason: "config_unreadable"}), row.failure)
						}
						checkpointUnchanged(t, r.c, before)
					})
				}
			})
		}
	})
}
