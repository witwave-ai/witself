//go:build unix

package trust

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const managedCrashChild = "managed-publication-child"
const managedCrashReady byte = 'R'

type managedCrashCut struct {
	label string
	point managedPublicationPoint
}

var managedCrashCuts = []managedCrashCut{
	{"after-create", managedCreated},
	{"after-source-sync", managedSourceSynced},
	{"before-rename", managedRenameReady},
	{"after-rename", managedRenamed},
	{"after-recovery-observation", 0},
}

func TestManagedPublicationCrash(t *testing.T) {
	if len(os.Args) > 3 && os.Args[2] == "--" && os.Args[3] == managedCrashChild {
		runManagedCrashChild(t)
		return
	}
	for _, d := range managedTestDestinations {
		t.Run(d.label, func(t *testing.T) {
			for _, cut := range managedCrashCuts[:len(managedCrashCuts)-1] {
				t.Run(cut.label, func(t *testing.T) {
					testManagedCrashRecovery(t, d, cut)
				})
			}
		})
	}
}

func readManagedCrashChange(t *testing.T, root string) managedPublicationChange {
	t.Helper()
	previous, err := os.ReadFile(filepath.Join(root, "request-previous"))
	managedTestOK(t, err)
	next, err := os.ReadFile(filepath.Join(root, "request-next"))
	managedTestOK(t, err)
	if string(previous) != managedTestPrevious || string(next) != managedTestNext {
		t.Fatal("durable synthetic request did not validate")
	}
	return managedPublicationChange{previous: previous, next: next}
}

func testManagedCrashRecovery(t *testing.T, d managedTestDestination, cut managedCrashCut) {
	t.Helper()
	root, verifyEvidence := managedTestFixture(t, d)
	previousRequest := filepath.Join(root, "request-previous")
	nextRequest := filepath.Join(root, "request-next")
	managedTestWrite(t, previousRequest, managedTestPrevious)
	managedTestWrite(t, nextRequest, managedTestNext)
	previousRequestID, nextRequestID := managedTestStat(t, previousRequest), managedTestStat(t, nextRequest)
	named := filepath.Join(root, d.dir, d.name)
	pending := filepath.Join(root, d.dir, d.pending)
	prior := managedTestStat(t, named)
	managedTestMissing(t, pending)
	renamed := cut.point == managedRenamed
	cutBytes := managedTestNext
	if cut.point == managedCreated {
		cutBytes = ""
	}

	var first os.FileInfo
	killManagedCrashChild(t, root, d, cut.label, func() {
		if renamed {
			first = managedTestFile(t, named, managedTestNext, nil)
			if os.SameFile(prior, first) {
				t.Fatal("commit replaced no inode")
			}
			managedTestMissing(t, pending)
		} else {
			managedTestFile(t, named, managedTestPrevious, prior)
			first = managedTestFile(t, pending, cutBytes, nil)
		}
	})
	verifyEvidence()
	if renamed {
		managedTestFile(t, named, managedTestNext, first)
		managedTestMissing(t, pending)
		killManagedCrashChild(t, root, d, "after-recovery-observation", func() {
			managedTestFile(t, named, managedTestNext, first)
			managedTestMissing(t, pending)
		})
		verifyEvidence()
		fresh := d.open(t, root)
		managedTestPublish(t, fresh, readManagedCrashChange(t, root), managedPublicationProbe{
			at: func(managedPublicationPoint) error {
				t.Fatal("fresh recovery attempted to replace the exact result")
				return nil
			},
		}, managedPublished, nil)
		managedTestFile(t, named, managedTestNext, first)
	} else {
		managedTestFile(t, named, managedTestPrevious, prior)
		managedTestFile(t, pending, cutBytes, first)
		// Holding a read descriptor gives the inode comparison a lifetime
		// witness. The next writer derives its request from its own reads.
		firstHandle, err := os.Open(pending)
		managedTestOK(t, err)
		defer func() { managedTestOK(t, firstHandle.Close()) }()
		var second os.FileInfo
		killManagedCrashChild(t, root, d, "after-create", func() {
			managedTestFile(t, named, managedTestPrevious, prior)
			second = managedTestFile(t, pending, "", nil)
			if os.SameFile(first, second) {
				t.Fatal("interrupted recovery resumed an abandoned inode")
			}
		})
		verifyEvidence()
		managedTestFile(t, named, managedTestPrevious, prior)
		managedTestFile(t, pending, "", second)
		secondHandle, err := os.Open(pending)
		managedTestOK(t, err)
		defer func() { managedTestOK(t, secondHandle.Close()) }()
		fresh := d.open(t, root)
		var latest os.FileInfo
		managedTestPublish(t, fresh, readManagedCrashChange(t, root), managedPublicationProbe{
			at: func(point managedPublicationPoint) error {
				if point == managedCreated {
					latest = managedTestFile(t, pending, "", nil)
					if os.SameFile(first, latest) || os.SameFile(second, latest) {
						t.Fatal("fresh publication reused an abandoned inode")
					}
				}
				return nil
			},
		}, managedPublished, nil)
		if latest == nil {
			t.Fatal("fresh publication did not witness creation")
		}
		managedTestFile(t, named, managedTestNext, latest)
	}
	managedTestMissing(t, pending)
	managedTestFile(t, previousRequest, managedTestPrevious, previousRequestID)
	managedTestFile(t, nextRequest, managedTestNext, nextRequestID)
	verifyEvidence()
}

func killManagedCrashChild(t *testing.T, root string, d managedTestDestination, cut string, witness func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	self, err := os.Executable()
	managedTestOK(t, err)
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestManagedPublicationCrash$", "--", managedCrashChild, root, d.label, cut)
	cmd.Env = []string{}
	input, err := cmd.StdinPipe()
	managedTestOK(t, err)
	defer func() { _ = input.Close() }()
	output, err := cmd.StdoutPipe()
	managedTestOK(t, err)
	defer func() { _ = output.Close() }()
	managedTestOK(t, cmd.Start())
	joined := false
	defer func() {
		if !joined {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()

	var signal [1]byte
	if _, err := io.ReadFull(output, signal[:]); err != nil || signal[0] != managedCrashReady {
		t.Fatal("owned child did not reach the requested checkpoint")
	}
	witness()
	if ctx.Err() != nil {
		t.Fatal("owned child exceeded its deadline before termination")
	}
	managedTestOK(t, cmd.Process.Kill())
	err = cmd.Wait()
	joined = true
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal("owned child was not joined with a signal status")
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL || ctx.Err() != nil {
		t.Fatal("owned child termination was not witnessed as SIGKILL")
	}
}

func runManagedCrashChild(t *testing.T) {
	t.Helper()
	if len(os.Args) != 7 {
		t.Fatal("invalid child argument count")
	}
	root, label, phase := os.Args[4], os.Args[5], os.Args[6]
	var destination managedTestDestination
	for _, d := range managedTestDestinations {
		if label == d.label {
			destination = d
			break
		}
	}
	if destination.record == 0 {
		t.Fatal("invalid child destination")
	}
	var cut managedCrashCut
	for _, candidate := range managedCrashCuts {
		if phase == candidate.label {
			cut = candidate
			break
		}
	}
	if cut.label == "" {
		t.Fatal("invalid child checkpoint")
	}
	target := destination.open(t, root)
	change := readManagedCrashChange(t, root)
	var created os.FileInfo
	probe := managedPublicationProbe{at: func(point managedPublicationPoint) error {
		if cut.point == 0 {
			t.Fatal("recovery tried to replace the exact result")
		}
		if point == managedCreated {
			created = managedTestFile(t, filepath.Join(root, destination.dir, destination.pending), "", nil)
		}
		if point == managedRenamed {
			if created == nil {
				t.Fatal("rename had no creation witness")
			}
			managedTestFile(t, filepath.Join(root, destination.dir, destination.name), managedTestNext, created)
		}
		if point == cut.point {
			signalManagedCrashReady(t)
		}
		return nil
	}}
	outcome, _, err := target.publish(change, probe, false)
	if cut.point == 0 && outcome == managedPublished && err == nil {
		signalManagedCrashReady(t)
	}
	t.Fatalf("child returned from its checkpoint path with outcome %d and error %v", outcome, err)
}

func signalManagedCrashReady(t *testing.T) {
	t.Helper()
	n, err := os.Stdout.Write([]byte{managedCrashReady})
	if err != nil || n != 1 {
		t.Fatal("checkpoint marker failed")
	}
	var release [1]byte
	_, _ = io.ReadFull(os.Stdin, release[:])
	t.Fatal("checkpoint released before verified termination")
}
