// Package hostentry maps checked payload generations to the service host's paths.
package hostentry

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	// BinaryName is the executable in the service_host role.
	BinaryName = "witself-service-host"

	hostRole     = "service_host"
	postgresRole = "postgresql"
	serverRole   = "server"
	workerRole   = "worker"
	postgresBin  = "postgresql/bin"
)

var (
	generationName   = regexp.MustCompile(`^stable-[1-9][0-9]{0,19}-[0-9a-f]{16}$`)
	errInvalidLayout = errors.New("localcell: invalid service host generation layout")
)

// Layout is the host path and configuration for one verified generation.
type Layout struct {
	Config localcell.Config
	Host   string
}

// Map accepts a checked canonical root and a verified generation. It uses only
// the supplied inventory. The caller owns active selection and byte checks.
func Map(root string, generation trust.Generation) (Layout, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !generationName.MatchString(generation.Name) {
		return Layout{}, errInvalidLayout
	}
	dir := filepath.Join(root, "payload", generation.Name)
	host := memberPath(dir, hostRole, roleExecutable(hostRole))
	if generation.Host != filepath.ToSlash(memberPath("", hostRole, roleExecutable(hostRole))) {
		return Layout{}, errInvalidLayout
	}
	var binaries localcell.Binaries
	seen := make(map[string]bool)
	for _, component := range generation.Components {
		role := component.Component.Role
		switch role {
		case hostRole, postgresRole, serverRole, workerRole:
		default:
			continue
		}
		if seen[role] || component.Directory != role {
			return Layout{}, errInvalidLayout
		}
		executables, ok := declaredExecutables(role, component.Component.Inventory)
		if !ok {
			return Layout{}, errInvalidLayout
		}
		if role == postgresRole {
			if !hasPostgresPrograms(executables) {
				return Layout{}, errInvalidLayout
			}
			binaries.PostgresDir = memberPath(dir, postgresRole, postgresBin)
		} else {
			entry := roleExecutable(role)
			if !soleExecutable(executables, entry) {
				return Layout{}, errInvalidLayout
			}
			switch role {
			case serverRole:
				binaries.Server = memberPath(dir, serverRole, entry)
			case workerRole:
				binaries.Worker = memberPath(dir, workerRole, entry)
			}
		}
		seen[role] = true
	}
	if len(seen) != 4 {
		return Layout{}, errInvalidLayout
	}
	return Layout{Config: localcell.Config{Root: root, Binaries: binaries, Jobs: []string{}}, Host: host}, nil
}

func declaredExecutables(role string, inventory []trust.InventoryEntry) ([]string, bool) {
	seen := make(map[string]bool)
	var executables []string
	for _, entry := range inventory {
		if !trust.ValidPath(entry.Path) || !strings.HasPrefix(entry.Path, role+"/") || seen[entry.Path] {
			return nil, false
		}
		seen[entry.Path] = true
		if entry.Executable {
			executables = append(executables, entry.Path)
		}
	}
	return executables, true
}

func soleExecutable(executables []string, required string) bool {
	return len(executables) == 1 && executables[0] == required
}

func hasPostgresPrograms(executables []string) bool {
	declared := make(map[string]bool, len(executables))
	for _, entry := range executables {
		declared[entry] = true
	}
	for _, program := range [...]string{"postgres", "initdb", "pg_ctl", "psql", "createdb", "pg_controldata"} {
		if !declared[postgresBin+"/"+program] {
			return false
		}
	}
	return true
}

func memberPath(dir, role, entry string) string {
	return filepath.Join(dir, role, filepath.FromSlash(entry))
}

func roleExecutable(role string) string {
	if role == hostRole {
		return role + "/" + BinaryName
	}
	return role + "/witself-" + role
}

// HostExecutable is the path of the service host's program below a generation's
// folder. It only joins texts: it reads nothing and checks nothing.
func HostExecutable(root, generation string) string {
	return memberPath(filepath.Join(root, "payload", generation), hostRole, roleExecutable(hostRole))
}

// EntryPath is the path of the link in the root that names an installation's
// service host. It only joins texts: it reads nothing and checks nothing.
func EntryPath(root string) string {
	return filepath.Join(root, BinaryName)
}

// ExecutableLayout derives the physical root and generation from an executable
// path supplied by the OS. It performs no filesystem reads.
func ExecutableLayout(executable string) (root, generation string, ok bool) {
	if !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return "", "", false
	}
	dir := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	payload := filepath.Dir(dir)
	if filepath.Base(payload) != "payload" || !generationName.MatchString(filepath.Base(dir)) ||
		executable != memberPath(dir, hostRole, roleExecutable(hostRole)) {
		return "", "", false
	}
	return filepath.Dir(payload), filepath.Base(dir), true
}

// ComponentBinary gives the path the helper may accept for the named role in
// the derived layout. Only the server and worker have this launch path.
func ComponentBinary(root, generation, role string) string {
	switch role {
	case serverRole, workerRole:
		return memberPath(filepath.Join(root, "payload", generation), role, roleExecutable(role))
	default:
		return ""
	}
}
