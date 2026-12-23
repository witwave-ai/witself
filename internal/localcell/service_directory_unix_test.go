//go:build !windows

package localcell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestServiceDirectoryAdvice(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	const marker = "private-dir-$(echo x)'\";\n"
	for _, loc := range []struct {
		name, suffix, location, target, step string
	}{
		{"home", "", "$HOME", "${HOME:?}", "unit_dir_walk:0:"},
		{"config", ".config", "$HOME/.config", "${HOME:?}/.config", "unit_dir_walk:1:"},
		{"systemd", ".config/systemd", "$HOME/.config/systemd", "${HOME:?}/.config/systemd", "unit_dir_walk:2:"},
		{"user", ".config/systemd/user", "$HOME/.config/systemd/user", "${HOME:?}/.config/systemd/user", "unit_dir_walk:3:"},
		{"wants", ".config/systemd/user/default.target.wants", "$HOME/.config/systemd/user/default.target.wants", "${HOME:?}/.config/systemd/user/default.target.wants", "enablement_dir:"},
		{"external", "", "$XDG_CONFIG_HOME", "${XDG_CONFIG_HOME:?}", "unit_dir_walk:0:"},
		{"external-systemd", "systemd", "$XDG_CONFIG_HOME/systemd", "${XDG_CONFIG_HOME:?}/systemd", "unit_dir_walk:1:"},
		{"external-user", "systemd/user", "$XDG_CONFIG_HOME/systemd/user", "${XDG_CONFIG_HOME:?}/systemd/user", "unit_dir_walk:2:"},
		{"external-wants", "systemd/user/default.target.wants", "$XDG_CONFIG_HOME/systemd/user/default.target.wants", "${XDG_CONFIG_HOME:?}/systemd/user/default.target.wants", "enablement_dir:"},
		{"anchor", "", "the directory 2 levels above XDG_CONFIG_HOME", "${DIR:?}", "unit_dir_walk:0:"},
		{"inside", "custom", "the parent of XDG_CONFIG_HOME", "${DIR:?}", "unit_dir_walk:1:"},
	} {
		for _, tc := range []struct {
			name  string
			mode  os.FileMode
			owned bool
		}{
			{"group", 0o775, true}, {"other", 0o757, true}, {"owner", 0o755, false}, {"both", 0o777, false},
		} {
			t.Run(loc.name+"/"+tc.name, func(t *testing.T) {
				a, d, m := systemdFixture(t)
				home := filepath.Join(a.home, marker)
				base, config := home, ""
				if strings.HasPrefix(loc.name, "external") || loc.name == "anchor" {
					parent, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal("cannot resolve fixture parent")
					}
					base = filepath.Join(parent, marker)
					config = base
					if loc.name == "anchor" {
						config = filepath.Join(base, "missing", "config")
					}
				}
				if loc.name == "inside" {
					config = filepath.Join(home, "custom", marker)
				}
				target := filepath.Join(base, loc.suffix)
				if os.MkdirAll(target, 0o700) != nil || os.Chmod(target, tc.mode) != nil {
					t.Fatal("cannot prepare directory")
				}
				lookup := func() (string, error) { return home, nil }
				a.resolveDirectories(lookup, lookup, config)
				var reads, checks int
				a.inspectFile = func(path string) (os.FileInfo, error) {
					if path == target {
						reads++
					}
					return os.Lstat(path)
				}
				a.owned = func(path string, _ os.FileInfo) bool {
					if path != target {
						return true
					}
					checks++
					return tc.owned
				}
				plan, err := a.Plan(t.Context(), d)
				detail := "owner: not_current_uid"
				if tc.mode&0o022 != 0 {
					detail = fmt.Sprintf("mode: %04o", tc.mode)
				}
				if !errors.Is(err, ErrServiceOwnershipConflict) || err.Error() != ErrServiceOwnershipConflict.Error()+": "+loc.step+detail ||
					plan.Observation.Reason != "service_ownership_conflict" || reads != 1 || checks != 1 {
					t.Fatal("lost first refusal, safe detail or single observation")
				}
				if loc.step != "enablement_dir:" && len(m.calls) != 0 {
					t.Fatal("unsafe path reached manager")
				}
				msg := ServiceDirectoryFailure(fmt.Errorf("wrapped: %w", err)).Message()
				if strings.ContainsAny(msg, "\r\n\t") || strings.Contains(msg, "private-dir") || strings.Contains(msg, base) || strings.Contains(msg, "chown") {
					t.Fatal("unsafe directory diagnostic")
				}
				if !tc.owned {
					if strings.Contains(msg, "chmod") || !strings.Contains(msg, "You do not own "+loc.location+".") {
						t.Fatal("wrong owner must have location and no mode command")
					}
				} else if !strings.Contains(msg, "others can write to "+loc.location+".") || !strings.HasSuffix(msg, `chmod go-w -- "`+loc.target+`" then try again.`) || strings.Count(msg, "chmod") != 1 {
					t.Fatal("mode advice must target exactly the refused directory")
				}
				if loc.step != "enablement_dir:" {
					if again := a.inspectDirectories(true); !errors.Is(again, ErrServiceOwnershipConflict) || ServiceDirectoryFailure(again).Message() != msg {
						t.Fatal("create walk changed advice")
					}
				}
				if info, statErr := os.Lstat(target); statErr != nil || info.Mode().Perm() != tc.mode {
					t.Fatal("refusal changed permissions")
				}
			})
		}
	}
	for _, name := range []string{"safe", "first", "link", "wants-link", "unit", "access", "unknown-owner", "unrelated", "ambiguous"} {
		t.Run(name, func(t *testing.T) {
			a, d, _ := systemdFixture(t)
			if a.inspectDirectories(true) != nil || os.Chmod(a.unitDir, 0o755) != nil {
				t.Fatal("cannot prepare safe tree")
			}
			switch name {
			case "first":
				systemdFixtureMode(t, a, filepath.Dir(a.unitDir), 0o775)
				systemdFixtureMode(t, a, a.unitDir, 0o777)
			case "link", "wants-link":
				path := a.unitDir
				if name == "link" {
					if os.Remove(path) != nil {
						t.Fatal("cannot prepare link")
					}
				} else {
					path = filepath.Join(path, "default.target.wants")
				}
				if os.Symlink(t.TempDir(), path) != nil {
					t.Fatal("cannot create link")
				}
			case "unit":
				if os.WriteFile(a.unitPath(d), nil, 0o600) != nil {
					t.Fatal("cannot prepare unit")
				}
				systemdFixtureMode(t, a, a.unitPath(d), 0o775)
			case "access":
				a.accessible = func(string, bool) bool { return false }
			case "unknown-owner":
				a.owned = nil
				systemdFixtureMode(t, a, a.unitDir, 0o775)
				if err := a.inspectDirectories(false); !errors.Is(err, ErrServiceOwnershipConflict) || ServiceDirectoryFailure(err).Message() != "" {
					t.Fatal("unknown ownership suggested repair")
				}
				return
			case "unrelated":
				err := serviceSystemdError(ErrServiceOwnershipConflict, "unit_dir_walk:2:mode", "0775")
				if ServiceDirectoryFailure(err).Message() != "" {
					t.Fatal("diagnostic text treated as evidence")
				}
				return
			case "ambiguous":
				systemdFixtureMode(t, a, a.unitDir, 0o775)
			}
			_, err := a.Plan(t.Context(), d)
			if name == "first" {
				if ServiceDirectoryFailure(err).Directory != ServiceSystemd {
					t.Fatal("reported a later defect")
				}
				return
			}
			if name == "ambiguous" {
				if ServiceDirectoryFailure(err).Message() == "" {
					t.Fatal("missing primary evidence")
				}
				err = errors.Join(err, errors.New("other failure"))
			}
			if (err == nil) != (name == "safe") || ServiceDirectoryFailure(err).Message() != "" {
				t.Fatal("unrelated result changed or suggested repair")
			}
		})
	}
	for _, step := range []string{"daemon-reload", "enable", "disable"} {
		t.Run(step, func(t *testing.T) {
			a, d, m := systemdFixture(t)
			a.command = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
				out, err := m.command(ctx, binary, args...)
				if err == nil && binary == a.systemctl && len(args) > 1 && args[1] == step {
					dir := filepath.Join(a.unitDir, "default.target.wants")
					if os.Mkdir(dir, 0o700) != nil || os.Chmod(dir, 0o775) != nil {
						t.Fatal("cannot prepare manager directory")
					}
				}
				return out, err
			}
			plan, err := a.Plan(t.Context(), d)
			if err != nil {
				t.Fatal("initial plan failed")
			}
			err = a.Apply(t.Context(), plan)
			if step == "disable" {
				if err != nil {
					t.Fatal("initial apply failed")
				}
				err = a.Remove(t.Context(), d)
			}
			if !errors.Is(err, ErrServiceOwnershipConflict) || ServiceDirectoryFailure(err).Directory != ServiceEnablement ||
				!strings.Contains(err.Error(), "enablement_dir:mode: 0775") {
				t.Fatal("lost manager recheck refusal")
			}
		})
	}
}

// Resolution and advice run together here. A suggested command is only read:
// its variable is replaced by the spelling the resolver received, and the
// result must be the refused directory.
func TestServiceDirectoryResolvedAdvice(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	const (
		loginHome = "your effective login home"
		configDir = "your effective configuration directory"
		wants     = "systemd/user/default.target.wants"
	)
	command := regexp.MustCompile(`chmod go-w -- "\$\{([A-Z_]+):\?\}([^"]*)"`)
	for _, tc := range []struct {
		name, home, config string // "@" is the fixture's parent directory.
		target             string
		mode               os.FileMode
		foreign            bool
		location, command  string // An empty command means that none may be suggested.
	}{
		{"relative_home", "private-relative", "", "login/.config/systemd", 0o775, false, ".config/systemd in " + loginHome, ""},
		{"relative_home_home", "private-relative", "", "login", 0o775, false, loginHome, ""},
		{"relative_home_config", "private-relative", "", "login/.config", 0o757, false, ".config in " + loginHome, ""},
		{"relative_home_user", "private-relative", "", "login/.config/systemd/user", 0o775, false, ".config/systemd/user in " + loginHome, ""},
		{"relative_home_wants", "private-relative", "", "login/.config/" + wants, 0o775, false, ".config/" + wants + " in " + loginHome, ""},
		{"relative_home_owner", "private-relative", "", "login/.config/systemd", 0o755, true, ".config/systemd in " + loginHome, ""},
		{"relative_home_owner_and_mode", "private-relative", "", "login/.config/systemd", 0o777, true, ".config/systemd in " + loginHome, ""},
		{"relative_home_exact_default_config", "private-relative", "@/login/.config", "login/.config/systemd", 0o775, false, "$XDG_CONFIG_HOME/systemd", "${XDG_CONFIG_HOME:?}/systemd"},
		{"relative_home_exact_custom_config", "private-relative", "@/custom/config", "custom/config/systemd", 0o775, false, "$XDG_CONFIG_HOME/systemd", "${XDG_CONFIG_HOME:?}/systemd"},
		{"relative_home_exact_config_unsafe_home", "private-relative", "@/login/.config", "login", 0o775, false, loginHome, ""},
		{"cleaned_config", "@/login", "@/custom/link/../config", "custom/config/systemd", 0o775, false, "systemd in " + configDir, ""},
		{"cleaned_config_config", "@/login", "@/custom/link/../config", "custom/config", 0o775, false, configDir, ""},
		{"cleaned_config_user", "@/login", "@/custom/link/../config", "custom/config/systemd/user", 0o775, false, "systemd/user in " + configDir, ""},
		{"cleaned_config_wants", "@/login", "@/custom/link/../config", "custom/config/" + wants, 0o775, false, wants + " in " + configDir, ""},
		{"cleaned_config_owner_and_mode", "@/login", "@/custom/link/../config", "custom/config/systemd", 0o777, true, "systemd in " + configDir, ""},
		{"cleaned_config_default", "@/login", "@/login/link/../.config", "login/.config/systemd", 0o775, false, "$HOME/.config/systemd", "${HOME:?}/.config/systemd"},
		{"cleaned_config_slash", "@/login", "@/custom/config/", "custom/config/systemd", 0o775, false, "systemd in " + configDir, ""},
		{"cleaned_home", "@/custom/link/../login", "", "custom/login/.config/systemd", 0o775, false, ".config/systemd in " + loginHome, ""},
		{"cleaned_home_cleaned_config", "@/custom/link/../login", "@/custom/link/../login/.config", "custom/login/.config/systemd", 0o775, false, ".config/systemd in " + loginHome, ""},
		{"missing_home", "", "", "login/.config/systemd", 0o775, false, ".config/systemd in " + loginHome, ""},
		{"missing_home_cleaned_config", "", "@/custom/link/../config", "custom/config/systemd", 0o775, false, "systemd in " + configDir, ""},
		{"default", "@/login", "", "login/.config/systemd", 0o775, false, "$HOME/.config/systemd", "${HOME:?}/.config/systemd"},
		{"default_wants", "@/login", "", "login/.config/" + wants, 0o775, false, "$HOME/.config/" + wants, "${HOME:?}/.config/" + wants},
		{"default_owner_and_mode", "@/login", "", "login/.config/systemd", 0o777, true, "$HOME/.config/systemd", ""},
		{"custom", "@/login", "@/custom/config", "custom/config/systemd", 0o775, false, "$XDG_CONFIG_HOME/systemd", "${XDG_CONFIG_HOME:?}/systemd"},
		{"custom_owner", "@/login", "@/custom/config", "custom/config/systemd", 0o755, true, "$XDG_CONFIG_HOME/systemd", ""},
		{"external_parent", "@/login", "@/custom/link/../missing/config", "custom", 0o775, false, "the directory 2 levels above " + configDir, ""},
		{"external_parent_owner_and_mode", "@/login", "@/custom/link/../missing", "custom", 0o777, true, "the parent of " + configDir, ""},
		{"external_parent_exact", "@/login", "@/custom/missing/config", "custom", 0o775, false, "the directory 2 levels above XDG_CONFIG_HOME", "${DIR:?}"},
		{"home_parent", "@/login", "@/login/link/../nested/config", "login/nested", 0o775, false, "the parent of " + configDir, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal("cannot resolve fixture parent")
			}
			parent = filepath.Join(parent, "private-parent")
			// The shell's working directory and both links lead to other trees
			// that hold the same names, so a wrong command finds a directory.
			for _, dir := range []string{
				"login", "custom", tc.target, "elsewhere/deep",
				"elsewhere/config/" + wants, "elsewhere/login/.config/" + wants, "elsewhere/.config/" + wants,
				"cwd/private-relative/.config/" + wants,
			} {
				if os.MkdirAll(filepath.Join(parent, dir), 0o700) != nil {
					t.Fatal("cannot prepare fixture directory")
				}
			}
			for _, dir := range []string{"login", "custom"} {
				if os.Symlink(filepath.Join(parent, "elsewhere", "deep"), filepath.Join(parent, dir, "link")) != nil {
					t.Fatal("cannot prepare fixture link")
				}
			}
			t.Chdir(filepath.Join(parent, "cwd"))
			target := filepath.Join(parent, tc.target)
			if os.Chmod(target, tc.mode) != nil {
				t.Fatal("cannot prepare refused directory")
			}
			home, config := strings.Replace(tc.home, "@", parent, 1), strings.Replace(tc.config, "@", parent, 1)
			a, d, m := systemdFixture(t)
			var homes, logins, reads, checks int
			userHome := func() (string, error) {
				homes++
				if home == "" {
					return "", errors.New("private-parent: HOME is not defined")
				}
				return home, nil
			}
			login := func() (string, error) { logins++; return filepath.Join(parent, "login"), nil }
			wantHome, wantBase, wantUnit := systemdUserDirectories(userHome, login, config)
			wantLogins := logins
			homes, logins = 0, 0
			a.resolveDirectories(userHome, login, config)
			if a.home != wantHome || a.unitBase != wantBase || a.unitDir != wantUnit || homes != 1 || logins != wantLogins {
				t.Fatal("recording the spelling changed the resolution or its inputs")
			}
			a.inspectFile = func(path string) (os.FileInfo, error) {
				if path == target {
					reads++
				}
				return os.Lstat(path)
			}
			a.owned = func(path string, _ os.FileInfo) bool {
				if path != target {
					return true
				}
				checks++
				return !tc.foreign
			}
			_, err = a.Plan(t.Context(), d)
			msg := ServiceDirectoryFailure(err).Message()
			// First prove where a suggested command would lead in a shell.
			suggested := command.FindStringSubmatch(msg)
			if suggested != nil && suggested[1] != "DIR" {
				value := map[string]string{"HOME": home, "XDG_CONFIG_HOME": config}[suggested[1]]
				reached, reachedErr := os.Stat(value + suggested[2])
				refused, refusedErr := os.Lstat(target)
				if reachedErr != nil || refusedErr != nil || !os.SameFile(reached, refused) {
					t.Fatal("suggested command leads to a directory other than the refused one")
				}
			}
			detail := "owner: not_current_uid"
			if tc.mode&0o022 != 0 {
				detail = fmt.Sprintf("mode: %04o", tc.mode)
			}
			text := fmt.Sprint(err)
			if !errors.Is(err, ErrServiceOwnershipConflict) || !strings.HasSuffix(text, ":"+detail) || strings.Contains(text, "private-") || reads != 1 || checks != 1 {
				t.Fatal("lost the refusal, its safe detail or the single observation")
			}
			if !strings.HasSuffix(tc.target, "default.target.wants") && len(m.calls) != 0 {
				t.Fatal("unsafe path reached manager")
			}
			if strings.Contains(msg, "private-") || strings.Contains(msg, parent) || strings.Contains(msg, "..") || strings.ContainsAny(msg, "\r\n\t") {
				t.Fatal("advice exposed the private spelling")
			}
			opening := "The group or others can write to "
			if tc.foreign {
				opening = "You do not own "
			}
			if !strings.HasPrefix(msg, opening+tc.location+". ") {
				t.Fatal("advice does not name the refused position")
			}
			if tc.command == "" {
				if strings.Contains(msg, "chmod") || strings.Contains(msg, "DIR") || strings.Contains(msg, "${") {
					t.Fatal("advice suggested a command for an uncertain or foreign directory")
				}
			} else if strings.Count(msg, "chmod") != 1 || !strings.HasSuffix(msg, `run chmod go-w -- "`+tc.command+`" then try again.`) {
				t.Fatal("safe advice lost its exact command")
			}
			if strings.Contains(tc.location, "your effective") && strings.Contains(msg, "$") {
				t.Fatal("uncertain advice refers to a variable as if it named the directory")
			}
			if info, statErr := os.Lstat(target); statErr != nil || info.Mode().Perm() != tc.mode {
				t.Fatal("refusal changed permissions")
			}
		})
	}
}
