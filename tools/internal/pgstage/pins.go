package pgstage

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	sourceEpoch = 1794256078
	sourceMajor = 16
	floor       = "floor"
	native      = "native"
	absent      = "absent"
	present     = "present"
	floorGlibc  = "2.35"
	nativeGlibc = "2.39"
	licenseRoot = "postgresql/share/licenses/"
)

type download struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   uint64 `json:"size"`
	SHA256 string `json:"sha256"`
}

type debPin struct {
	download
	Architecture string `json:"architecture"`
	Version      string `json:"version"`
}

type buildPins struct {
	Source       download   `json:"source"`
	Epoch        uint64     `json:"source_date_epoch"`
	CurrentMinor int        `json:"current_minor"`
	CheckedOn    string     `json:"checked_on"`
	VersionPage  string     `json:"version_page"`
	Licenses     []download `json:"licenses"`
	Image        string     `json:"image"`
	Snapshot     string     `json:"package_snapshot"`
	Packages     []debPin   `json:"packages"`
}

type notice struct {
	Path   string   `json:"path"`
	Source string   `json:"source"`
	Spans  [][2]int `json:"spans"`
	SHA256 string   `json:"sha256"`
	Size   uint64   `json:"size"`
	Reason string   `json:"reason"`
}

//go:embed notices.json
var noticeTable []byte

var licenseFiles = map[string]string{
	snowballNoticeSource:               "snowball-COPYING",
	"notice/boost-1.0/LICENSE_1_0.txt": "boost-LICENSE_1_0.txt",
	"notice/icu-79.1/LICENSE":          "icu-LICENSE",
}

func notices() ([]notice, error) {
	var rows []notice
	if err := json.Unmarshal(noticeTable, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

var (
	packageName    = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
	packageVersion = regexp.MustCompile(`^[0-9][a-zA-Z0-9.+:~-]*$`)
	packagePath    = regexp.MustCompile(`^[A-Za-z0-9_./+~-]+\.deb$`)
	licenseURL     = regexp.MustCompile(`^https://raw\.githubusercontent\.com/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+/[a-f0-9]{40}/[A-Za-z0-9_.-]+$`)
	errPins        = errors.New("invalid PostgreSQL build pins")
)

// readRecord checks the JSON profile (including duplicate keys). Check exact
// spellings and presence too, before encoding/json can fold field names.
func readPins(file string) (buildPins, error) {
	var p buildPins
	raw, err := readRecord[json.RawMessage](file)
	if err != nil {
		return p, err
	}
	obj, err := stageObject(raw, "source", "source_date_epoch", "current_minor", "checked_on", "version_page", "licenses", "image", "package_snapshot", "packages")
	if err != nil {
		return p, errPins
	}
	shape := func(r json.RawMessage) (bool, error) {
		_, e := stageObject(r, "name", "url", "size", "sha256")
		return e == nil, e
	}
	if _, err := shape(obj["source"]); err != nil {
		return p, errPins
	}
	if _, err := stageArray(obj["licenses"], 3, shape); err != nil {
		return p, errPins
	}
	if _, err := stageArray(obj["packages"], 33, func(r json.RawMessage) (bool, error) {
		_, e := stageObject(r, "name", "url", "size", "sha256", "architecture", "version")
		return e == nil, e
	}); err != nil {
		return p, errPins
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, errPins
	}
	return p, p.validate()
}

func (p buildPins) validate() error {
	if p.Source.Name != sourceName || p.Source.SHA256 != sourceSHA256 || p.Source.Size == 0 ||
		p.Source.URL != "https://ftp.postgresql.org/pub/source/v"+sourceVersion+"/"+sourceName ||
		p.Epoch != sourceEpoch || fmt.Sprintf("%d.%d", sourceMajor, p.CurrentMinor) != sourceVersion ||
		p.VersionPage != "https://www.postgresql.org/support/versioning/" ||
		!strings.HasPrefix(p.Image, "ubuntu@sha256:") || !digestPattern.MatchString(strings.TrimPrefix(p.Image, "ubuntu@sha256:")) ||
		len(p.Licenses) != len(licenseFiles) || len(p.Packages) != 33 {
		return errPins
	}
	if _, err := time.Parse(time.DateOnly, p.CheckedOn); err != nil {
		return errPins
	}
	if _, err := time.Parse("20060102T150405Z", p.Snapshot); err != nil {
		return errPins
	}
	rows, err := notices()
	if err != nil {
		return err
	}
	external := map[string]notice{}
	for _, n := range rows {
		if name, ok := licenseFiles[n.Source]; ok {
			external[name] = n
		}
	}
	seen := map[string]bool{p.Source.Name: true}
	for _, d := range p.Licenses {
		n, ok := external[d.Name]
		if !ok || seen[d.Name] || !licenseURL.MatchString(d.URL) || d.Size != n.Size || d.SHA256 != n.SHA256 {
			return errPins
		}
		seen[d.Name] = true
	}
	prefix := "https://snapshot.ubuntu.com/ubuntu/" + p.Snapshot + "/pool/"
	for _, d := range p.Packages {
		tail, err := url.PathUnescape(strings.TrimPrefix(d.URL, prefix))
		if err != nil || !strings.HasPrefix(d.URL, prefix) || !packagePath.MatchString(tail) || path.Clean("/"+tail) != "/"+tail ||
			!packageName.MatchString(d.Name) || seen[d.Name] || !packageVersion.MatchString(d.Version) ||
			d.Architecture != "amd64" || d.Size == 0 || !digestPattern.MatchString(d.SHA256) {
			return errPins
		}
		seen[d.Name] = true
	}
	return nil
}

// WritePlan emits the pinned inputs as tab-separated data for the host.
func WritePlan(file string, w io.Writer) error {
	p, err := readPins(file)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(w, "%d\t%s\t%s\t%s\n", p.Epoch, p.Source.Name, archiveName, p.Image); err != nil {
		return err
	}
	files := append([]download{p.Source}, p.Licenses...)
	for _, deb := range p.Packages {
		d := deb.download
		d.Name += ".deb"
		files = append(files, d)
	}
	for _, d := range files {
		if _, err = fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", d.Name, d.URL, d.Size, d.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// WritePackages emits the expected package changes for comparison with dpkg.
func WritePackages(file string, w io.Writer) error {
	p, err := readPins(file)
	if err != nil {
		return err
	}
	for _, d := range p.Packages {
		if _, err = fmt.Fprintf(w, "%s\t%s\t%s\n", d.Name, d.Architecture, d.Version); err != nil {
			return err
		}
	}
	return nil
}
