package probe

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	orderArg                          = "--localcell-update-probe"
	orderEnv                          = "WITSELF_LOCALCELL_UPDATE_ORDER"
	orderVersion                      = 1
	maxOrderSize                      = 8192
	errProgramOrder programOrderError = "update probe: invalid program order"
)

type programOrderError string

func (err programOrderError) Error() string { return string(err) }

// ProgramConnection carries the candidate connection details that are not in Binding.
// The directory is named by its absolute path and physical identity.
type ProgramConnection struct {
	Directory          string `json:"directory"`
	Device             uint64 `json:"device"`
	Inode              uint64 `json:"inode"`
	Socket             string `json:"socket"`
	Password           []byte `json:"password"`
	PostmasterPID      int    `json:"postmaster_pid"`
	PostmasterCreation string `json:"postmaster_creation"`
	PostmasterStart    int64  `json:"postmaster_start"`
}

type programOrder struct {
	Version          int                    `json:"version"`
	Binding          Binding                `json:"binding"`
	Deadline         time.Time              `json:"deadline"`
	Hold             time.Time              `json:"hold_deadline"`
	Connection       ProgramConnection      `json:"connection"`
	Migration        *update.MigrationRange `json:"migration,omitempty"`
	migrationRequest **MigrationRequest
}

// ProgramOrderReader selects the restricted entry by its sole argument.
// A nil supplier selects ordinary startup without looking at the environment.
func ProgramOrderReader(args []string) func() *Request {
	read := programOrderReader(args, false)
	if read == nil {
		return nil
	}
	return func() *Request { request, _ := read(); return request }
}

// ServerProgramOrderReader admits the server's migration role as well as proofs.
func ServerProgramOrderReader(args []string) func() (*Request, *MigrationRequest) {
	return programOrderReader(args, true)
}

func programOrderReader(args []string, server bool) func() (*Request, *MigrationRequest) {
	if len(args) != 1 || args[0] != orderArg {
		return nil
	}
	return func() (*Request, *MigrationRequest) {
		raw := os.Getenv(orderEnv)
		if os.Unsetenv(orderEnv) != nil {
			return nil, nil
		}
		order, ok := decodeProgramOrder(raw)
		if !ok || (!server && order.Migration != nil) {
			return nil, nil
		}
		var migration *MigrationRequest
		order.migrationRequest = &migration
		request := readProgramOrder(order)
		return request, migration
	}
}

// BuildProgramOrder returns arguments after argv[0] and the full environment
// for a restricted program. The caller supplies the rest of the environment.
func BuildProgramOrder(grant Grant, hold time.Time, connection ProgramConnection, inherited []string) (args, environment []string, err error) {
	return buildProgramOrder(programOrder{Version: orderVersion, Binding: grant.Binding, Deadline: grant.Expires.UTC(),
		Hold: hold.UTC(), Connection: connection}, inherited)
}

func buildProgramOrder(order programOrder, inherited []string) (args, environment []string, err error) {
	if !order.valid() {
		return nil, nil, errProgramOrder
	}
	raw, err := json.Marshal(order)
	if err != nil || len(raw) > maxOrderSize {
		return nil, nil, errProgramOrder
	}
	for _, entry := range inherited {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" || name == orderEnv || strings.HasPrefix(name, "PG") || strings.ContainsRune(entry, 0) {
			return nil, nil, errProgramOrder
		}
	}
	return []string{orderArg}, append(append([]string(nil), inherited...), orderEnv+"="+string(raw)), nil
}

func decodeProgramOrder(raw string) (programOrder, bool) {
	var order programOrder
	if len(raw) > maxOrderSize || json.Unmarshal([]byte(raw), &order) != nil || !order.valid() {
		return programOrder{}, false
	}
	// Re-encoding rejects missing, unknown, or repeated members and alternate spellings.
	canonical, err := json.Marshal(order)
	if err != nil || !bytes.Equal(canonical, []byte(raw)) {
		return programOrder{}, false
	}
	return order, true
}

func (order programOrder) valid() bool {
	b, c := order.Binding, order.Connection
	if order.Version != orderVersion || !validUpdateProbeBinding(b) ||
		!order.validRole() ||
		order.Deadline.Location() != time.UTC || order.Hold.Location() != time.UTC ||
		order.Deadline.UnixMicro() <= 0 || !order.Hold.After(order.Deadline) ||
		!orderText(c.Directory, 4095) || !path.IsAbs(c.Directory) || path.Clean(c.Directory) != c.Directory || c.Directory == "/" ||
		c.Device == 0 || c.Inode == 0 || !update.ValidProcessNumber(int64(c.PostmasterPID)) ||
		c.PostmasterStart <= 0 || len(c.Password) == 0 || len(c.Password) > 1024 || bytes.ContainsRune(c.Password, 0) {
		return false
	}
	port, ok := strings.CutPrefix(c.Socket, ".s.PGSQL.")
	n, err := strconv.ParseUint(port, 10, 16)
	if !ok || err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
		return false
	}
	for _, member := range [...]string{b.Installation, b.Challenge, b.Process.Instance, b.Process.Image,
		b.Candidate.Identity, b.Candidate.DefaultAccount, c.PostmasterCreation} {
		if len(member) > 256 || !liveRecordMember(member) {
			return false
		}
	}
	return orderText(b.Candidate.Database, 63) && orderText(b.Candidate.Role, 63)
}

func (order programOrder) validRole() bool {
	if order.Migration != nil {
		return order.Binding.Process.Role == MigratorRole && order.Binding.Candidate.Role == migrationLogin && order.Migration.Valid()
	}
	return order.Binding.Process.Role == ServerRole || order.Binding.Process.Role == WorkerRole
}

func orderText(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}
