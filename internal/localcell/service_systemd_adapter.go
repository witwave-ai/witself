//go:build !windows

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"
)

// Resolve the same config search path as a user manager. HOME is optional: a
// stripped child environment can still resolve its passwd home. An explicit XDG
// config directory must be absolute; never silently register in another place.
func systemdUserDirectories(userHome, passwdHome func() (string, error), configHome string) (home, base, unitDir string) {
	home, err := userHome()
	if err != nil || !filepath.IsAbs(home) {
		home, err = passwdHome()
	}
	if err != nil || !filepath.IsAbs(home) {
		return "", "", ""
	}
	home = filepath.Clean(home)
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	if !filepath.IsAbs(configHome) {
		return home, "", ""
	}
	configHome = filepath.Clean(configHome)
	unitDir = filepath.Join(configHome, "systemd", "user")
	rel, err := filepath.Rel(home, configHome)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return home, home, unitDir
	}
	// For a separate XDG config tree, validate from its nearest existing parent.
	// capability will refuse an unsafe, unowned or unwritable anchor.
	base = configHome
	for {
		if _, err := os.Lstat(base); err == nil {
			resolved, err := filepath.EvalSymlinks(base)
			if err != nil || resolved != base {
				return home, "", ""
			}
			return home, base, unitDir
		} else if !errors.Is(err, os.ErrNotExist) {
			return home, "", ""
		}
		parent := filepath.Dir(base)
		if parent == base {
			return home, "", ""
		}
		base = parent
	}
}

type systemdUserAdapter struct {
	drain                                             func(context.Context, ServiceDescriptor) error
	uid, home, runtimeDir, unitDir, systemctl, busctl string
	unitBase                                          string
	homeNamed, configNamed                            bool // HOME and XDG_CONFIG_HOME hold the exact paths in use.
	command                                           serviceManagerCommand
	owned                                             func(string, os.FileInfo) bool
	accessible                                        func(string, bool) bool
	inspectFile                                       func(string) (os.FileInfo, error)
	removeFile                                        func(string) error
	writeUnit                                         func(*os.File, []byte) error
	syncDir                                           func(string) error
	openDirForSync                                    func(string) (*os.File, error)
	beforeStartEffect                                 func(string) // Fixture boundary immediately before the held reads.
	unavailable                                       bool
}

// resolveDirectories also records whether each variable names its directory
// exactly. A fallback home or a cleaned path can differ from what a shell
// reaches through the same variable. Keep only that answer, not the spelling.
func (a *systemdUserAdapter) resolveDirectories(userHome, passwdHome func() (string, error), configHome string) {
	var named string
	a.home, a.unitBase, a.unitDir = systemdUserDirectories(func() (string, error) {
		home, err := userHome()
		if err == nil {
			named = home
		}
		return home, err
	}, passwdHome, configHome)
	a.homeNamed = filepath.IsAbs(named) && named == a.home
	a.configNamed = filepath.IsAbs(configHome) && configHome == filepath.Dir(filepath.Dir(a.unitDir))
}

func (a *systemdUserAdapter) lstat(path string) (os.FileInfo, error) {
	if a.inspectFile != nil {
		return a.inspectFile(path)
	}
	return os.Lstat(path)
}

func (a *systemdUserAdapter) sync(path string) error {
	if a.syncDir != nil {
		return a.syncDir(path)
	}
	return syncDirectory(path)
}

func (a *systemdUserAdapter) openSyncDirectory(path string, existing bool) (*os.File, error) {
	open := a.openDirForSync
	if open == nil {
		open = os.Open
	}
	dir, err := open(path + string(filepath.Separator) + ".")
	if err != nil && (!existing || !errors.Is(err, os.ErrPermission)) {
		return nil, errors.New("cannot open local cell directory for sync")
	}
	return dir, nil
}

func (a *systemdUserAdapter) capability(ctx context.Context) error {
	return a.capabilityForRoot(ctx, "")
}

func (a *systemdUserAdapter) capabilityForRoot(ctx context.Context, root string) error {
	// Plan creates nothing and does not probe daemon-reload/enable permission;
	// failures of those operations are registration failures during Apply.
	if err := a.localCapability(root); err != nil {
		return err
	}
	if err := a.inspectDirectories(false); err != nil {
		return err
	}
	if _, err := a.command(ctx, a.systemctl, "--user", "show", "--property=Version", "--value"); err != nil {
		return a.commandError(ErrServiceManagerUnavailable, "bus:systemctl_show", err, root)
	}
	if _, err := a.command(ctx, a.busctl, "--user", "--json=short", "get-property", "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "Version"); err != nil {
		return a.commandError(ErrServiceManagerUnavailable, "bus:busctl_version", err, root)
	}
	return nil
}

func (a *systemdUserAdapter) localCapability(root string) error {
	for _, check := range []struct {
		step string
		ok   bool
	}{
		{"identity", !a.unavailable && a.uid != "" && a.uid != "0"},
		{"command_runner", a.command != nil},
		{"systemctl_path", filepath.IsAbs(a.systemctl)},
		{"busctl_path", filepath.IsAbs(a.busctl)},
		{"runtime_dir_path", filepath.IsAbs(a.runtimeDir)},
		{"home_path", filepath.IsAbs(a.home)},
		{"unit_dir_path", filepath.IsAbs(a.unitDir)},
	} {
		if !check.ok {
			return serviceSystemdError(ErrServiceManagerUnavailable, check.step, "unavailable")
		}
	}
	info, err := a.lstat(a.runtimeDir)
	if err != nil {
		return a.commandError(ErrServiceManagerUnavailable, "runtime_dir_stat", err, root)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return serviceSystemdError(ErrServiceManagerUnavailable, "runtime_dir_type", "not_directory_or_symlink")
	}
	if info.Mode().Perm() != 0o700 {
		return serviceSystemdError(ErrServiceManagerUnavailable, "runtime_dir_mode", fmt.Sprintf("%04o", info.Mode().Perm()))
	}
	if a.owned == nil || !a.owned(a.runtimeDir, info) {
		return serviceSystemdError(ErrServiceManagerUnavailable, "runtime_dir_owner", "not_current_uid")
	}
	return nil
}

func (a *systemdUserAdapter) unitPath(d ServiceDescriptor) string {
	return filepath.Join(a.unitDir, serviceUnitLabel(d))
}

// pendingUnitPath is the private name under which Apply writes a unit before it
// links it to its final name. systemd ignores the suffix, and no reader of this
// program opens the name.
func (a *systemdUserAdapter) pendingUnitPath(d ServiceDescriptor) string {
	return filepath.Join(a.unitDir, "."+serviceUnitLabel(d)+".pending")
}

// SystemdUnitPaths returns the unit and enablement link for this adapter's
// captured configuration, even if the caller's environment has since changed.
func (a *systemdUserAdapter) SystemdUnitPaths(d ServiceIdentity) (unit, link string) {
	return a.unitPath(d), filepath.Join(a.unitDir, "default.target.wants", serviceUnitLabel(d))
}

// inspectDirectories never changes existing permissions or follows a unit-directory
// symlink. Existing non-private config directories are accepted only if owned and
// not group/world writable; the unit itself must be exactly owner-private.
func (a *systemdUserAdapter) inspectDirectories(create bool) error {
	base := a.unitBase
	if base == "" {
		base = a.home
	}
	if !filepath.IsAbs(base) || !filepath.IsAbs(a.unitDir) || filepath.Clean(base) != base || filepath.Clean(a.unitDir) != a.unitDir {
		return serviceSystemdError(ErrServiceManagerUnavailable, "unit_dir_path", "not_absolute_clean")
	}
	rel, err := filepath.Rel(base, a.unitDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return serviceSystemdError(ErrServiceOwnershipConflict, "unit_dir_path", "outside_base")
	}
	path := base
	parts := append([]string{""}, strings.Split(rel, string(filepath.Separator))...)
	external := base != a.home
	var held *os.File
	defer func() { _ = held.Close() }()
	for i, part := range parts {
		step := fmt.Sprintf("unit_dir_walk:%d:", i)
		parent := path
		path = filepath.Join(path, part)
		info, err := a.lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if i == 0 {
				return serviceSystemdError(ErrServiceManagerUnavailable, step+"stat", "base_missing")
			}
			if !a.directoryAccessible(parent, true) {
				return serviceSystemdError(ErrServiceManagerUnavailable, step+"parent_access", "write_search_denied")
			}
			if !create {
				return nil
			}
			if external {
				held, err = a.openSyncDirectory(parent, false)
				if err != nil {
					return a.commandError(ErrServiceRegistrationFailed, step+"sync", err, "")
				}
			}
			if err := os.Mkdir(path, 0o700); err != nil && (!external || !errors.Is(err, os.ErrExist)) {
				return a.commandError(ErrServiceManagerUnavailable, step+"mkdir", err, "")
			}
			info, err = a.lstat(path)
		}
		// Both walks use this same policy, including for freshly created paths.
		// Manager-created wants entries are checked separately, never as private
		// adapter-created directories. Owned 0755 directories are valid here.
		if err != nil {
			return a.commandError(ErrServiceOwnershipConflict, step+"stat", err, "")
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return serviceSystemdError(ErrServiceOwnershipConflict, step+"type", "not_directory_or_symlink")
		}
		if err := a.directoryPermissions(path, step, info); err != nil {
			return err
		}
		if !a.directoryAccessible(path, i == len(parts)-1) {
			return serviceSystemdError(ErrServiceManagerUnavailable, step+"access", "required_access_denied")
		}
		if create && (path != base || external) {
			// A previous registration can have created this name without persisting it.
			if external && held == nil {
				if i == 0 {
					parent = filepath.Dir(base)
				}
				held, err = a.openSyncDirectory(parent, true)
				if err == nil && held == nil {
					continue
				}
			}
			if held != nil {
				if i == 0 {
					parentInfo, statErr := held.Stat()
					if statErr != nil {
						return a.commandError(ErrServiceRegistrationFailed, step+"sync", errors.New("cannot sync local cell directory"), "")
					}
					if info.Sys().(*syscall.Stat_t).Dev != parentInfo.Sys().(*syscall.Stat_t).Dev {
						_ = held.Close()
						held = nil
						continue
					}
				}
				if a.syncDir != nil {
					err = a.syncDir(parent)
				} else if err = held.Sync(); err != nil {
					err = errors.New("cannot sync local cell directory")
				}
				_ = held.Close()
				held = nil
			} else if err == nil {
				err = a.sync(parent)
			}
			if err != nil {
				return a.commandError(ErrServiceRegistrationFailed, step+"sync", err, "")
			}
		}
	}
	return nil
}

// Check ownership against the same lstat even when mode wins the refusal.
// Never suggest a mode change unless ownership is established.
func (a *systemdUserAdapter) directoryPermissions(path, step string, info os.FileInfo) error {
	owned := a.owned != nil && a.owned(path, info)
	var err error
	switch {
	case info.Mode().Perm()&0o022 != 0:
		err = serviceSystemdError(ErrServiceOwnershipConflict, step+"mode", fmt.Sprintf("%04o", info.Mode().Perm()))
	case !owned:
		err = serviceSystemdError(ErrServiceOwnershipConflict, step+"owner", "not_current_uid")
	default:
		return nil
	}
	if a.owned == nil {
		return err
	}
	config := filepath.Dir(filepath.Dir(a.unitDir))
	if a.unitDir != filepath.Join(config, "systemd", "user") {
		return err
	}
	// An exact XDG_CONFIG_HOME can still name the default directory when HOME
	// does not name the home.
	custom := config != filepath.Join(a.home, ".config") || !a.homeNamed && a.configNamed
	advice := ServiceDirectoryAdvice{Owned: owned, Custom: custom}
	switch path {
	case a.home:
		advice.Directory = ServiceHome
	case config:
		advice.Directory = ServiceConfig
	case filepath.Dir(a.unitDir):
		advice.Directory = ServiceSystemd
	case a.unitDir:
		advice.Directory = ServiceUserUnits
	case filepath.Join(a.unitDir, "default.target.wants"):
		advice.Directory = ServiceEnablement
	default:
		// An existing ancestor can be the base of a separate config tree
		// even when the configuration directory itself does not exist.
		rel, relErr := filepath.Rel(path, config)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			return err
		}
		advice.Directory = ServiceConfigParent
		advice.Levels = 1 + strings.Count(rel, "/")
	}
	named := a.homeNamed
	if custom && advice.Directory != ServiceHome {
		named = a.configNamed
	}
	advice.Uncertain = !named
	return &ServiceDirectoryError{Cause: err, Advice: advice}
}

func (a *systemdUserAdapter) directoryAccessible(path string, write bool) bool {
	if a.accessible != nil {
		return a.accessible(path, write)
	}
	// Portable fixtures model Unix owner permissions. The Linux adapter also
	// checks effective filesystem access, including ACL/read-only mount refusal.
	info, err := a.lstat(path)
	mode := os.FileMode(0o100)
	if write {
		mode |= 0o200
	}
	return err == nil && info.Mode().Perm()&mode == mode
}

func (a *systemdUserAdapter) ownedUnit(ctx context.Context, d ServiceDescriptor, want []byte) (bool, error) {
	if err := a.inspectDirectories(false); err != nil {
		return false, err
	}
	if err := a.inspectEnablement(d); err != nil {
		return false, err
	}
	path := a.unitPath(d)
	info, err := a.lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, a.commandError(ErrServiceOwnershipConflict, "unit_file:stat", err, d.Root)
	}
	if !info.Mode().IsRegular() {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "unit_file:type", "not_regular")
	}
	if info.Mode().Perm() != 0o600 {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "unit_file:mode", fmt.Sprintf("%04o", info.Mode().Perm()))
	}
	if a.owned == nil || !a.owned(path, info) {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "unit_file:owner", "not_current_uid")
	}
	file, err := openPlainReader(ctx, path)
	if err != nil {
		return false, serviceAdapterReadFailure(ctx, err, a.commandError(ErrServiceOwnershipConflict, "unit_file:read", err, d.Root))
	}
	defer func() { _ = file.Close() }()
	if opened, err := file.Stat(); err != nil || !regularFile(opened, nil) {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "unit_file:type", "not_regular")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return false, a.commandError(ErrServiceOwnershipConflict, "unit_file:read", err, d.Root)
	}
	if !bytes.Equal(data, want) {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "unit_file:content", "mismatch")
	}
	return true, nil
}

func (a *systemdUserAdapter) inspectEnablement(d ServiceDescriptor) error {
	return a.checkEnablement(d, false)
}

func (a *systemdUserAdapter) checkEnablement(d ServiceDescriptor, required bool) error {
	_, link := a.SystemdUnitPaths(d)
	dir := filepath.Dir(link)
	info, err := a.lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return a.missingEnablement(d, required, err)
	}
	if err != nil {
		return a.commandError(ErrServiceOwnershipConflict, "enablement_dir:stat", err, d.Root)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return serviceSystemdError(ErrServiceOwnershipConflict, "enablement_dir:type", "not_directory_or_symlink")
	}
	if err := a.directoryPermissions(dir, "enablement_dir:", info); err != nil {
		return err
	}
	info, err = a.lstat(link)
	if errors.Is(err, os.ErrNotExist) {
		return a.missingEnablement(d, required, err)
	}
	if err != nil {
		return a.commandError(ErrServiceOwnershipConflict, "enablement_link:stat", err, d.Root)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return serviceSystemdError(ErrServiceOwnershipConflict, "enablement_link:type", "not_symlink")
	}
	if !a.owned(link, info) {
		return serviceSystemdError(ErrServiceOwnershipConflict, "enablement_link:owner", "not_current_uid")
	}
	target, err := os.Readlink(link)
	if required && errors.Is(err, os.ErrNotExist) {
		return a.missingEnablement(d, required, err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	if err != nil {
		return a.commandError(ErrServiceOwnershipConflict, "enablement_link:read", err, d.Root)
	}
	if filepath.Clean(target) != a.unitPath(d) {
		return serviceSystemdError(ErrServiceOwnershipConflict, "enablement_link:target", "mismatch")
	}
	return nil
}

func (a *systemdUserAdapter) missingEnablement(d ServiceDescriptor, required bool, err error) error {
	if required {
		return a.commandError(ErrServiceRegistrationFailed, "post_enablement_repair:link", err, d.Root)
	}
	return nil
}

func (a *systemdUserAdapter) Inspect(ctx context.Context, d ServiceIdentity) (ServiceObservation, error) {
	want, err := RenderSystemdUserUnit(d)
	// uid is captured from os.Getuid by the native constructor. A user manager's
	// optional User property is not an ownership boundary or identity authority.
	if err != nil {
		return ServiceObservation{Reason: "service_ownership_conflict"}, err
	}
	if d.UID != a.uid {
		return ServiceObservation{Reason: "service_ownership_conflict"}, serviceSystemdError(ErrServiceOwnershipConflict, "inspect:uid", "not_current_uid")
	}
	if err := a.capabilityForRoot(ctx, d.Root); err != nil {
		if errors.Is(err, ErrServiceOwnershipConflict) {
			return ServiceObservation{Reason: "service_ownership_conflict"}, err
		}
		return serviceUnavailable(err)
	}
	exists, err := a.ownedUnit(ctx, d, want)
	if err != nil {
		if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {
			return ServiceObservation{}, cut
		}
		if errors.Is(err, ErrServiceManagerUnavailable) {
			return serviceUnavailable(err)
		}
		return ServiceObservation{Available: true, Reason: "service_ownership_conflict"}, err
	}
	// Scalar show properties have no argument-array ambiguity. Reject drop-ins:
	// otherwise matching the main file would not establish the loaded contract.
	raw, err := a.command(ctx, a.systemctl, "--user", "show", serviceUnitLabel(d), "--property=Id,LoadState,FragmentPath,DropInPaths", "--no-pager")
	if err != nil {
		return serviceUnavailable(a.commandError(ErrServiceManagerUnavailable, "inspect:systemctl_show", err, d.Root))
	}
	properties, err := systemdProperties(raw)
	if err != nil {
		return ServiceObservation{Available: true, Reason: "service_ownership_conflict"}, err
	}
	if properties["LoadState"] == "not-found" {
		return ServiceObservation{Available: true, Registered: exists, Owned: exists}, nil
	}
	for _, check := range []struct {
		step string
		ok   bool
	}{
		{"unit_file", exists},
		{"id", properties["Id"] == serviceUnitLabel(d)},
		{"fragment", properties["FragmentPath"] == a.unitPath(d)},
		{"drop_ins", properties["DropInPaths"] == ""},
	} {
		if !check.ok {
			return ServiceObservation{Available: true, Registered: true, Reason: "service_ownership_conflict"}, serviceSystemdError(ErrServiceOwnershipConflict, "inspect:"+check.step, "mismatch")
		}
	}
	if properties["LoadState"] != "loaded" {
		return ServiceObservation{Available: true, Registered: true, Reason: "service_registration_failed"}, serviceSystemdError(ErrServiceRegistrationFailed, "inspect:load_state", "not_loaded")
	}
	if err := a.inspectExecStart(ctx, d); err != nil {
		if errors.Is(err, ErrServiceManagerUnavailable) {
			return serviceUnavailable(err)
		}
		return ServiceObservation{Available: true, Registered: true, Reason: "service_ownership_conflict"}, err
	}
	return ServiceObservation{Available: true, Registered: true, Owned: true}, nil
}

func systemdProperties(raw []byte) (map[string]string, error) {
	props := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, serviceSystemdError(ErrServiceOwnershipConflict, "inspect:properties", "malformed")
		}
		if _, seen := props[key]; seen {
			return nil, serviceSystemdError(ErrServiceOwnershipConflict, "inspect:properties", "duplicate")
		}
		props[key] = value
	}
	for _, key := range []string{"Id", "LoadState", "FragmentPath", "DropInPaths"} {
		if _, ok := props[key]; !ok {
			return nil, serviceSystemdError(ErrServiceOwnershipConflict, "inspect:properties", "missing_"+key)
		}
	}
	return props, nil
}

type systemdBusResult struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

func (a *systemdUserAdapter) inspectExecStart(ctx context.Context, d ServiceDescriptor) error {
	var raw []byte
	var result systemdBusResult
	for attempt := 0; ; attempt++ {
		// GetUnit only finds units still held in memory. LoadUnit also resolves an
		// inactive on-disk unit without starting it or changing persistent state.
		loaded, err := a.command(ctx, a.busctl, "--user", "--json=short", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "LoadUnit", "s", serviceUnitLabel(d))
		if err != nil {
			return a.commandError(ErrServiceManagerUnavailable, "inspect:busctl_load_unit", err, d.Root)
		}
		var object []string
		result = systemdBusResult{}
		if json.Unmarshal(loaded, &result) != nil || result.Type != "o" {
			return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:busctl_load_unit", "invalid_type_or_json")
		}
		if json.Unmarshal(result.Data, &object) != nil {
			var path string
			if json.Unmarshal(result.Data, &path) != nil {
				return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:busctl_load_unit", "invalid_object_json")
			}
			object = []string{path}
		}
		if len(object) != 1 || !strings.HasPrefix(object[0], "/org/freedesktop/systemd1/unit/") {
			return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:busctl_load_unit", "invalid_object_path")
		}
		raw, err = a.command(ctx, a.busctl, "--user", "--json=short", "get-property", "org.freedesktop.systemd1", object[0], "org.freedesktop.systemd1.Service", "ExecStart")
		if err == nil {
			break
		}
		failure := a.commandError(ErrServiceManagerUnavailable, "inspect:busctl_exec_start", err, d.Root)
		// A transiently released unit gets one fresh load and property read.
		// Classify only sanitized command detail; unrelated failures are final.
		if attempt != 0 || (!strings.Contains(failure.Error(), "org.freedesktop.systemd1.NoSuchUnit") && !strings.Contains(failure.Error(), "not loaded")) {
			return failure
		}
	}
	var records [][]json.RawMessage
	if json.Unmarshal(raw, &result) != nil || result.Type != "a(sasbttttuii)" || json.Unmarshal(result.Data, &records) != nil {
		return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:exec_start", "invalid_type_or_json")
	}
	// busctl's message serialization may wrap the single property value in
	// the message's argument array. Accept either structural representation;
	// both must contain exactly one executable with exactly the same argv.
	if len(records) == 1 && len(records[0]) == 1 {
		var envelope []json.RawMessage
		if json.Unmarshal(result.Data, &envelope) != nil || len(envelope) != 1 || json.Unmarshal(envelope[0], &records) != nil {
			return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:exec_start", "invalid_envelope")
		}
	}
	if len(records) != 1 || len(records[0]) != 10 {
		return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:exec_start", "invalid_record_count_or_shape")
	}
	var path string
	var argv []string
	var ignoreFailure bool
	if json.Unmarshal(records[0][0], &path) != nil || json.Unmarshal(records[0][1], &argv) != nil || json.Unmarshal(records[0][2], &ignoreFailure) != nil || ignoreFailure || path != d.Payload.Host {
		return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:exec_start", "invalid_path_argv_or_failure_policy")
	}
	want := append([]string{d.Payload.Host}, d.Payload.Args...)
	if len(argv) != len(want) {
		return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:exec_start", "argv_length_mismatch")
	}
	for i := range argv {
		if argv[i] != want[i] {
			return serviceSystemdError(ErrServiceOwnershipConflict, "inspect:exec_start", fmt.Sprintf("argv_%d_mismatch", i))
		}
	}
	return nil
}

func (a *systemdUserAdapter) Plan(ctx context.Context, d ServiceSpec) (ServicePlan, error) {
	observation, err := a.Inspect(ctx, d)
	return ServicePlan{Spec: d, Observation: observation, RequiredPrivilege: "user"}, err
}

// The caller keeps the adapter's operation lock through the effect.
func (a *systemdUserAdapter) admitStartEffect(ctx context.Context, cell *Cell, effect string) error {
	if a.beforeStartEffect != nil {
		a.beforeStartEffect(effect)
	}
	if err := cell.maintenanceFenceAllows(ctx, 0); err != nil {
		return err
	}
	return cell.updateLineAllows(ctx)
}

func (a *systemdUserAdapter) Apply(ctx context.Context, plan ServicePlan) error {
	if plan.RequiredPrivilege != "user" {
		return serviceSystemdError(ErrServiceOwnershipConflict, "apply:privilege", "not_user")
	}
	if _, err := a.Inspect(ctx, plan.Spec); err != nil {
		return err
	}
	d := plan.Spec
	cell, fresh, unlock, err := serviceAdapterAdmission(ctx, a.uid, d, a.unitDir)
	if err != nil {
		return err
	}
	defer unlock()
	if err := cell.maintenanceFenceAllows(ctx, 0); err != nil {
		return err
	}
	if err := cell.updateLineAllows(ctx); err != nil {
		return err
	}
	if !reflect.DeepEqual(fresh, d) {
		return serviceSystemdError(ErrServiceOwnershipConflict, "apply:descriptor", "stale_plan")
	}
	want, err := RenderSystemdUserUnit(d)
	if err != nil {
		return err
	}
	if err := a.admitStartEffect(ctx, cell, "unit_directories"); err != nil {
		return err
	}
	if err := a.inspectDirectories(true); err != nil {
		return err
	}
	exists, err := a.ownedUnit(ctx, d, want)
	if err != nil {
		return err
	}
	var created os.FileInfo
	// An older private file is a cut registration's.
	pending := a.pendingUnitPath(d)
	if err := a.admitStartEffect(ctx, cell, "unit_stage"); err != nil {
		return err
	}
	_ = os.Remove(pending)
	if !exists {
		// The unit gets its final name when it is whole; the link cannot overwrite
		// a registration that appeared after Plan.
		file, err := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return a.commandError(ErrServiceOwnershipConflict, "unit_file:create", err, d.Root)
		}
		identity, statErr := file.Stat()
		persist := a.writeUnit
		if persist == nil {
			persist = func(f *os.File, data []byte) error {
				if _, err := f.Write(data); err != nil {
					return err
				}
				return f.Sync()
			}
		}
		writeErr := statErr
		if writeErr == nil {
			writeErr = persist(file, want)
		}
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			a.removeCreatedUnit(d, identity)
			step := "unit_file:write"
			if statErr != nil {
				step = "unit_file:stat_created"
			} else if writeErr == nil {
				step, writeErr = "unit_file:close", closeErr
			}
			return a.commandError(ErrServiceRegistrationFailed, step, writeErr, d.Root)
		}
		created = identity
		if err := a.admitStartEffect(ctx, cell, "unit_publish"); err != nil {
			return err
		}
		if err := os.Link(pending, a.unitPath(d)); err != nil {
			a.removeCreatedUnit(d, identity)
			reason := ErrServiceRegistrationFailed
			if errors.Is(err, os.ErrExist) {
				reason = ErrServiceOwnershipConflict
			}
			return a.commandError(reason, "unit_file:link", errors.Unwrap(err), d.Root) // The cause alone: a link's error holds both paths.
		}
		_ = os.Remove(pending)
		if err := a.sync(a.unitDir); err != nil {
			a.removeCreatedUnit(d, identity)
			return a.commandError(ErrServiceRegistrationFailed, "unit_dir:sync_created", err, d.Root)
		}
	}
	cleanup := func(primary error) error {
		// The operation's own cut leaves the state as read; its owner retries.
		if created != nil && serviceAdapterReadFailure(ctx, primary, nil) == nil {
			if cleanupErr := a.cleanupPartial(ctx, d, created); cleanupErr != nil {
				return errors.Join(primary, cleanupErr)
			}
		}
		return primary
	}
	if err := a.admitStartEffect(ctx, cell, "unit_reload"); err != nil {
		return err
	}
	if _, err := a.command(ctx, a.systemctl, "--user", "daemon-reload"); err != nil {
		return cleanup(a.commandError(ErrServiceRegistrationFailed, "daemon_reload", err, d.Root))
	}
	// Loading may expose a conflicting registration/drop-in; never enable it.
	if observation, err := a.Inspect(ctx, d); err != nil || !observation.Owned {
		return cleanup(serviceAdapterReadFailure(ctx, err, serviceRegistrationError("post_reload", err)))
	}
	if err := a.admitStartEffect(ctx, cell, "unit_enable_start"); err != nil {
		return err
	}
	if _, err := a.command(ctx, a.systemctl, "--user", "enable", "--now", serviceUnitLabel(d)); err != nil {
		return a.commandError(ErrServiceRegistrationFailed, "enable_now", err, d.Root)
	}
	if err := a.admitStartEffect(ctx, cell, "unit_enable_sync"); err != nil {
		return err
	}
	if err := a.syncEnabled(d); err != nil {
		return err
	}
	if observation, err := a.Inspect(ctx, d); err != nil || !observation.Owned {
		return serviceAdapterReadFailure(ctx, err, serviceRegistrationError("post_enable", err))
	}
	return nil
}

func (a *systemdUserAdapter) syncEnabled(d ServiceDescriptor) error {
	if err := a.inspectEnablement(d); err != nil {
		return err
	}
	_, link := a.SystemdUnitPaths(d)
	if err := a.sync(filepath.Dir(link)); err != nil {
		return a.commandError(ErrServiceRegistrationFailed, "enablement_dir:sync_enabled", err, d.Root)
	}
	if err := a.sync(a.unitDir); err != nil {
		return a.commandError(ErrServiceRegistrationFailed, "unit_dir:sync_enabled", err, d.Root)
	}
	return nil
}

// RepairEnablement persists automatic start for an already healthy host.
// The operation lock serializes both the ownership check and the link write
// with Remove. The host keeps its lifetime lock throughout.
func (a *systemdUserAdapter) RepairEnablement(ctx context.Context, d ServiceDescriptor) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cell, fresh, unlock, err := serviceAdapterRepairAdmission(ctx, a.uid, d, a.unitDir)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := cell.maintenanceFenceAllows(ctx, 0); err != nil {
		return false, err
	}
	if err := cell.updateLineAllows(ctx); err != nil {
		return false, err
	}
	if !reflect.DeepEqual(fresh, d) {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "enablement_repair:descriptor", "stale_plan")
	}
	if d.DesiredState != "running" || d.Faulted {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "enablement_repair:descriptor", "not_running")
	}
	want, err := RenderSystemdUserUnit(d)
	if err != nil {
		return false, err
	}
	if err := a.localCapability(d.Root); err != nil {
		return false, err
	}
	if exists, err := a.ownedUnit(ctx, d, want); err != nil {
		return false, err
	} else if !exists {
		return false, serviceSystemdError(ErrServiceOwnershipConflict, "enablement_repair:unit_file", "missing")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	unit, link := a.SystemdUnitPaths(d)
	_, err = a.lstat(link)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return false, a.commandError(ErrServiceOwnershipConflict, "enablement_link:stat", err, d.Root)
	}
	var changed bool
	if missing {
		if observation, err := a.Inspect(ctx, d); err != nil || !observation.Owned {
			return false, serviceAdapterReadFailure(ctx, err, serviceRegistrationError("pre_enablement_repair", err))
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := a.admitStartEffect(ctx, cell, "repair_directories"); err != nil {
			return false, err
		}
		switch err := os.Mkdir(filepath.Dir(link), 0o755); {
		case err == nil:
			changed = true
		case errors.Is(err, os.ErrExist):
			if err := a.inspectEnablement(d); err != nil {
				return false, err
			}
		default:
			return false, a.commandError(ErrServiceRegistrationFailed, "enablement_repair:mkdir", err, d.Root)
		}
		// At the next login the user manager reads default.target.wants.
		if err := a.admitStartEffect(ctx, cell, "repair_enable"); err != nil {
			return changed, err
		}
		if err := os.Symlink(unit, link); err == nil {
			changed = true
		} else if !errors.Is(err, os.ErrExist) {
			return changed, a.commandError(ErrServiceRegistrationFailed, "enablement_repair:symlink", errors.Unwrap(err), d.Root)
		}
	}
	// An earlier attempt may have been interrupted before the directory syncs.
	if err := a.admitStartEffect(ctx, cell, "repair_enable_sync"); err != nil {
		return changed, err
	}
	if err := a.syncEnabled(d); err != nil {
		return changed, err
	}
	if missing {
		if observation, err := a.Inspect(ctx, d); err != nil || !observation.Owned {
			return changed, serviceAdapterReadFailure(ctx, err, serviceRegistrationError("post_enablement_repair", err))
		}
	}
	return changed, a.checkEnablement(d, true)
}

func serviceRegistrationError(step string, err error) error {
	if errors.Is(err, ErrServiceOwnershipConflict) {
		return fmt.Errorf("%w: %s: %w", ErrServiceOwnershipConflict, step, err)
	}
	if err != nil {
		// Keep the registration prefix and original cause/sentinel. The caller
		// has already sanitized any command output before it reaches this layer.
		return fmt.Errorf("%w: %s: %w", ErrServiceRegistrationFailed, step, err)
	}
	return serviceSystemdError(ErrServiceRegistrationFailed, step, "not_owned")
}

func (a *systemdUserAdapter) removeCreatedUnit(d ServiceDescriptor, identity os.FileInfo) {
	if identity == nil {
		return
	}
	for _, path := range []string{a.pendingUnitPath(d), a.unitPath(d)} {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(identity, info) {
			continue
		}
		if os.Remove(path) == nil {
			_ = a.sync(a.unitDir)
		}
	}
}

func (a *systemdUserAdapter) cleanupPartial(ctx context.Context, d ServiceDescriptor, identity os.FileInfo) error {
	// Cleanup never removes an unverified registration. A failed ownership check
	// leaves the partial registration for diagnostics rather than guessing.
	observation, err := a.Inspect(ctx, d)
	if err != nil || !observation.Owned {
		return serviceAdapterReadFailure(ctx, err, nil)
	}
	a.removeCreatedUnit(d, identity)
	_, _ = a.command(ctx, a.systemctl, "--user", "daemon-reload")
	return nil
}

func (a *systemdUserAdapter) Remove(ctx context.Context, d ServiceIdentity) error {
	observation, err := a.Inspect(ctx, d)
	if err != nil {
		return err
	}
	if !observation.Registered {
		return nil
	}
	if !observation.Owned {
		return serviceSystemdError(ErrServiceOwnershipConflict, "remove:ownership", "not_owned")
	}
	// Draining needs the operation lock and must finish before either lock.
	// The operation's own cut and a removal admission refusal stay typed.
	if a.drain != nil {
		if err := a.drain(ctx, d); err != nil {
			return serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceRemovalFailed, "remove:host_exit", "host_exit_failed"))
		}
	} else {
		cell, err := New(Config{Root: d.Root, Timeout: 60 * time.Second})
		if err != nil {
			return serviceSystemdError(ErrServiceRemovalFailed, "remove:host_exit", "host_exit_failed")
		}
		if err := cell.exitServiceHostForRemoval(ctx); err != nil {
			if errors.Is(err, ErrRemovalBlocked) {
				return err
			}
			return serviceAdapterReadFailure(ctx, err, serviceSystemdError(ErrServiceRemovalFailed, "remove:host_exit", "host_exit_failed"))
		}
	}
	cell, fresh, unlock, err := serviceAdapterRemovalAdmission(ctx, a.uid, d, a.unitDir)
	if err != nil {
		return err
	}
	defer unlock()
	if fresh.DesiredState != "stopped" {
		return serviceSystemdError(ErrServiceOwnershipConflict, "remove:descriptor", "not_stopped")
	}
	releaseHost, err := serviceAdapterRemovalHostLock(ctx, cell)
	if err != nil {
		if cut := serviceAdapterReadFailure(ctx, err, nil); cut != nil {
			return cut
		}
		if errors.Is(err, ErrLocked) {
			return serviceSystemdError(ErrServiceHostActive, "remove:host_lease", "active")
		}
		return serviceSystemdError(ErrServiceRemovalFailed, "remove:host_lease", "unavailable")
	}
	defer releaseHost()
	guarded := guardedRemoval(ctx)
	if err := cell.RemovalAllows(ctx); err != nil {
		if !guarded && errors.Is(err, errMaintenanceFenceActive) {
			return errMaintenanceFenceActive
		}
		return serviceReadFailure(err, errors.Join(ErrServiceRemovalFailed, err))
	}
	observation, err = a.Inspect(ctx, d)
	if err != nil {
		return err
	}
	if !observation.Owned {
		return serviceSystemdError(ErrServiceOwnershipConflict, "remove:ownership", "not_owned")
	}
	if _, err := a.command(ctx, a.systemctl, "--user", "disable", "--now", serviceUnitLabel(d)); err != nil {
		return a.commandError(ErrServiceRemovalFailed, "disable_now", err, d.Root)
	}
	want, err := RenderSystemdUserUnit(d)
	if err != nil {
		return err
	}
	if exists, err := a.ownedUnit(ctx, d, want); err != nil {
		return err
	} else if !exists {
		return serviceSystemdError(ErrServiceOwnershipConflict, "remove:unit_file", "missing")
	}
	_, link := a.SystemdUnitPaths(d)
	enablementDir := filepath.Dir(link)
	if _, err := a.lstat(enablementDir); err == nil {
		if err := a.sync(enablementDir); err != nil {
			return a.commandError(ErrServiceRemovalFailed, "enablement_dir:sync_disabled", err, d.Root)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return a.commandError(ErrServiceRemovalFailed, "enablement_dir:stat_disabled", err, d.Root)
	}
	removeFile := a.removeFile
	if removeFile == nil {
		removeFile = os.Remove
	}
	// An enable command can outlive the process that held the operation lock.
	if _, err := a.lstat(link); err == nil {
		return serviceSystemdError(ErrServiceRemovalFailed, "enablement_link:present_after_disable", "still_present")
	} else if !errors.Is(err, os.ErrNotExist) {
		return a.commandError(ErrServiceRemovalFailed, "enablement_link:stat_disabled", err, d.Root)
	}
	if err := removeFile(a.unitPath(d)); err != nil {
		return a.commandError(ErrServiceRemovalFailed, "unit_file:remove", err, d.Root)
	}
	if err := a.sync(a.unitDir); err != nil {
		return a.commandError(ErrServiceRemovalFailed, "unit_dir:sync_removed", err, d.Root)
	}
	if _, err := a.command(ctx, a.systemctl, "--user", "daemon-reload"); err != nil {
		return a.commandError(ErrServiceRemovalFailed, "daemon_reload", err, d.Root)
	}
	// systemd lists a service that crashed as failed even when its unit is gone.
	// It refuses the call for any other removed unit, so the answer is not read.
	_, _ = a.command(ctx, a.systemctl, "--user", "reset-failed", serviceUnitLabel(d))
	return nil
}

func (a *systemdUserAdapter) commandError(reason error, step string, err error, root string) error {
	return serviceSystemdCommandError(reason, step, err, root, a.home, a.runtimeDir, filepath.Dir(filepath.Dir(a.unitDir)))
}
