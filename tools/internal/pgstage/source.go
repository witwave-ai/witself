// Package pgstage checks the offline PostgreSQL runtime staging evidence.
package pgstage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
)

const (
	sourceVersion = "16.16"
	sourceName    = "postgresql-" + sourceVersion + ".tar.bz2"
	sourceSHA256  = "9d5cd8633043b75740d5d59749c6b7365e6aeb53c47098b1a5e80bb18f87881a"
	logicalPrefix = "/witself-logical-prefix/postgresql"
)

var (
	sourcePattern  = regexp.MustCompile(`^postgresql-16\.([0-9]+)\.tar\.bz2$`)
	windowsPattern = regexp.MustCompile(`^postgresql-16\.([0-9]+)-[0-9]+-windows-x64-binaries\.zip$`)
	digestPattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func minorFor(pattern *regexp.Regexp, name string) (int, error) {
	match := pattern.FindStringSubmatch(name)
	if match == nil {
		return 0, errors.New("unparseable release basename")
	}
	return strconv.Atoi(match[1])
}

func sourceRelease(name, windowsLocator, isa string, currentMinor int) (string, error) {
	minor, err := minorFor(sourcePattern, name)
	if err != nil {
		return "", errors.New("invalid source release")
	}
	locator, err := url.Parse(windowsLocator)
	if err != nil || locator.Scheme != "https" || locator.Host == "" {
		return "", errors.New("invalid Windows release locator")
	}
	windowsMinor, err := minorFor(windowsPattern, path.Base(locator.Path))
	if err != nil {
		return "", errors.New("invalid Windows release locator")
	}
	if minor < windowsMinor {
		return "", errors.New("source release below Windows")
	}
	if minor != currentMinor || fmt.Sprintf("postgresql-16.%d.tar.bz2", minor) != name {
		return "", errors.New("source release is not current")
	}
	if isa != "x86_64-linux-gnu" {
		return "", errors.New("unexpected compiler target")
	}
	return fmt.Sprintf("16.%d", minor), nil
}

func verifySourceDigest(source io.Reader, approved string) error {
	if !digestPattern.MatchString(approved) {
		return errors.New("invalid source digest pin")
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, source); err != nil {
		return errors.New("source read failed")
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != approved {
		return errors.New("source digest mismatch")
	}
	return nil
}

func requireAbsentPrefix(prefix string) error {
	if _, err := os.Lstat(prefix); !errors.Is(err, os.ErrNotExist) {
		return errors.New("logical prefix is not absent")
	}
	return nil
}
