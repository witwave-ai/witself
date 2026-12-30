package localcell

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"strings"

	"github.com/witwave-ai/witself/internal/store"
)

// credentialPurpose is a closed custody selector. A caller cannot supply a role,
// path or connection URL, and no selected runtime purpose falls back to bootstrap.
type credentialPurpose uint8

const (
	credentialBootstrap credentialPurpose = iota
	credentialServer
	credentialWorker
	credentialMaintenance
	credentialSnapshot
	credentialLegacy
	credentialMigrator
)

const installerMigratorRole = "witself_sync_migrator"

// openPrincipalCredentialFile permits replacement tests at the inspected-file open boundary.
// The read open avoids blocking on a FIFO and can wait out a conflicting lease
// on a regular file before the caller checks the opened handle.
var openPrincipalCredentialFile = func(ctx context.Context, path string, _ int, _ os.FileMode) (*os.File, error) {
	return openPrivateReader(ctx, path)
}

var principalCredentialPurposes = [...]credentialPurpose{
	credentialServer, credentialWorker, credentialMaintenance,
	credentialSnapshot, credentialLegacy, credentialMigrator,
}

func credentialRole(purpose credentialPurpose) (string, error) {
	switch purpose {
	case credentialBootstrap:
		return "localcell", nil
	case credentialServer:
		return string(store.SyncPrincipalServer), nil
	case credentialWorker:
		return string(store.SyncPrincipalWorker), nil
	case credentialMaintenance:
		return string(store.SyncPrincipalMaintenance), nil
	case credentialSnapshot:
		return string(store.SyncPrincipalSnapshot), nil
	case credentialLegacy:
		return string(store.SyncPrincipalLegacy), nil
	case credentialMigrator:
		return installerMigratorRole, nil
	default:
		return "", ErrLocalPrincipalCredentialsRefused
	}
}

func credentialPathParts(purpose credentialPurpose) ([]string, error) {
	role, err := credentialRole(purpose)
	if err != nil {
		return nil, err
	}
	if purpose == credentialBootstrap {
		return []string{"run", "postgres.password"}, nil
	}
	return []string{"run", "credentials", role}, nil
}

func (c *Cell) credentialPath(purpose credentialPurpose) (string, error) {
	parts, err := credentialPathParts(purpose)
	if err != nil {
		return "", err
	}
	return c.path(parts...), nil
}

func (c *Cell) credentialPassword(ctx context.Context, m *Manifest, purpose credentialPurpose) (string, error) {
	if err := validatePrincipalLayout(m); err != nil {
		return "", err
	}
	if purpose == credentialBootstrap {
		return c.password(ctx)
	}
	if m.PrincipalLayoutVersion == 0 {
		return "", ErrLocalPrincipalCredentialsRefused
	}
	path, err := c.credentialPath(purpose)
	if err != nil {
		return "", err
	}
	for _, directory := range []string{c.cfg.Root, c.path("run"), c.path("run", "credentials")} {
		if privateDir(directory, false) != nil {
			return "", ErrLocalPrincipalCredentialsRefused
		}
	}
	before, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, before) || !privatePrincipalCredential(path, before) {
		// Windows FileInfo resolves its file ID lazily from the pathname. The
		// self-comparison pins it before the open, so a replacement that takes
		// the pathname afterwards fails the identity check below.
		return "", ErrLocalPrincipalCredentialsRefused
	}
	f, err := openPrincipalCredentialFile(ctx, path, os.O_RDONLY, 0)
	if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
		return "", cut
	} else if err != nil {
		return "", ErrLocalPrincipalCredentialsRefused
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || !privatePrincipalCredential(path, opened) {
		return "", ErrLocalPrincipalCredentialsRefused
	}
	data, err := io.ReadAll(io.LimitReader(f, 129))
	after, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !os.SameFile(opened, after) || !privatePrincipalCredential(path, after) {
		return "", ErrLocalPrincipalCredentialsRefused
	}
	value := strings.TrimSuffix(string(data), "\n")
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) != 32 || len(data) != 44 || data[len(data)-1] != '\n' {
		return "", ErrLocalPrincipalCredentialsRefused
	}
	return value, nil
}

func privatePrincipalCredential(path string, info os.FileInfo) bool {
	if !info.Mode().IsRegular() || info.Size() != 44 || !privatePassword(path, info) {
		return false
	}
	if runtime.GOOS == "windows" {
		// privatePassword and openPrivateFile enforce the current user's protected
		// DACL and reject reparse points, including at the open handle boundary.
		return true
	}
	// Stat_t differs by OS. Read only its public UID/link fields so this common
	// source retains the native Windows implementation without Unix syscall types.
	stat := reflect.ValueOf(info.Sys())
	if stat.Kind() != reflect.Pointer || stat.IsNil() {
		return false
	}
	stat = stat.Elem()
	if stat.Kind() != reflect.Struct {
		return false
	}
	uid, links := stat.FieldByName("Uid"), stat.FieldByName("Nlink")
	return uid.IsValid() && uid.CanUint() && uid.Uint() == uint64(os.Geteuid()) &&
		links.IsValid() && links.CanUint() && links.Uint() == 1
}

// makePrincipalPasswords never rotates one side of a database/file pair. A full
// published set can be reused after authentication; a partial set needs explicit
// recovery and cannot become launchable by generating the missing values.
func (c *Cell) makePrincipalPasswords(ctx context.Context, m *Manifest) error {
	if validatePrincipalLayout(m) != nil || m.PrincipalLayoutVersion == 0 {
		return ErrLocalPrincipalCredentialsRefused
	}
	if privateDir(c.cfg.Root, false) != nil || privateDir(c.path("run"), false) != nil ||
		privateDir(c.path("run", "credentials"), true) != nil {
		return ErrLocalPrincipalCredentialsRefused
	}
	entries, err := os.ReadDir(c.path("run", "credentials"))
	if err != nil {
		return ErrLocalPrincipalCredentialsRefused
	}
	allowed := make(map[string]bool, len(principalCredentialPurposes))
	for _, purpose := range principalCredentialPurposes {
		role, _ := credentialRole(purpose)
		allowed[role] = true
	}
	for _, entry := range entries {
		if !allowed[entry.Name()] {
			return ErrLocalPrincipalCredentialsRefused
		}
	}
	present := 0
	for _, purpose := range principalCredentialPurposes {
		path, _ := c.credentialPath(purpose)
		if _, err := os.Lstat(path); err == nil {
			present++
		} else if !errors.Is(err, os.ErrNotExist) {
			return ErrLocalPrincipalCredentialsRefused
		}
	}
	if present != 0 && present != len(principalCredentialPurposes) {
		return ErrLocalPrincipalCredentialsRefused
	}
	if present != 0 {
		return c.validatePrincipalPasswords(ctx, m)
	}
	for _, purpose := range principalCredentialPurposes {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return ErrLocalPrincipalCredentialsRefused
		}
		path, _ := c.credentialPath(purpose)
		if err := writeAtomicBytes(path, []byte(base64.RawURLEncoding.EncodeToString(secret[:])+"\n"), nil); err != nil {
			return ErrLocalPrincipalCredentialsRefused
		}
	}
	return c.validatePrincipalPasswords(ctx, m)
}

func (c *Cell) validatePrincipalPasswords(ctx context.Context, m *Manifest) error {
	if validatePrincipalLayout(m) != nil || m.PrincipalLayoutVersion == 0 || privateDir(c.path("run", "credentials"), false) != nil {
		return ErrLocalPrincipalCredentialsRefused
	}
	entries, err := os.ReadDir(c.path("run", "credentials"))
	if err != nil || len(entries) != len(principalCredentialPurposes) {
		return ErrLocalPrincipalCredentialsRefused
	}
	seen := make(map[string]bool, len(principalCredentialPurposes))
	for _, purpose := range principalCredentialPurposes {
		value, err := c.credentialPassword(ctx, m, purpose)
		if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
			return cut
		} else if err != nil || seen[value] {
			return ErrLocalPrincipalCredentialsRefused
		}
		seen[value] = true
	}
	return nil
}

func (c *Cell) principalDSN(ctx context.Context, m *Manifest, purpose credentialPurpose) (string, error) {
	password, err := c.credentialPassword(ctx, m, purpose)
	if err != nil {
		return "", err
	}
	role, err := credentialRole(purpose)
	if err != nil {
		return "", err
	}
	dsn := url.URL{Scheme: "postgres", Host: addr(m.Ports.Postgres), Path: "/" + localDatabaseName,
		User: url.UserPassword(role, password), RawQuery: localDatabaseQuery}
	if purpose == credentialMigrator {
		// Goose opens new physical connections from this DSN. The startup option
		// applies owner custody to every connection, not just the initial pool.
		query := dsn.Query()
		query.Set("options", "-c role="+string(store.SyncPrincipalOwner))
		// PostgreSQL URI parameters use percent escapes; pgx/libpq preserve a
		// literal plus rather than decoding form-encoded spaces. A plus here
		// would make PostgreSQL interpret the startup parameter as "+role".
		dsn.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	}
	return dsn.String(), nil
}
