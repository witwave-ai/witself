package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/version"
)

const newestReleaseURL = "https://api.github.com/repos/witwave-ai/witself/releases/latest"

// Only a plain release version has an update. A development or snapshot build
// is not one, so it is never replaced.
var updateVersionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

type updateOrigin int

const (
	updateOriginUnknown updateOrigin = iota
	updateOriginInstaller
	updateOriginHomebrew
)

// programUpdater holds what an update asks of the machine and the network.
type programUpdater struct {
	version    string
	executable func() (string, error)
	newest     func(context.Context) (string, error)
	install    func(ctx context.Context, dir, tag string, progress io.Writer) error
	cells      func(context.Context) []install.RegisteredCell
	out        io.Writer
	errOut     io.Writer
}

func updateCmd(args []string) int {
	return newProgramUpdater().run(context.Background(), args)
}

func newProgramUpdater() programUpdater {
	return programUpdater{
		version:    version.Version,
		executable: os.Executable,
		newest: func(ctx context.Context) (string, error) {
			return newestRelease(ctx, newestReleaseURL)
		},
		install: func(ctx context.Context, dir, tag string, progress io.Writer) error {
			return runInstaller(ctx, dir, tag, progress, os.Environ())
		},
		cells:  install.RegisteredCells,
		out:    os.Stdout,
		errOut: os.Stderr,
	}
}

func (u programUpdater) run(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(u.errOut)
	check := fs.Bool("check", false, "only say whether a newer version exists")
	fs.Usage = func() {
		u.say(u.errOut, "usage: witself update [--check]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		u.say(u.errOut, "witself: update takes no arguments")
		return 2
	}

	have, ok := parseReleaseVersion(u.version)
	if !ok {
		u.say(u.errOut, "witself: this is a development build (%s); only a released version can be updated", u.version)
		return 1
	}
	path, err := u.executable()
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		u.say(u.errOut, "witself: could not find the installed program: %v", err)
		return 1
	}
	tag, err := u.newest(ctx)
	if err != nil {
		u.say(u.errOut, "witself: could not find out the newest version: %v", err)
		return 1
	}
	newest, ok := parseReleaseVersion(tag)
	if !ok {
		u.say(u.errOut, "witself: the newest release has an unexpected name")
		return 1
	}
	if !newest.newerThan(have) {
		u.say(u.out, "Witself %s is up to date.", have)
		return 0
	}

	origin := originOf(path)
	if *check {
		u.say(u.out, "Witself %s is available. This is %s.", newest, have)
		switch origin {
		case updateOriginHomebrew:
			u.say(u.out, "Update it with: brew upgrade witself")
		case updateOriginInstaller:
			u.say(u.out, "Update it with: witself update")
		default:
			u.say(u.out, "Update it the way it was installed.")
		}
		return 0
	}
	cells := u.cells(ctx)
	for _, cell := range cells {
		if cell.Open {
			u.say(u.errOut, "witself: an update of the local cell at %s is running or waits for your decision. Nothing was changed.", cell.Root)
			u.say(u.errOut, "Run witself local status with --root and this path, and do what it says. Then run this command again.")
			return 1
		}
	}
	switch origin {
	case updateOriginInstaller:
	case updateOriginHomebrew:
		u.say(u.errOut, "witself: %s is available, but Homebrew installed this copy (%s). Nothing was changed.", newest, have)
		u.say(u.errOut, "Update it with: brew upgrade witself")
		return 1
	default:
		u.say(u.errOut, "witself: %s is available, but the Witself installer did not install this copy (%s, %s). Nothing was changed.", newest, have, path)
		u.say(u.errOut, "Update it the way it was installed.")
		return 1
	}
	if err := u.install(ctx, filepath.Dir(path), "v"+newest.String(), u.errOut); err != nil {
		u.say(u.errOut, "witself: the update to %s did not succeed: %v", newest, err)
		return 1
	}
	u.say(u.out, "Updated Witself from %s to %s.", have, newest)
	u.say(u.out, "A dashboard or AI tool that is running now uses the new version after its next start.")
	for _, cell := range cells {
		u.say(u.out, "The local cell at %s keeps the release that is installed there. This command did not change it.", cell.Root)
	}
	return 0
}

func (u programUpdater) say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format+"\n", args...)
}

type releaseVersion [3]int

func (v releaseVersion) String() string {
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2])
}

func (v releaseVersion) newerThan(other releaseVersion) bool {
	for i := range v {
		if v[i] != other[i] {
			return v[i] > other[i]
		}
	}
	return false
}

func parseReleaseVersion(text string) (releaseVersion, bool) {
	match := updateVersionPattern.FindStringSubmatch(text)
	if match == nil {
		return releaseVersion{}, false
	}
	var v releaseVersion
	for i := range v {
		number, err := strconv.Atoi(match[i+1])
		if err != nil {
			return releaseVersion{}, false
		}
		v[i] = number
	}
	return v, true
}

// newestRelease asks the address the installers ask.
func newestRelease(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "witself/"+version.Version)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub answered %d", response.StatusCode)
	}
	var release struct {
		Tag string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&release); err != nil {
		return "", errors.New("GitHub's answer could not be read")
	}
	return release.Tag, nil
}

// originOf tells who owns the program at a path without symbolic links. The
// installers put their ws alias beside it. Homebrew does too, so it is asked
// first: by its directory, or by the receipt it leaves in every version's
// directory, because the Cellar itself may be a link to another place.
func originOf(path string) updateOrigin {
	for _, element := range strings.Split(filepath.ToSlash(path), "/") {
		if element == "Cellar" || element == "Caskroom" {
			return updateOriginHomebrew
		}
	}
	receipt := filepath.Join(filepath.Dir(filepath.Dir(path)), "INSTALL_RECEIPT.json")
	if _, err := os.Lstat(receipt); !errors.Is(err, os.ErrNotExist) {
		return updateOriginHomebrew
	}
	if installerOwns(path) {
		return updateOriginInstaller
	}
	return updateOriginUnknown
}

func runInstaller(ctx context.Context, dir, tag string, progress io.Writer, environ []string) error {
	command, err := installerProcess(ctx, installerEnvironment(environ, dir, tag))
	if err != nil {
		return err
	}
	command.Stdout, command.Stderr = progress, progress
	return command.Run()
}

// installerEnvironment passes the environment on without the installer's own
// settings: this update decides them, not a variable left from an installation.
// PSModulePath goes too, because the one of PowerShell 7 breaks Windows
// PowerShell, which then finds the wrong modules.
func installerEnvironment(environ []string, dir, tag string) []string {
	var kept []string
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if strings.HasPrefix(name, "WS_") || name == "WITSELF_BINARY" || name == "PSMODULEPATH" {
			continue
		}
		kept = append(kept, entry)
	}
	return append(kept, "WS_INSTALL_DIR="+dir, "WS_UPDATE=1", "WS_VERSION="+tag)
}
