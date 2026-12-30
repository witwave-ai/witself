//go:build linux

package trust

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// In the peer, pause only after reaching the actor's competing lock boundary.
// The pipe keeps the holder there without choosing an arbitrary sleep.
func holdUpdateSessionPeer(t *testing.T, actor, root string) {
	t.Helper()
	ctx := t.Context()
	pause := func() {
		_, err := io.WriteString(os.Stdout, "ready\n")
		requireInstallationPublishFixture(t, err)
		var signal [1]byte
		_, err = io.ReadFull(os.Stdin, signal[:])
		requireInstallationPublishFixture(t, err)
	}
	switch actor {
	case "install":
		if runtime.GOARCH != "amd64" {
			// The installer is Linux amd64 only. Exercise its shared writer
			// ownership on other Linux architectures.
			requireInstallationPublishFixture(t, withWriterSession(ctx, root, func(*writerSession) error {
				pause()
				return nil
			}))
			return
		}
		f := payloadInput(t)
		set, err := ParseComponentSet(f.set.Document)
		requireInstallationPublishFixture(t, err)
		bundle := SetBundle{Verifier: f.v, State: f.state, Set: f.set, Platform: set.Platforms[0], Archives: f.archives}
		requireInstallationPublishFixture(t, InstallGeneration(ctx, root, testInstallationID, bundle, func(Generation) error {
			pause()
			return nil
		}))
	case "starting_host", "repair":
		// The host entry and RepairFault both take H before seeking OP.
		// Neither supervisor admission nor fault settlement is needed here.
		held, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
		requireInstallationPublishFixture(t, err)
		pause()
		requireInstallationPublishFixture(t, held.Close())
	case "removal":
		removal, err := OpenRemoval(root)
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, removal.HoldRecord(ctx))
		pause()
		requireInstallationPublishFixture(t, removal.Close())
	case "registration":
		// Fresh registration retains J into Apply after releasing H.
		held, err := lockfile.AcquireExisting(ctx, filepath.Join(root, "payload"), ".handoff.lock")
		requireInstallationPublishFixture(t, err)
		pause()
		requireInstallationPublishFixture(t, held.Close())
	default:
		t.Fatal("unknown update peer")
	}
}

func startUpdateSessionPeer(t *testing.T, actor, root string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	executable, err := os.Executable()
	requireInstallationPublishFixture(t, err)
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestUpdateSessionContention$", "--", actor, root)
	home := t.TempDir()
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
	input, err := cmd.StdinPipe()
	requireInstallationPublishFixture(t, err)
	output, err := cmd.StdoutPipe()
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, cmd.Start())
	joined := false
	t.Cleanup(func() {
		if !joined {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatal("peer did not reach the actor's lock boundary")
	}
	return func() {
		t.Helper()
		_, err := io.WriteString(input, "x")
		requireInstallationPublishFixture(t, err)
		err = cmd.Wait()
		joined = true
		requireInstallationPublishFixture(t, err)
	}
}

func TestUpdateSessionContention(t *testing.T) {
	if len(os.Args) == 5 && os.Args[2] == "--" {
		holdUpdateSessionPeer(t, os.Args[3], os.Args[4])
		return
	}
	for _, actor := range []string{"install", "starting_host", "removal", "repair", "registration"} {
		t.Run(actor, func(t *testing.T) {
			ctx := t.Context()
			root := installedRoot(t)
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "run"), 0700))
			for _, name := range []string{".owner.lock", "run/operation.lock"} {
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, name), nil, 0600))
			}
			if actor != "install" || runtime.GOARCH != "amd64" {
				receipt := channelTestReceipt(root, "unmanaged")
				receipt.OwnedPaths = nil
				requireInstallationPublishFixture(t, WriteChannelReceipt(ctx, root, receipt))
			} else {
				t.Cleanup(func() {
					err := filepath.WalkDir(filepath.Join(root, "payload"), func(path string, entry fs.DirEntry, err error) error {
						if err == nil && entry.IsDir() {
							return os.Chmod(path, 0700)
						}
						return err
					})
					if err != nil {
						t.Error("restore sealed fixture directories for cleanup")
					}
				})
			}
			cell, err := localcell.New(localcell.Config{Root: root})
			requireInstallationPublishFixture(t, err)
			finish := startUpdateSessionPeer(t, actor, root)
			before := installationSnapshot(t, root)

			record, err := HoldInstallation(ctx, root)
			if actor == "removal" {
				if record != nil {
					_ = record.Close()
				}
				if err != ReasonInstallationBusy || record != nil {
					t.Fatal("update acquired the installation record held by removal")
				}
				requireUnchangedInstallation(t, root, before)
				finish()
				record, err = HoldInstallation(ctx, root)
			}
			requireInstallationPublishFixture(t, err)
			defer func() { requireInstallationPublishFixture(t, record.Close()) }()
			pair, err := cell.HoldUpdate(ctx)
			requireInstallationPublishFixture(t, err)
			defer func() { requireInstallationPublishFixture(t, pair.Close()) }()
			checkPair := func(ctx context.Context, physical string) error {
				if physical != root {
					return ReasonInstallationInvalid
				}
				return pair.RevalidatePair(ctx, root)
			}
			if actor != "removal" {
				err := WithUpdateSession(ctx, record, checkPair, testInstallationID, func(UpdateSession, TrustState) error {
					t.Fatal("update reached its callback across the actor's held fence")
					return nil
				})
				if !errors.Is(err, ReasonInstallationBusy) {
					t.Fatalf("update contention: got %v, want installation busy", err)
				}
				requireUnchangedInstallation(t, root, before)
				finish()
			}

			entered := false
			requireInstallationPublishFixture(t, WithUpdateSession(ctx, record, checkPair, testInstallationID, func(UpdateSession, TrustState) error {
				entered = true
				return nil
			}))
			if !entered {
				t.Fatal("update did not enter after the actor released its lock")
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}
