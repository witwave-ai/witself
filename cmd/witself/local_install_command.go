package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/version"
)

type localCellActions struct {
	start, register func(context.Context, string) (install.ServiceResult, error)
	repair          func(context.Context, string) install.RepairResult
	free            func(string) error
	install         func(context.Context, install.Request) (localInstallResult, error)
	status          func(context.Context, string) (install.StatusResult, error)
	save            func(context.Context, string, local.Account, string, string) error
	load            func() (*local.Config, error)
	remove          func(context.Context, install.RemoveRequest) (install.RemoveResult, error)
	deleteIf        func(string, func(local.Account) bool) error
	// updateStatus is empty until the update command ships.
	updateStatus func(ctx context.Context, root, installation string, busy bool) localStatusUpdate
}

type localStatusUpdate struct{ operation, outcome, reason, message string }

type localInstallResult struct {
	installationID, accountID, realmID, operatorID, agentID string
	admission, deadline                                     time.Time
	operatorToken, agentToken                               func() string
}

type localCellReceipt struct {
	Operation       string `json:"operation"`
	Outcome         string `json:"outcome"`
	Reason          string `json:"reason,omitempty"`
	SetReason       string `json:"set_reason,omitempty"`
	InstallationID  string `json:"installation_id,omitempty"`
	State           string `json:"state,omitempty"`
	Ready           *bool  `json:"ready,omitempty"`
	Endpoint        string `json:"endpoint,omitempty"`
	Account         string `json:"account,omitempty"`
	AccountID       string `json:"account_id,omitempty"`
	Realm           string `json:"realm,omitempty"`
	RealmID         string `json:"realm_id,omitempty"`
	OperatorID      string `json:"operator_id,omitempty"`
	Agent           string `json:"agent,omitempty"`
	AgentID         string `json:"agent_id,omitempty"`
	AdmittedAt      string `json:"admitted_at,omitempty"`
	SignInExpiresAt string `json:"sign_in_expires_at,omitempty"`
	SignIn          string `json:"sign_in,omitempty"`
	UpdateOperation string `json:"update_operation,omitempty"`
	UpdateOutcome   string `json:"update_outcome,omitempty"`
	UpdateReason    string `json:"update_reason,omitempty"`
	Message         string `json:"message,omitempty"`
	note            string // Follows any message.
}

func (r localCellReceipt) write(out io.Writer) int {
	if r.note != "" {
		r.Message = strings.TrimSpace(r.Message + " " + r.note)
	}
	if json.NewEncoder(out).Encode(r) != nil || r.Outcome != "succeeded" {
		return 1
	}
	return 0
}

func (r localCellReceipt) problem(out io.Writer, reason string) int {
	r.Reason = reason
	r.Outcome = "refused"
	switch reason {
	case "failed", "sign_in_not_saved", "sign_in_not_cleared":
		r.Outcome = "failed"
	case "busy", "cancelled":
		if r.Operation == "remove" {
			r.Outcome = "failed"
		}
	}
	switch reason {
	case "name_taken":
		r.Message = "Choose another name for --account. If an earlier installation with this name was cut off, witself account forget frees the name."
	case "sign_in_unavailable":
		r.Message = "The local Witself directory is not private, or its configuration cannot be read."
	case "already_installed":
		r.Message = "This root already holds an installation. If another witself local install is still running, wait until it ends. If nobody can sign in, get the ID with witself local status, remove it with witself local remove, then install again."
	case "unfinished":
		if r.Operation == "install" {
			r.Message = "An earlier installation or removal did not finish, or one is still running. If none is running, get its ID with witself local status, remove it with witself local remove, then install again."
		} else {
			r.Message = "Another operation on this cell did not finish, so nothing was removed."
		}
	case "unreadable":
		if r.Operation == "install" {
			r.Message = "This root cannot be used. It must be absent, or an empty directory that you own with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is. If an earlier installation of this path was interrupted before it printed an ID, and no installer is running, move this directory aside and install again."
		}
	case "failed":
		switch r.Operation {
		case "install":
			r.Message = "The root may hold an unfinished installation, or a finished one without sign-in. Get its ID with witself local status, remove it with witself local remove, then install again. If status says not_installed, no installation was completed; the directory may still hold parts of one. Use another root, or move it aside."
		case "remove":
			r.Message = "Something may already be deleted. Run the same command again."
		}
	case "sign_in_not_saved":
		r.Message = "The cell is installed, but its sign-in could not be saved. Remove it with witself local remove and this installation ID, then install again."
	case "manager_unavailable":
		r.Message = "The systemd user manager of this login cannot be reached, and a unit for this installation may exist. Run the removal from a login where systemctl --user show --property=Version works."
	case "service_binding_unreadable":
		r.Message = "The installation's record binding.json in the folder service is not a private file of this user, or it could not be read. Nothing was changed. Run this command again. If it says the same, remove the name binding.json by hand, and then run this command again."
	case "account_mismatch":
		r.Message = "The local account cannot be matched to this installation. To remove the installation and keep the account, give --account an unused name."
	case "not_installed":
		if r.Operation == "remove" {
			r.Message = "There is no installation at this root. If it was removed and its sign-in is still here, delete that with witself account forget."
		}
	case "busy", "cancelled":
		if r.Operation == "remove" && r.Message == "" {
			r.Message = "Nothing was deleted, but the service may already be stopped or unregistered. Run the same command again."
		}
	case "sign_in_not_cleared":
		r.Message = "The installation is removed, but its sign-in may still be here. Delete it with witself account forget."
	}
	return r.write(out)
}

// Start an absolute path at its volume root and a relative link at its
// containing directory. Getwd may return a logical PWD containing a symlink.
func localDirectoryBase(dir, path string) (string, string, error) {
	const sep = string(filepath.Separator)
	volume := filepath.VolumeName(path)
	if filepath.IsAbs(path) {
		return volume + sep, path[len(volume):], nil
	}
	if dir == "" || volume != "" {
		var err error
		if volume != "" {
			// A Windows drive-relative path uses that drive's current directory.
			dir, err = filepath.Abs(volume + ".")
			path = path[len(volume):]
		} else {
			dir, err = os.Getwd()
		}
		if err != nil {
			return "", "", err
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return "", "", err
		}
	}
	if strings.HasPrefix(path, sep) {
		dir = filepath.VolumeName(dir) + sep
	}
	return dir, path, nil
}

// Walk one component at a time. Cleaning the unvisited path would apply ".."
// before following a link, which can put the home on the wrong side of the root.
func localPhysicalDirectory(path string) (string, error) {
	const sep = string(filepath.Separator)
	dir, rest, err := localDirectoryBase("", filepath.FromSlash(path))
	if err != nil {
		return "", err
	}
	missing := false
	links := 0
	for rest != "" {
		var part string
		part, rest, _ = strings.Cut(rest, sep)
		switch part {
		case "", ".":
			continue
		case "..":
			if missing {
				return "", os.ErrInvalid
			}
			// Require search permission even when leaving this directory.
			if _, err := os.Stat(dir + sep + ".."); err != nil {
				return "", err
			}
			dir = filepath.Dir(dir)
			continue
		}
		next := filepath.Join(dir, part)
		if missing {
			dir = next
			continue
		}
		info, err := os.Lstat(next)
		switch {
		case errors.Is(err, os.ErrNotExist):
			dir, missing = filepath.Join(localLongNames(dir), part), true
		case err != nil:
			return "", err
		case info.Mode()&os.ModeSymlink != 0:
			links++
			if links > 40 {
				return "", os.ErrInvalid
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			dir, target, err = localDirectoryBase(dir, filepath.FromSlash(target))
			if err != nil {
				return "", err
			}
			rest = target + sep + rest
		case !info.IsDir():
			return "", os.ErrInvalid
		default:
			dir = next
		}
	}
	if missing {
		return dir, nil
	}
	return localLongNames(dir), nil
}

// localLongNames spells an existing directory without the short names, such as
// RUNNER~1, that Windows also accepts. Otherwise one directory has two paths.
func localLongNames(dir string) string {
	if runtime.GOOS == "windows" {
		if long, err := filepath.EvalSymlinks(dir); err == nil {
			return long
		}
	}
	return dir
}

func localHomeInsideInstallation(root string) (bool, error) {
	physical, err := lockfile.InstallationPhysicalPath(root)
	if errors.Is(err, lockfile.ErrUnsafe) {
		// Platforms without an installation engine still check nesting.
		physical, err = localPhysicalDirectory(root)
	}
	if err != nil {
		// Install, Status and Remove reject these paths before any mutation.
		// Preserve the sign-in checks and the engine's own refusal.
		return false, nil
	}
	home, err := local.Home()
	if err != nil {
		return false, err
	}
	nested := func(dir string) bool {
		// Absolute paths on different volumes cannot be nested.
		rel, err := filepath.Rel(physical, dir)
		return err == nil && filepath.IsLocal(rel)
	}
	// Joining a saved filename cleans ".." before any link is followed, so the
	// files are at the cleaned path and that one must resolve.
	saved, err := localPhysicalDirectory(filepath.Clean(home))
	if err != nil {
		return false, err
	}
	if nested(saved) {
		return true, nil
	}
	// Opening the directory as written follows links first. If that path cannot
	// be followed, the CLI cannot reach any files through it.
	opened, err := localPhysicalDirectory(home)
	return err == nil && nested(opened), nil
}

func (r localCellReceipt) nestedHome(out io.Writer) int {
	r.Outcome, r.Reason = "failed", string(install.RemoveForeignContent)
	r.Message = "The Witself directory (WITSELF_HOME) is inside the installation. Removing the installation would delete saved sign-ins. Move any saved sign-ins to a private directory outside the installation first. Point WITSELF_HOME outside the installation and run the command again."
	return r.write(out)
}

// localReleaseTag names the release this program belongs to, as component sets
// spell it. A build that nobody labelled belongs to none and takes the set of
// any release. Every other label has to match, so a snapshot's matches no set.
func localReleaseTag() string {
	if version.Version == "dev" {
		return ""
	}
	return "v" + version.Version
}

func localInstallCommand(ctx context.Context, args []string, a localCellActions, roots []trust.PublicKey, out io.Writer) int {
	now := time.Now().UTC()
	fs := flag.NewFlagSet("local install", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself local install --root PATH --set DIR --account NAME --expires-in DURATION")
	root := fs.String("root", "", "absolute installation path")
	dir := fs.String("set", "", "absolute component set directory")
	name := fs.String("account", "", "unused local account name")
	d := fs.Duration("expires-in", 0, "sign-in lifetime from command start, up to 24h")
	if ok, code := parseCommandFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*root) || !filepath.IsAbs(*dir) || *name == "" || *d <= 0 || *d > 24*time.Hour {
		fs.Usage()
		return 2
	}
	r := localCellReceipt{Operation: "install"}
	if !local.ValidName(*name) {
		return r.problem(out, "request_invalid")
	}
	if inside, err := localHomeInsideInstallation(*root); err != nil {
		return r.problem(out, "request_invalid")
	} else if inside {
		return r.nestedHome(out)
	}
	if err := a.free(*name); err != nil {
		if errors.Is(err, local.ErrNameTaken) {
			return r.problem(out, "name_taken")
		}
		return r.problem(out, "sign_in_unavailable")
	}
	got, err := a.install(ctx, install.Request{Root: *root, SetDir: *dir, Roots: roots, Clock: trust.Clock{Now: now, Trusted: true}, Expiry: now.Add(*d).Truncate(time.Microsecond), ReleaseTag: localReleaseTag()})
	if err != nil {
		return r.installError(out, err)
	}

	// The tokens are returned only once. Finish saving before writing anything,
	// even if the caller has cancelled or closed the output pipe.
	r.InstallationID = got.installationID
	ctx = context.WithoutCancel(ctx)
	s, err := a.status(ctx, *root)
	if err != nil || s.InstallationID != got.installationID {
		return r.problem(out, "sign_in_not_saved")
	}
	account := local.Account{ID: got.accountID, Route: &local.Route{Kind: "local", Endpoint: s.Endpoint}}
	if a.save(ctx, *name, account, got.operatorToken(), got.agentToken()) != nil {
		return r.problem(out, "sign_in_not_saved")
	}
	// Removal can finish after the first observation, even before the
	// binding exists. Only positive evidence of removal undoes the save.
	latest, err := a.status(ctx, *root)
	if errors.Is(err, install.StatusNotInstalled) || err == nil && latest.InstallationID != "" && latest.InstallationID != got.installationID {
		cfg, err := a.load()
		if err != nil {
			return r.problem(out, "sign_in_not_cleared")
		}
		current, bound := cfg.Accounts[*name]
		switch {
		case bound && reflect.DeepEqual(current, account):
			// A different account ID means our sign-in is already gone.
			var replaced bool
			err := a.deleteIf(*name, func(latest local.Account) bool {
				replaced = latest.ID != account.ID
				return reflect.DeepEqual(latest, account)
			})
			if replaced && errors.Is(err, local.ErrBindingChanged) {
				break
			}
			if err != nil {
				return r.problem(out, "sign_in_not_cleared")
			}
		case bound && current.ID == account.ID, !bound && a.free(*name) != nil:
			return r.problem(out, "sign_in_not_cleared")
		}
		r.Outcome, r.Reason = "failed", "failed"
		r.Message = "The installation was removed while this command ran, so its sign-in was deleted again."
		return r.write(out)
	}
	r.Outcome = "succeeded"
	r.Endpoint, r.Account, r.AccountID = s.Endpoint, *name, got.accountID
	r.Realm, r.RealmID, r.OperatorID = "default", got.realmID, got.operatorID
	r.Agent, r.AgentID = "default", got.agentID
	r.AdmittedAt = got.admission.UTC().Format(time.RFC3339Nano)
	r.SignInExpiresAt = got.deadline.UTC().Format(time.RFC3339Nano)
	return r.write(out)
}

func (r localCellReceipt) installError(out io.Writer, err error) int {
	var e *install.Error
	if errors.As(err, &e) {
		switch e.Reason {
		case install.SetRefused:
			switch e.SetReason {
			case trust.ReasonNoTrustRoot:
				r.Message = "This program holds no production trust root, so it cannot install."
			case install.SetUnreadable, trust.ReasonDocumentTooLarge, trust.ReasonEnvelopeTooLarge, trust.ReasonInvalidJSON,
				trust.ReasonDuplicateKey, trust.ReasonProfileViolation, trust.ReasonUnknownCritical, trust.ReasonUnknownField,
				trust.ReasonInvalidDocument, trust.ReasonWrongKind, trust.ReasonWrongAlgorithm, trust.ReasonInvalidKey,
				trust.ReasonInvalidEncoding, trust.ReasonSignatureLength, trust.ReasonSignatureCount, trust.ReasonSignatureInvalid,
				trust.ReasonUnknownKey, trust.ReasonRevokedKey, trust.ReasonWrongSigner, trust.ReasonStateInvalid,
				trust.ReasonStateIO, trust.ReasonSequence, trust.ReasonReplay, trust.ReasonRollbackDenied, trust.ReasonWrongTag,
				trust.ReasonWrongPlatform, trust.ReasonSchema, trust.ReasonPostgreSQL, trust.ReasonExtensions, trust.ReasonRoles,
				trust.ReasonPath, trust.ReasonInventory, trust.ReasonMode, trust.ReasonNotInstalled, trust.ReasonMixedSet,
				trust.ReasonExpired, trust.ReasonNotYetValid, trust.ReasonUnknownClock:
			default:
				return r.problem(out, "failed")
			}
			r.SetReason = string(e.SetReason)
		case install.RequestInvalid:
			if e.RootTooLong {
				r.Message = fmt.Sprintf("The installation path is too long: it can have at most %d bytes after links are resolved.", install.MaxRootBytes)
			}
		case install.Unsupported, install.ArchiveRefused, install.PrerequisiteMissing,
			install.AlreadyInstalled, install.Unreadable, install.Unfinished, install.Busy, install.Cancelled, install.Failed:
		default:
			return r.problem(out, "failed")
		}
		return r.problem(out, string(e.Reason))
	}
	return r.problem(out, "failed")
}

func localStatusCommand(ctx context.Context, args []string, a localCellActions, _ []trust.PublicKey, out io.Writer) int {
	fs := flag.NewFlagSet("local status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself local status --root PATH")
	root := fs.String("root", "", "absolute installation path")
	if ok, code := parseCommandFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*root) {
		fs.Usage()
		return 2
	}
	r := localCellReceipt{Operation: "status"}
	s, err := a.status(ctx, *root)
	if a.updateStatus != nil && (err == nil || errors.Is(err, install.StatusUnreadable)) {
		last := a.updateStatus(ctx, *root, s.InstallationID, s.State == "busy")
		r.UpdateOperation, r.UpdateOutcome, r.UpdateReason, r.note = last.operation, last.outcome, last.reason, last.message
	}
	if err != nil {
		return r.statusError(out, err)
	}
	r.Outcome = "succeeded"
	r.InstallationID, r.State, r.Ready, r.Endpoint = s.InstallationID, s.State, &s.Ready, s.Endpoint
	if s.State == "faulted" {
		r.Message = localFaultAdvice(install.RepairSupported)
	}
	return r.write(out)
}

func (r localCellReceipt) statusError(out io.Writer, err error) int {
	var reason install.StatusReason
	if errors.As(err, &reason) {
		switch reason {
		case install.StatusNotInstalled, install.StatusUnsupported, install.StatusRequestInvalid, install.StatusUnreadable, install.StatusCancelled:
			// A cancelled observation precedes any attempt to stop the service.
			r.Outcome = "refused"
			r.Reason = string(reason)
			if reason == install.StatusNotInstalled {
				return r.problem(out, r.Reason)
			}
			return r.write(out)
		}
	}
	return r.problem(out, "failed")
}

func localRemoveCommand(ctx context.Context, args []string, a localCellActions, _ []trust.PublicKey, out io.Writer) int {
	fs := flag.NewFlagSet("local remove", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself local remove --root PATH --installation-id ID --account NAME\nRemoves the cell and its checkpoints. Run on the same host and in the same login.")
	root := fs.String("root", "", "absolute installation path")
	id := fs.String("installation-id", "", "installation ID from local status")
	name := fs.String("account", "", "local account name")
	if ok, code := parseCommandFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*root) || *id == "" || *name == "" {
		fs.Usage()
		return 2
	}
	r := localCellReceipt{Operation: "remove"}
	if !local.ValidName(*name) {
		return r.problem(out, "request_invalid")
	}
	if inside, err := localHomeInsideInstallation(*root); err != nil {
		return r.problem(out, "request_invalid")
	} else if inside {
		return r.nestedHome(out)
	}
	cfg, err := a.load()
	if err != nil {
		return r.problem(out, "sign_in_unavailable")
	}
	before, bound := cfg.Accounts[*name]
	s, err := a.status(ctx, *root)
	if err != nil {
		return r.statusError(out, err)
	}
	if s.InstallationID != *id {
		return r.problem(out, "other_installation")
	}
	if bound && (before.Route == nil ||
		s.AccountID != "" && before.ID != s.AccountID ||
		s.AccountID == "" && s.Endpoint != "" && before.Route.Endpoint != s.Endpoint) {
		return r.problem(out, "account_mismatch")
	}
	if os.Setenv("WITSELF_RUNTIME", "local") != nil {
		return r.problem(out, "failed")
	}
	got, err := a.remove(ctx, install.RemoveRequest{Root: *root, InstallationID: *id})
	if err != nil {
		var reason install.RemoveReason
		if errors.As(err, &reason) {
			if reason == install.RemoveServiceConflict || reason == install.RemoveFailed {
				r.note = got.DirectoryAdvice.Message()
			}
			if reason == install.RemoveBusy {
				switch {
				case got.HostRunning && s.State == "faulted" && install.RepairSupported:
					// The earlier status may be out of date, so ask for a new one.
					r.Message = localRemoveFaultAdvice
				case got.HostRunning:
					r.Message = "This installation is running. Stop it with Ctrl-C in its terminal or through its service manager before removing it."
				case got.HostLockMissing:
					r.Message = "The host lock file is missing. Retry removal from a login where the systemd user manager is available."
				case got.RecordLockMissing:
					r.Message = "The host lock file is missing and the service descriptor is gone, so removal cannot rule out a running host. Nothing was deleted."
				case got.ProcessRunning:
					r.Message = "A process of this installation is still running. Start it with witself local start, stop it with Ctrl-C, then remove it."
					if got.ManagerCanStop {
						r.Message += " If it cannot be started, run the removal from a login where the systemd user manager is available."
					}
				case got.ProcessUnverified:
					r.Message = "A process with a number this installation recorded is running, but it cannot be identified as this installation's. Check that process before removing."
				case got.BindingUnusable && install.RepairSupported:
					r.Message = localRemoveBindingRepairAdvice
				case got.BindingUnusable:
					r.Message = localRemoveBindingAdvice
				}
			}
			switch reason {
			case install.RemoveUnsupported, install.RemoveRequestInvalid, install.RemoveNotInstalled, install.RemoveOtherInstallation,
				install.RemoveForeignContent, install.RemoveUnreadable, install.RemoveUnfinished, install.RemoveManagerUnavailable,
				install.RemoveBindingUnreadable, install.RemoveServiceConflict, install.RemoveBusy, install.RemoveCancelled, install.RemoveFailed:
				return r.problem(out, string(reason))
			}
		}
		return r.problem(out, "failed")
	}
	r.Outcome = "succeeded"
	if got.Offline {
		r.note = localRemoveOfflineNote(*id)
	}
	// A port can be reused. Prefer the ID observed during removal if present.
	accountID := cmp.Or(got.AccountID, s.AccountID)
	if bound && accountID == "" {
		r.SignIn = "kept"
		r.Message = "The cell could no longer name its account, so the sign-in was kept. If it was this installation's, delete it with witself account forget."
		return r.write(out)
	}
	cfg, err = a.load()
	if err != nil {
		return r.problem(out, "sign_in_not_cleared")
	}
	after, exists := cfg.Accounts[*name]
	switch {
	case !exists && errors.Is(a.free(*name), local.ErrNameTaken):
		r.SignIn = "kept"
		r.Message = "Token files without a local account are still here under this name. If you do not need them, delete them with witself account forget."
	case !exists:
		r.SignIn = "absent"
		r.Message = "No local account has this name. If the sign-in was saved under another name, delete it with witself account forget."
	case bound && after.ID == accountID && reflect.DeepEqual(before, after):
		err := a.deleteIf(*name, func(latest local.Account) bool {
			return reflect.DeepEqual(latest, before)
		})
		if err == nil {
			r.SignIn = "cleared"
			break
		}
		if !errors.Is(err, local.ErrBindingChanged) {
			return r.problem(out, "sign_in_not_cleared")
		}
		fallthrough
	default:
		r.SignIn = "kept"
		r.Message = "The local account was kept: it changed while the removal ran, or it is not this installation's."
	}
	return r.write(out)
}

// localRemoveFaultAdvice leaves ending the host to repair, which reads the
// registration record first.
const localRemoveFaultAdvice = "A service host of this installation is still running, and the cell had a fault when this removal began. " +
	"Check it with witself local status. If it still shows faulted, run witself local repair, which explains how to end the host. Then run witself local remove again."

// A removal gives one of these while a process with the number recorded for
// PostgreSQL lives and no usable record names the programs that stop it. If no
// PostgreSQL of the installation remains, the removal needs no programs, so
// ending it by hand is a way out that needs no other command. The number can
// belong to another program by now, so both texts say to make sure first.
const (
	localRemoveBindingRepairAdvice = "PostgreSQL of this installation may still be running. The record binding.json is missing or damaged. It is one of the records removal uses to choose the programs that stop PostgreSQL. Nothing was changed. Run witself local repair, then run this command again. If this command then says the same, make sure that the PostgreSQL process is this installation's, end it by hand, and then run this command again."
	localRemoveBindingAdvice       = "PostgreSQL of this installation may still be running. The record binding.json is missing or damaged. It is one of the records removal uses to choose the programs that stop PostgreSQL. Nothing was changed. Make sure that the PostgreSQL process is this installation's, end it by hand, and then run this command again."
)

// Without the manager, removal sees only the unit folders this login searches.
func localRemoveOfflineNote(id string) string {
	return "The systemd user manager could not be reached, so removal checked only the unit folders this login searches. " +
		"A unit registered from a configuration folder this login does not search would stay behind. It cannot start this or another installation. " +
		"To remove it, run systemctl --user disable witself-cell-" + id + ".service and delete its unit file."
}

var localServiceMessages = map[install.ServiceReason]string{
	install.ServiceUnsupported: "", install.ServiceRequestInvalid: "", install.ServiceNotInstalled: "",
	install.ServiceUnreadable: "", install.ServiceCancelled: "", install.ServiceFailed: "",
	install.ServiceUnfinished:          "Installation, removal or update is unfinished. Check witself local status.",
	install.ServiceBusy:                "The installation is busy. If a foreground host is running, end it before trying again.",
	install.ServiceConflict:            "The service or its program could not be matched to this installation.",
	install.ServiceStateRefused:        "The service cannot enter the running state.",
	install.ServiceManagerUnavailable:  "The systemd user manager is unavailable. You can run witself local start in the foreground. You can remove a cell without the manager if it was never registered or its unit files are gone.",
	install.ServiceRegistrationFailed:  "Registration could not be confirmed. The unit may already exist.",
	install.ServiceExecFailed:          "The service host could not be launched.",
	install.ServiceRegisteredUnhealthy: "Witself could not confirm the host's health.",
	install.ServiceStatusUnavailable:   "The unit is registered, but the current endpoint could not be confirmed. Check witself local status before signing in.",
}

// localLaunchFaultAdvice follows the message of a launch that a fault ended.
const localLaunchFaultAdvice = " The service has a fault. When no service host is running, clear it with witself local repair and the same --root. " +
	"If a host is still running, that command explains how to end it. Then run this command again."

const localLaunchRepairAdvice = " If the cell is stopped, witself local repair with the same --root may fix this. Then run this command again."

// These stand in place of the usual advice while an update is open.
const (
	localServiceUpdateLook = "An update of this installation is not finished. Check witself local status with the same --root. It says how far the update came and what can be done."
	localServiceUpdateRun  = " To finish the update or to take it back, run witself local update apply with the same --root and without --set"
	localServiceUpdateBusy = "An update of this installation is not finished, and another program is using the installation now. " +
		"It can be the update itself, or a service host that finishes it. Check witself local status with the same --root. " +
		"If that no longer says busy and the cell does not run, run this command again."
)

// localServiceUpdateAdvice names no command beside a held update: only the
// person's consent ends that one, and status prints the line for it.
func localServiceUpdateAdvice(got install.ServiceResult) string {
	switch {
	case got.UpdateHeld:
		return localServiceUpdateLook
	case got.UpdateProgram != "":
		return localServiceUpdateLook + localServiceUpdateRun + ", with the witself program of " + got.UpdateProgram +
			", because this program cannot read a record of the update."
	}
	return localServiceUpdateLook + localServiceUpdateRun + "."
}

func localServiceMessage(verb string, reason install.ServiceReason, got install.ServiceResult, message string) string {
	if verb == "register" && reason == install.ServiceConflict {
		if advice := got.DirectoryAdvice.Message(); advice != "" {
			return advice
		}
	}
	if got.UpdateOpen {
		switch reason {
		case install.ServiceUnfinished:
			return localServiceUpdateAdvice(got)
		case install.ServiceRegisteredUnhealthy:
			return message + " " + localServiceUpdateAdvice(got)
		case install.ServiceBusy:
			return localServiceUpdateBusy
		}
	}
	if got.Faulted {
		if reason == install.ServiceStateRefused || reason == install.ServiceRegisteredUnhealthy {
			return message + localLaunchFaultAdvice
		}
		return message
	}
	if reason == install.ServiceExecFailed || reason == install.ServiceRegisteredUnhealthy ||
		reason == install.ServiceConflict && (got.DescriptorKind == install.ServiceDescriptorCut || got.DescriptorKind == install.ServiceDescriptorNone) {
		message += localLaunchRepairAdvice
	}
	return message
}

func localServiceCommand(verb string, args []string, a localCellActions, out io.Writer) int {
	fs := flag.NewFlagSet("local "+verb, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself local "+verb+" --root PATH")
	var root string
	var seen bool
	fs.Func("root", "absolute installation path", func(path string) error {
		if seen {
			return errors.New("supply --root only once")
		}
		root, seen = path, true
		return nil
	})
	if ok, code := parseCommandFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !filepath.IsAbs(root) {
		fs.Usage()
		return 2
	}
	ctx, stop := localServiceContext()
	defer stop()
	r := localCellReceipt{Operation: verb, Outcome: "failed"}
	if os.Setenv("WITSELF_RUNTIME", "local") != nil {
		return r.problem(out, "failed")
	}
	call := a.start
	if verb == "register" {
		call = a.register
	}
	got, err := call(ctx, root)
	r.InstallationID = got.InstallationID
	// A successful foreground exec never returns to the command.
	if err != nil || verb == "start" {
		var reason install.ServiceReason
		if !errors.As(err, &reason) {
			reason = install.ServiceFailed
		}
		message, ok := localServiceMessages[reason]
		if !ok {
			reason = install.ServiceFailed
		}
		if reason != install.ServiceFailed && !got.MayHaveChanged {
			r.Outcome = "refused"
		}
		r.Reason, r.Message = string(reason), localServiceMessage(verb, reason, got, message)
		return r.write(out)
	}
	ready := true
	r.Outcome, r.State, r.Ready, r.Endpoint = "succeeded", "running", &ready, got.Endpoint
	r.Message = "The unit is registered and healthy."
	if got.AlreadyHealthy {
		r.Message = "The unit was already registered and healthy."
	}
	r.Message += " The saved route was not changed. Before using this account, compare witself account route show NAME with this endpoint. If different, run witself account route set --local-endpoint URL NAME with this endpoint."
	return r.write(out)
}
