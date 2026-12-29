package install

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/store"
)

// Install validates everything before creation. After creation no failure
// can give the caller provisional credentials or permission to remove a root.
func Install(ctx context.Context, r Request) (Result, error) {
	return install(ctx, r, prerequisites{glibcVersion, os.Geteuid, freeBytes})
}

func install(ctx context.Context, r Request, host prerequisites) (Result, error) {
	if ctx.Err() != nil {
		return Result{}, &Error{Reason: Cancelled}
	}
	root, err := lockfile.InstallationPhysicalPath(r.Root)
	if err != nil && filepath.IsAbs(r.Root) && filepath.Clean(r.Root) == r.Root {
		if info, statErr := os.Lstat(r.Root); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return Result{}, &Error{Reason: Unreadable}
		}
	}
	// initdb passes the physical data directory through a double-quoted shell argument.
	if err != nil || strings.ContainsAny(root, "$`\"\\") || strings.IndexFunc(root, unicode.IsControl) >= 0 {
		return Result{}, &Error{Reason: RequestInvalid}
	}
	if len(root) > MaxRootBytes {
		return Result{}, &Error{Reason: RequestInvalid, RootTooLong: true}
	}
	r.Root = root
	location, refusal := inspectRoot(ctx, root)
	if refusal != nil {
		return Result{}, refusal
	}
	bundle, refusal := preflight(ctx, r, location, host)
	if ctx.Err() != nil {
		return Result{}, &Error{Reason: Cancelled}
	}
	if refusal != nil {
		return Result{}, refusal
	}

	installationID, err := id.New("lc")
	if err != nil {
		return Result{}, &Error{Reason: RequestInvalid}
	}
	if err = trust.CreateInstallation(ctx, root, installationID); err != nil {
		switch err {
		case trust.ReasonStateIO:
			return Result{}, &Error{Reason: Cancelled}
		case trust.ReasonInstallationInvalid:
			if next, refusal := inspectRoot(ctx, root); next == location || refusal != nil && refusal.Reason == RequestInvalid {
				return Result{}, &Error{Reason: RequestInvalid}
			}
			return Result{}, &Error{Reason: Busy}
		default:
			return Result{}, &Error{Reason: Failed}
		}
	}
	var owner store.FirstOwner
	err = trust.InstallGeneration(ctx, root, installationID, bundle, func(g trust.Generation) error {
		cfg, err := configuration(root, g)
		if err != nil {
			return err
		}
		cell, err := localcell.New(cfg)
		if err != nil {
			return err
		}
		return cell.Install(ctx, localcell.InstallOptions{ManagedPrincipals: true, InstallationID: installationID, FirstOwner: func(ctx context.Context, tx pgx.Tx) error {
			var err error
			owner, err = store.CreateFirstOwner(ctx, tx, r.Expiry)
			return err
		}})
	})
	if err != nil {
		return Result{}, &Error{Reason: Failed}
	}
	return Result{InstallationID: installationID, AccountID: owner.AccountID, RealmID: owner.RealmID, OperatorID: owner.OperatorID, AgentID: owner.AgentID, Window: owner.Window, OperatorToken: owner.OperatorToken, AgentToken: owner.AgentToken}, nil
}

func configuration(root string, g trust.Generation) (localcell.Config, error) {
	layout, err := hostentry.Map(root, g)
	layout.Config.Timeout = time.Minute
	return layout.Config, err
}

// inspectRoot returns the directory whose filesystem will hold the payload.
// Never acquire a creating lock, resume a journal or treat foreign data as ours.
func inspectRoot(ctx context.Context, root string) (string, *Error) {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		parent := filepath.Dir(root)
		if info, err := os.Lstat(parent); err != nil || !info.IsDir() {
			return "", &Error{Reason: RequestInvalid}
		}
		return parent, nil
	}
	unreadable := &Error{Reason: Unreadable}
	if err != nil || info.Mode() != os.ModeDir|0700 {
		return "", unreadable
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return "", unreadable
	}
	dir, err := os.Open(root)
	if err != nil {
		return "", unreadable
	}
	_, readErr := dir.Readdirnames(1)
	if dir.Close() != nil {
		return "", unreadable
	}
	if readErr == io.EOF {
		return root, nil
	}
	if readErr != nil {
		return "", unreadable
	}
	record, err := trust.OpenRemoval(root)
	if err != nil {
		return "", unreadable
	}
	installationID := record.ID()
	checkErr := record.Check()
	if record.Close() != nil || checkErr != nil {
		return "", unreadable
	}
	cell, err := localcell.New(localcell.Config{Root: root})
	if err != nil {
		return "", unreadable
	}
	state, err := cell.Inspect(ctx)
	if ctx.Err() != nil {
		return "", &Error{Reason: Cancelled}
	}
	if err != nil || state.Manifest != nil && state.Manifest.InstallationID != installationID {
		return "", unreadable
	}
	// Creation can stop before a manifest and removal can leave only the marker.
	if _, err := trust.ReadInstallationTrust(root); err != nil {
		if _, statErr := os.Lstat(filepath.Join(root, "trust", "trust-state.json")); state.Manifest != nil || !errors.Is(statErr, os.ErrNotExist) {
			return "", unreadable
		}
	}
	if state.Manifest != nil && state.Manifest.Installed && (state.Interrupted == nil || state.Interrupted.Operation != "install") {
		return "", &Error{Reason: AlreadyInstalled}
	}
	// Before the first manifest, even a live installer can look unfinished.
	// A locked read of an existing manifest may span final publication.
	if state.Manifest != nil && state.Locked {
		return "", &Error{Reason: Busy}
	}
	return "", &Error{Reason: Unfinished}
}

func preflight(ctx context.Context, r Request, location string, host prerequisites) (trust.SetBundle, *Error) {
	var empty trust.SetBundle
	expiry := r.Expiry.UTC()
	if expiry.Nanosecond()%1000 != 0 || expiry.Year() < 2000 || expiry.Year() > 9999 || !expiry.After(r.Clock.Now) || !expiry.After(time.Now()) {
		return empty, &Error{Reason: RequestInvalid}
	}
	if len(r.Roots) == 0 {
		return empty, &Error{Reason: SetRefused, SetReason: trust.ReasonNoTrustRoot}
	}
	if info, err := os.Lstat(r.SetDir); err != nil || !info.IsDir() {
		return empty, &Error{Reason: SetRefused, SetReason: SetUnreadable}
	}
	b, err := trust.ReadSetDirectory(r.SetDir, "", r.Roots, r.Clock, r.ReleaseTag, "linux", "amd64", true)
	if err != nil {
		var reason trust.Reason
		if !errors.As(err, &reason) {
			reason = SetUnreadable
		}
		return empty, &Error{Reason: SetRefused, SetReason: reason}
	}
	if len(b.Platform.Components) != 5 {
		return empty, &Error{Reason: SetRefused, SetReason: trust.ReasonRoles}
	}
	if b.Manifest.ReleaseSequence > math.MaxInt64 {
		return empty, &Error{Reason: SetRefused, SetReason: trust.ReasonSequence}
	}
	for _, c := range b.Platform.Components {
		archive, inventory, err := trust.InspectArchive(ctx, b.Archives[c.Role], c.Archive.Format)
		if err != nil || archive != c.Archive || !slices.Equal(inventory, c.Inventory) {
			return empty, &Error{Reason: ArchiveRefused}
		}
	}
	g, err := b.GenerationMetadata()
	if err != nil {
		return empty, &Error{Reason: SetRefused, SetReason: trust.ReasonRoles}
	}
	if _, err := configuration(r.Root, g); err != nil {
		return empty, &Error{Reason: SetRefused, SetReason: trust.ReasonRoles}
	}
	if !glibcAtLeast(host.glibc(ctx), b.Platform.GlibcFloor) {
		return empty, &Error{Reason: PrerequisiteMissing}
	}
	if host.uid() == 0 || host.free(location) < 2*g.InventoryBytes+(1<<30) {
		return empty, &Error{Reason: PrerequisiteMissing}
	}
	return b, nil
}

type prerequisites struct {
	glibc func(context.Context) string
	uid   func() int
	free  func(string) uint64
}

func glibcVersion(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/getconf", "GNU_LIBC_VERSION")
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	version, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "glibc ")
	if !ok {
		return ""
	}
	return version
}

func glibcAtLeast(have, floor string) bool {
	major, minor, ok := strings.Cut(have, ".")
	if !ok {
		return false
	}
	a, err1 := strconv.ParseUint(major, 10, 32)
	b, err2 := strconv.ParseUint(minor, 10, 32)
	// The signed Linux floor is always 2.NN.
	minMinor, err3 := strconv.ParseUint(strings.TrimPrefix(floor, "2."), 10, 32)
	return err1 == nil && err2 == nil && err3 == nil && (a > 2 || a == 2 && b >= minMinor)
}

func freeBytes(path string) uint64 {
	var fs syscall.Statfs_t
	if syscall.Statfs(path, &fs) != nil {
		return 0
	}
	return availableBytes(fs)
}

func availableBytes(fs syscall.Statfs_t) uint64 {
	unit := fs.Frsize
	if unit == 0 {
		unit = fs.Bsize
	}
	if unit <= 0 {
		return 0
	}
	if fs.Bavail > math.MaxUint64/uint64(unit) {
		return math.MaxUint64
	}
	return fs.Bavail * uint64(unit)
}
