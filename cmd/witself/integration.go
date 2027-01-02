package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	runtimepkg "runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/memorycurator"
	"github.com/witwave-ai/witself/internal/memoryhydration"
	"github.com/witwave-ai/witself/internal/nulsafe"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const (
	maxHookInputBytes              = 16 * 1024 * 1024
	captureDetachedFlushEnv        = "WITSELF_CAPTURE_DETACHED_FLUSH"
	detachedFlushMaxDuration       = 2 * time.Minute
	hookForegroundFlushMaxDuration = 3 * time.Second
	foregroundFlushLockMaxWait     = detachedFlushMaxDuration + 30*time.Second
	foregroundFlushLockPollPeriod  = 50 * time.Millisecond
	maxCaptureAppendRequestBytes   = 7 * 1024 * 1024
	maxCaptureAppendBatchEntries   = 100
	maxCaptureFlushSliceEvents     = 256
)

// GUI-backed runtime CLIs can take several seconds to cold-start before their
// MCP subcommand is available. Cursor has exceeded ten seconds on a healthy
// workstation, so keep this capability probe distinct from the fast version
// probe.
const runtimeCLICapabilityProbeTimeout = 30 * time.Second

const witselfExecutableTestEnv = "WITSELF_TEST_EXECUTABLE_PATH"

// Kept as a narrow test seam for the selector-drift race immediately after
// transaction recovery. Ordinary provider-root selection and lock acquisition
// always call genericProviderOperationLockRoot directly.
var genericProviderOperationLockRootAfterRecovery = genericProviderOperationLockRoot

var (
	saveRuntimeIntegrationConfig     = transcriptcapture.SaveConfig
	finalizeRuntimeIntegrationConfig = transcriptcapture.SaveConfig
	removeRuntimeIntegrationConfig   = transcriptcapture.RemoveConfig
	writeTokenOutput                 = local.WriteTokenFile
)

var errSavedAccountTokenFile = errors.New("this token file belongs to a saved account")

func savedTokenOwner(path string) (string, error) {
	return tokenPathOwner(path, false)
}

func tokenOutputOwner(path string) (string, error) {
	return tokenPathOwner(path, true)
}

// checkNewTokenOutput keeps a command that has no account to save into out of
// every saved account, before it asks the server for a token. The descriptor of
// a deleted file still counts for the folder that held it.
func checkNewTokenOutput(command, out string) error {
	switch owner, err := tokenOutputOwner(out); {
	case err != nil:
		return tokenOutputRefused(err)
	case owner != "":
		return tokenOutputError(command, owner)
	}
	return tryTokenOutput(out)
}

// tryTokenOutput refuses a path that cannot be written, before the server makes
// its one-time token. It only asks: to make or open the file would wake a
// program that waits for the token, and to remove it again could remove the
// token of another command. Only the write can say what a link to nothing gives.
func tryTokenOutput(out string) error {
	info, err := os.Stat(out)
	_, linkErr := os.Lstat(out)
	absent := errors.Is(err, os.ErrNotExist)
	switch {
	case out == "" || absent && linkErr == nil || err == nil && !info.Mode().IsRegular() && !info.IsDir():
		return nil
	case err == nil && info.IsDir():
		err = &os.PathError{Op: "open", Path: out, Err: syscall.EISDIR}
	case err == nil || absent:
		err = askTokenOutput(out, absent)
	}
	if err != nil {
		return tokenOutputRefused(err)
	}
	return nil
}

// signupMakesFolder reports whether the signup makes the folder of this file
// itself before it writes the file.
func signupMakesFolder(out string) bool {
	dir, err := filepath.Abs(filepath.Dir(out))
	home, homeErr := local.Home()
	if err != nil || homeErr != nil {
		return false
	}
	home, err = filepath.Abs(home)
	return err == nil && (dir == home || dir == filepath.Join(home, "tokens"))
}

// writeNewTokenOutput asks again: a link can change while the server answers.
func writeNewTokenOutput(out, token string) error {
	if owner, err := tokenOutputOwner(out); err != nil || owner != "" {
		return errTokenOutputChanged
	}
	return writeTokenOutput(out, token)
}

// Follow links on both sides. Input paths can become persistent integration
// settings, while --out is used literally by MkdirAll and WriteTokenFile.
func tokenPathOwner(path string, output bool) (string, error) {
	if path == "" {
		return "", nil
	}
	home, err := local.Home()
	if err != nil {
		return "", nil // No state directory means there is no saved account.
	}
	root := filepath.Join(home, "tokens", "accounts")
	if output {
		root, err = resolveTokenOutput(root)
	} else {
		root, err = cleanCopilotAbsolutePath("saved accounts", root)
	}
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		// A descriptor such as /dev/stdin can point to a pipe with no
		// filesystem name. Only exempt streams when resolution failed.
		if info, statErr := os.Stat(path); statErr == nil && info.Mode()&(os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice) != 0 {
			return "", nil
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		if output {
			resolved, err = resolveTokenOutput(path)
		} else {
			resolved, err = resolveMissingTokenInput(path)
		}
	}
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	// Check directory identity too, for case-insensitive filesystems.
	rootInfo, err := os.Stat(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	leaf := resolved
	for parent := filepath.Dir(resolved); parent != resolved; parent = filepath.Dir(resolved) {
		atRoot := parent == root
		if !atRoot && rootInfo != nil {
			info, err := os.Stat(parent)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			atRoot = os.SameFile(info, rootInfo)
		}
		if atRoot {
			name := filepath.Base(resolved)
			// The legacy operator file sits directly under accounts.
			if stem, ok := strings.CutSuffix(name, ".token"); ok && resolved == leaf {
				if !local.ValidName(stem) {
					return "", fmt.Errorf("%w: invalid legacy account name", errSavedAccountTokenFile)
				}
				return stem, nil
			}
			return name, nil
		}
		resolved = parent
	}
	return "", nil
}

func resolveMissingTokenInput(path string) (string, error) {
	// A new file can have a relative parent. Resolve it before Abs
	// cleans a traversal through a link. The final check still rejects
	// a dangling link in place of the new file.
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if part == ".." {
			dir, file := filepath.Split(path)
			parent, err := filepath.EvalSymlinks(dir)
			if err != nil {
				return "", err
			}
			path = filepath.Join(parent, file)
			break
		}
	}
	return cleanCopilotAbsolutePath("token file", path)
}

// Walk in filesystem order, so a link takes effect before a following "..".
// A missing component is retained, including the target of a dangling link.
// Keep walking in case ".." returns to an existing directory with more links.
func resolveTokenOutput(path string) (string, error) {
	var base string
	for links := 0; links <= 255; links++ {
		path = filepath.FromSlash(path)
		volume := filepath.VolumeName(path)
		path = path[len(volume):]
		root := volume
		if strings.HasPrefix(path, string(filepath.Separator)) {
			root += string(filepath.Separator)
		}
		if base == "" || root != "" {
			start, err := filepath.Abs(root)
			if err != nil {
				return "", err
			}
			base, err = filepath.EvalSymlinks(start)
			if err != nil {
				return "", err
			}
		}
		for path != "" {
			var part string
			part, path, _ = strings.Cut(path, string(filepath.Separator))
			if part == "" || part == "." {
				continue
			}
			next := filepath.Join(base, part)
			info, err := os.Lstat(next)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				base = next
				continue
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			// A relative target starts at the link's parent. Do not Join
			// the unprocessed tail, which could clean across another link.
			path = target + string(filepath.Separator) + path
			break
		}
		if path == "" {
			return base, nil
		}
	}
	return "", errors.New("too many symbolic links in token output path")
}

func savedAccountTokenFile(path string) (bool, error) {
	owner, err := savedTokenOwner(path)
	return owner != "", err
}

func checkIndependentTokenFile(path string, previous transcriptcapture.Config) error {
	owner, err := savedTokenOwner(path)
	if err != nil || owner == "" {
		return err
	}
	return savedAccountFileError(owner, previous)
}

func savedAccountFileError(owner string, previous transcriptcapture.Config) error {
	_, acct, err := local.ResolveAccount(owner)
	if err != nil {
		return fmt.Errorf("%w. Check --account %s: %w", errSavedAccountTokenFile, owner, err)
	}
	if owner == previous.Account && previous.TokenFile != "" {
		// Naming the same account leaves an independent pair in place.
		if savedOwner, err := savedTokenOwner(previous.TokenFile); err != nil || savedOwner == "" {
			return fmt.Errorf("%w. Use --account %s --token-file= --endpoint= to drop the saved pair and use the account's connection", errSavedAccountTokenFile, owner)
		}
	}
	if acct.Route == nil || previous.Endpoint != "" {
		return fmt.Errorf("%w. Use --account %s --endpoint= and omit --token-file to use the account's connection", errSavedAccountTokenFile, owner)
	}
	return fmt.Errorf("%w. Use --account %s and omit --token-file and --endpoint to follow its route", errSavedAccountTokenFile, owner)
}

func savedPairOwnerError(owner string) error {
	return fmt.Errorf("the saved token file belongs to another account. Use --token-file= to drop the saved pair or --account %s to select its owner", owner)
}

type installConnection struct {
	account, endpoint, tokenFile string
	destination                  string // resolved for this install only, never persisted
	binding                      *local.Account
	bindingErr                   error
	droppedPair                  bool
	migratingFile                bool
}

// Preview and install make the same decision. Only install prints notices,
// and it resolves the record again under the integration lock after recovery.
func resolveInstallConnection(previous transcriptcapture.Config, account, endpoint, tokenFile string, flags map[string]bool) (installConnection, error) {
	var plan installConnection
	if account == "" {
		account = strings.TrimSpace(os.Getenv("WITSELF_ACCOUNT"))
		if account == "" && !flags["account"] {
			account = previous.Account
		}
		if account == "" {
			account = "default"
		}
	}
	plan.account = account
	other := flags["account"] && account != previous.Account
	drop := flags["token-file"] && tokenFile == ""
	plan.droppedPair = previous.TokenFile != "" && (other || drop)
	if tokenFile != "" {
		if err := checkIndependentTokenFile(tokenFile, previous); err != nil {
			return plan, err
		}
	}
	if previous.TokenFile != "" && !plan.droppedPair {
		owner, err := savedTokenOwner(previous.TokenFile)
		if err != nil && !flags["token-file"] {
			return plan, fmt.Errorf("%w; use --token-file= to drop the saved pair", err)
		}
		if owner != "" {
			if owner != previous.Account {
				return plan, savedPairOwnerError(owner)
			}
			// Migrate an older record to the named credential. Never reuse
			// its path as an independent override.
			previous.TokenFile = ""
			plan.migratingFile = tokenFile == ""
		}
	}
	pair := previous.TokenFile != "" && !plan.droppedPair
	if pair && flags["endpoint"] && !sameEndpoint(endpoint, previous.Endpoint) && !flags["token-file"] {
		return plan, fmt.Errorf("the saved token file belongs to another endpoint. To use the account's connection, omit --endpoint and use --account %s --token-file= to drop the saved pair. For another server, also give --token-file for that server", previous.Account)
	}
	if tokenFile != "" && endpoint == "" && (!pair || flags["endpoint"]) {
		return plan, errors.New("give --endpoint for that token file")
	}
	savedEndpoint, savedFile, snapshot := savedInstallConnection(previous, account, flags, tokenFile)
	if !flags["endpoint"] {
		endpoint = savedEndpoint
	}
	if !flags["token-file"] {
		tokenFile = savedFile
	}
	if tokenFile != "" {
		// Read and persist exactly the same path, even for relative input.
		absolute, err := filepath.Abs(tokenFile)
		if err != nil {
			return plan, err
		}
		if absolute != tokenFile {
			if original, err := os.Stat(tokenFile); err == nil {
				cleaned, err := os.Stat(absolute)
				if err != nil || !os.SameFile(original, cleaned) {
					return plan, errors.New("give --token-file without a parent traversal through a symbolic link")
				}
			}
		}
		tokenFile = absolute
	}
	plan.endpoint, plan.tokenFile = endpoint, tokenFile
	if tokenFile != "" {
		if endpoint == "" {
			return plan, errors.New("give --endpoint for that token file")
		}
		if !flags["token-file"] {
			if info, err := os.Stat(tokenFile); err != nil || info.IsDir() {
				return plan, errSavedFileAccess
			}
		}
		return plan, nil
	}
	if snapshot == nil {
		_, acct, err := local.ResolveAccount(account)
		if err != nil {
			// With no address or pair to validate, let transaction recovery
			// and normal agent selection run before requiring a local account.
			if previous.Endpoint != "" || flags["account"] || flags["endpoint"] || flags["token-file"] {
				plan.bindingErr = err
			}
			return plan, nil
		}
		snapshot = &acct
	}
	plan.binding = snapshot
	if endpoint != "" && snapshot.Route != nil {
		if !sameEndpoint(endpoint, snapshot.Route.Endpoint) {
			if flags["endpoint"] {
				if drop && previous.TokenFile != "" && account == previous.Account {
					return plan, fmt.Errorf("this account has a local connection route; omit --endpoint and use --account %s --token-file= to drop the saved pair and follow the route", account)
				}
				if previous.Endpoint != "" && previous.Account == account {
					return plan, errors.New("this account has a local connection route; run the install again with --endpoint= to use it")
				}
				return plan, errors.New("this account has a local connection route; omit --endpoint to use it, or also give --token-file with a token file that is not stored under a saved account")
			}
			// Give a missing agent file its own repair advice first.
			plan.bindingErr = errInstalledEndpoint
			return plan, nil
		}
		plan.endpoint = ""
	}
	return plan, nil
}

var errSavedFileAccess = errors.New("cannot open the saved token file; use --token-file= to drop the saved pair")

// Check access before an install can leave lock files behind. Do not consume
// the credential or open a pipe while planning a refresh.
func checkInstallFileAccess(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if info.Mode()&os.ModeNamedPipe != 0 {
			return nil
		}
		if info.IsDir() {
			return &os.PathError{Op: "read", Path: path, Err: errors.New("is a directory")}
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return file.Close()
}

func (p installConnection) checkFiles(previous transcriptcapture.Config, realm, agent string, flags map[string]bool) error {
	if p.tokenFile != "" {
		err := checkInstallFileAccess(p.tokenFile)
		if err != nil && !flags["token-file"] {
			return errSavedFileAccess
		}
		return err
	}
	if !p.migratingFile || p.binding == nil {
		return nil
	}
	realm, agent = agentSelectors(p.selectors(previous, realm, agent, flags))
	// AgentNames includes the pre-realm fallback supported by ReadAgentToken.
	names, err := local.AgentNames(p.account, realm)
	if err != nil || (agent == "" && len(names) != 0) {
		return nil
	}
	if agent == "" {
		agent = previous.Agent
	}
	if slices.Contains(names, agent) {
		return nil
	}
	path, err := local.AgentTokenPath(p.account, realm, agent)
	if err == nil {
		// A case-insensitive filesystem can resolve a different spelling.
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return p.missingAgentFile(previous, realm, agent)
		}
	}
	return nil
}

func (p installConnection) selectors(previous transcriptcapture.Config, realm, agent string, flags map[string]bool) (string, string) {
	if !flags["realm"] && strings.TrimSpace(os.Getenv("WITSELF_REALM")) == "" {
		realm = previous.Realm
	}
	if !flags["agent"] && strings.TrimSpace(os.Getenv("WITSELF_AGENT")) == "" &&
		!flags["endpoint"] && !flags["token-file"] && !p.droppedPair {
		agent = previous.Agent
	}
	return realm, agent
}

func (p installConnection) missingAgentFile(previous transcriptcapture.Config, realm, agent string) error {
	id := previous.AgentID
	if id == "" || agent != previous.Agent || realm != previous.Realm || p.account != previous.Account {
		id = "AGENT_ID"
	}
	return fmt.Errorf("the old token file in saved-account storage is no longer used. To create the missing file for agent %s, run witself token create --account %s --agent %s. Then reinstall with --endpoint=. Or reinstall with --endpoint URL --token-file FILE using an independent file outside saved-account storage", agent, p.account, id)
}

// A saved token file goes only to the endpoint it was saved with. This pair
// needs no local account and stays until the caller names another account or
// drops it with an empty --token-file. A saved endpoint without a token file
// belongs to the account that was installed, because the token is read by name.
func savedInstallConnection(previous transcriptcapture.Config, name string, flags map[string]bool, tokenFile string) (string, string, *local.Account) {
	otherName := flags["account"] && name != previous.Account
	if previous.TokenFile != "" {
		if otherName || (flags["token-file"] && tokenFile == "") {
			return "", "", nil
		}
		return previous.Endpoint, previous.TokenFile, nil
	}
	if otherName || flags["endpoint"] {
		return "", "", nil
	}
	var acct local.Account
	known := false
	if cfg, err := local.Load(); err == nil {
		acct, known = cfg.Accounts[name]
	}
	if !known {
		if tokenFile != "" { // the caller brings the token; no local account is involved
			return previous.Endpoint, "", nil
		}
		return "", "", nil
	}
	if name != previous.Account || previous.Endpoint == "" ||
		(previous.AccountID != "" && acct.ID != "" && previous.AccountID != acct.ID) {
		return "", "", nil
	}
	return previous.Endpoint, "", &acct
}

// An independent pair requires no local binding. Every other record must
// still name the installed account, even if it follows the current route.
func installedEndpointAccount(cfg transcriptcapture.Config) (*local.Account, error) {
	if cfg.TokenFile != "" {
		owner, err := savedTokenOwner(cfg.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("%w; use --token-file= to drop the saved pair", err)
		}
		if owner == "" {
			return nil, nil
		}
		if owner != cfg.Account {
			return nil, savedPairOwnerError(owner)
		}
	}
	_, acct, err := local.ResolveAccount(cfg.Account)
	if err == nil && ((cfg.AccountID != "" && acct.ID != "" && cfg.AccountID != acct.ID) ||
		(cfg.Endpoint != "" && acct.Route != nil && !sameEndpoint(cfg.Endpoint, acct.Route.Endpoint))) {
		err = errInstalledEndpoint
	}
	if err != nil {
		if cfg.TokenFile != "" {
			return nil, fmt.Errorf("token file for --account %s: %w", cfg.Account, err)
		}
		return nil, err
	}
	return &acct, nil
}

// Resolve before creating locks. After recovery the account and record
// are read again. Only the same account binding can reuse this lookup.
func (p *installConnection) resolveDestination(checked installConnection) error {
	if p.bindingErr != nil {
		return p.bindingErr
	}
	if p.binding == nil {
		p.destination = p.endpoint
		return nil
	}
	if checked.binding != nil && checked.account == p.account && sameConnection(*checked.binding, *p.binding) {
		p.destination = checked.destination
	} else {
		address, err := accountDestination(context.Background(), p.account, *p.binding, connectionLocate)
		if err != nil {
			return err
		}
		p.destination = address
	}
	if p.endpoint != "" && !sameEndpoint(p.endpoint, p.destination) {
		if isLoopbackEndpoint(p.endpoint) {
			return errors.New("this address differs from the account's destination. If this address was a local route that was cleared, run the install again with --endpoint=")
		}
		return errInstalledEndpoint
	}
	return nil
}

// A saved address can constrain where an installed credential is used.
// It cannot replace a directory lookup after a local route is cleared.
func checkedInstalledAccount(ctx context.Context, cfg transcriptcapture.Config, snapshot *local.Account) (*local.Account, error) {
	if snapshot != nil && cfg.Endpoint == "" {
		if err := checkConnectionBinding(cfg.Account, *snapshot, errMCPRouteChanged); err != nil {
			return nil, err
		}
	}
	acct, err := installedEndpointAccount(cfg)
	if err != nil {
		return nil, err
	}
	if snapshot != nil && acct != nil && !sameConnection(*snapshot, *acct) {
		return nil, errMCPRouteChanged
	}
	if acct == nil || acct.Route != nil || cfg.Endpoint == "" {
		return acct, nil
	}
	current, err := accountDestination(ctx, cfg.Account, *acct, connectionLocate)
	if err == nil && !sameEndpoint(cfg.Endpoint, current) {
		err = errInstalledEndpoint
	}
	if err != nil && cfg.TokenFile != "" {
		return nil, fmt.Errorf("token file for --account %s: %w", cfg.Account, err)
	}
	return acct, err
}

func isLoopbackEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())
}

func sameEndpoint(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

// connectInstalledAgent connects with an integration record.
func connectInstalledAgent(ctx context.Context, cfg transcriptcapture.Config, snapshot *local.Account, override ...string) (agentConnection, error) {
	// Validate the installed pair before an override can obscure its owner.
	acct, err := checkedInstalledAccount(ctx, cfg, snapshot)
	if err != nil {
		return agentConnection{}, err
	}
	if snapshot == nil && (cfg.Endpoint != "" || cfg.TokenFile != "") {
		snapshot = acct
	}
	savedFile := cfg.TokenFile != ""
	if len(override) > 0 && override[0] != "" {
		cfg.TokenFile = override[0]
		savedFile = false
		if cfg.Endpoint == "" && acct != nil {
			cfg.Endpoint, err = accountDestination(ctx, cfg.Account, *acct, connectionLocate)
			if err != nil {
				return agentConnection{}, err
			}
		}
	}
	conn, err := connectAgentWithRoute(ctx, cfg.Account, cfg.Realm, cfg.Agent, cfg.Endpoint, cfg.TokenFile, connectionLocate, snapshot)
	if err != nil {
		var fileErr *os.PathError
		if savedFile && errors.As(err, &fileErr) {
			err = fmt.Errorf("%w. Reinstall with --token-file= to drop the saved endpoint and token file", err)
		}
		if savedFile && acct != nil {
			err = fmt.Errorf("token file for --account %s: %w", cfg.Account, err)
		}
		return agentConnection{}, err
	}
	// A separate file bypasses the named token reader and its second check.
	if cfg.TokenFile != "" && snapshot != nil {
		if err := checkConnectionBinding(cfg.Account, *snapshot, errMCPRouteChanged); err != nil {
			return agentConnection{}, err
		}
	}
	return conn, nil
}

func installCmd(args []string) int {
	return installCmdWithRefusal(args, nil)
}

func installCmdWithRefusal(args []string, refusal *string) int {
	installRefusal := func(err error) {
		if refusal != nil {
			*refusal = err.Error()
		}
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
	}
	const groupUsage = "usage: witself install RUNTIME[,RUNTIME...]|all [flags]"
	if commandHelpRequested(args) {
		printCommandGroupHelp(os.Stdout, groupUsage,
			"witself install RUNTIME[,RUNTIME...] [flags]",
			"witself install all [flags]",
			"witself integrations [--verify] [--json]  # show available AI runtimes",
		)
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, groupUsage)
		return 2
	}
	if strings.EqualFold(strings.TrimSpace(args[0]), "all") {
		return installAllCmd(args[1:])
	}
	targets, err := runtimeTargets(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	if len(targets) > 1 || strings.Contains(args[0], ",") {
		return installBulkCmd(targets, args[1:])
	}
	runtime := targets[0]
	fs := flag.NewFlagSet("install "+args[0], flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself install RUNTIME[,RUNTIME...] [flags]")
	account := accountFlag(fs)
	realm := fs.String("realm", "", `local realm name (default: WITSELF_REALM or "default")`)
	agent := fs.String("agent", "", "local agent name")
	location := fs.String("location", strings.TrimSpace(os.Getenv("WITSELF_LOCATION")), "stable human label for this machine, such as home or work")
	mode := fs.String("capture", transcriptcapture.ModeRaw, "messages|trace|raw")
	managedHooks := fs.Bool("managed-hooks", supportsManagedHooks(runtime), "install administrator-managed hooks without per-hook runtime approval")
	userHooks := fs.Bool("user-hooks", false, "install user-scoped hooks instead of requesting administrator access")
	routingOnly := fs.Bool("routing-only", false, "refresh only managed static routing instructions; leave hooks, MCP, and the integration binding unchanged")
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent token")
	flagArgs := args[1:]
	if commandHelpRequested(flagArgs) {
		flagArgs = []string{"--help"}
	}
	if parsed, code := parseCommandFlags(fs, flagArgs); !parsed {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself install RUNTIME[,RUNTIME...] [flags]")
		return 2
	}
	if err := validateIntegrationInstallPlatform(runtime, runtimepkg.GOOS); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	if err := validateRuntimeInstallFlags(runtime, runtimepkg.GOOS, setFlags, *mode, *managedHooks, *userHooks, *routingOnly); err != nil {
		installRefusal(err)
		return 2
	}
	// In bulk, keep the selector for the under-lock check even when the
	// replacement pair must get its destination from the account.
	selectedEndpoint := *endpoint
	if refusal != nil {
		*endpoint = bulkInstallEndpoint(selectedEndpoint, *tokenFile, setFlags)
	}
	// A deterministic refusal should not even create persistent lock files.
	var checked installConnection
	if !*routingOnly {
		previous, loadErr := transcriptcapture.LoadConfig(runtime)
		if loadErr == nil || errors.Is(loadErr, os.ErrNotExist) {
			plan, err := resolveInstallConnection(previous, *account, *endpoint, *tokenFile, setFlags)
			if err != nil {
				installRefusal(err)
				return 2
			}
			if err := plan.checkFiles(previous, *realm, *agent, setFlags); err != nil {
				installRefusal(err)
				return 1
			}
			if err := plan.resolveDestination(installConnection{}); err != nil {
				installRefusal(err)
				return 1
			}
			checked = plan
		}
	}
	releaseOperationLock, lockedProviderRoot, lockErr := acquireRuntimeIntegrationOperationLockWithProviderRoot(runtime)
	if lockErr != nil {
		fmt.Fprintf(os.Stderr, "witself: acquire %s integration lock: %v\n", integrationDisplayName(runtime), lockErr)
		return 1
	}
	defer releaseOperationLock()
	if isGenericProviderRuntime(runtime) {
		configRoot := lockedProviderRoot
		pendingOperation := ""
		if pending, pendingErr := loadGenericProviderTransactionJournal(runtime); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted %s transaction: %v\n", integrationDisplayName(runtime), pendingErr)
			return 1
		}
		if recoveryErr := recoverGenericProviderTransaction(runtime); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted %s transaction: %v\n", integrationDisplayName(runtime), recoveryErr)
			return 1
		}
		recoveredRoot, recoveredRootErr := genericProviderOperationLockRootAfterRecovery(runtime)
		if recoveredRootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve %s provider lock root after recovery: %v\n", integrationDisplayName(runtime), recoveredRootErr)
			return 1
		}
		if recoveredRoot != configRoot {
			fmt.Fprintf(os.Stderr, "witself: %s recovery changed the provider lock root; rerun install so the current provider selector is locked before any new mutation\n", integrationDisplayName(runtime))
			return 1
		}
		if pendingOperation == genericProviderTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(runtime); errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "witself: recovered an interrupted %s uninstall; rerun install so the current provider selector is locked before any new mutation\n", integrationDisplayName(runtime))
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		configRoot, rootErr := openClawOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve OpenClaw transaction root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadOpenClawTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted OpenClaw transaction: %v\n", pendingErr)
			return 1
		}
		if pendingOperation != "" {
			announceOpenClawChange()
		}
		if recoveryErr := recoverOpenClawTransaction(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted OpenClaw transaction: %v\n", recoveryErr)
			return 1
		}
		recoveredRoot, recoveredRootErr := openClawOperationLockRoot()
		if recoveredRootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve OpenClaw transaction root after recovery: %v\n", recoveredRootErr)
			return 1
		}
		if recoveredRoot != configRoot {
			fmt.Fprintln(os.Stderr, "witself: OpenClaw recovery changed the provider lock root; rerun install so the current provider selector is locked before any new mutation")
			return 1
		}
		if pendingOperation == openClawTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw); errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "witself: recovered an interrupted OpenClaw uninstall; rerun install so the current provider selector is locked before any new mutation")
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		configRoot, rootErr := copilotOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve GitHub Copilot config root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadCopilotTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted GitHub Copilot transaction: %v\n", pendingErr)
			return 1
		}
		if recoveryErr := recoverCopilotTransaction(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted GitHub Copilot transaction: %v\n", recoveryErr)
			return 1
		}
		recoveredRoot, recoveredRootErr := copilotOperationLockRoot()
		if recoveredRootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve GitHub Copilot config root after recovery: %v\n", recoveredRootErr)
			return 1
		}
		if recoveredRoot != configRoot {
			fmt.Fprintln(os.Stderr, "witself: GitHub Copilot recovery changed the provider lock root; rerun install so the current provider selector is locked before any new mutation")
			return 1
		}
		if pendingOperation == copilotTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCopilot); errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "witself: recovered an interrupted GitHub Copilot uninstall; rerun install so the current provider selector is locked before any new mutation")
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeDSH {
		configRoot, rootErr := dshOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve DeepSeek Harness config root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadDSHTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted DeepSeek Harness transaction: %v\n", pendingErr)
			return 1
		}
		if recoveryErr := recoverDSHTransaction(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted DeepSeek Harness transaction: %v\n", recoveryErr)
			return 1
		}
		recoveredRoot, recoveredRootErr := dshOperationLockRoot()
		if recoveredRootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve DeepSeek Harness config root after recovery: %v\n", recoveredRootErr)
			return 1
		}
		if recoveredRoot != configRoot {
			fmt.Fprintln(os.Stderr, "witself: DeepSeek Harness recovery changed the provider lock root; rerun install so the current provider selector is locked before any new mutation")
			return 1
		}
		if pendingOperation == dshTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeDSH); errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "witself: recovered an interrupted DeepSeek Harness uninstall; rerun install so the current provider selector is locked before any new mutation")
				return 1
			}
		}
	}
	if *routingOnly {
		runtimeWorkspace := ""
		if isGenericProviderRuntime(runtime) {
			if installed, loadErr := transcriptcapture.LoadConfig(runtime); loadErr == nil {
				if err := validateGenericProviderCurrentRoots(installed); err != nil {
					fmt.Fprintf(os.Stderr, "witself: %v\n", err)
					return 1
				}
			} else if !errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "witself: read existing integration: %v\n", loadErr)
				return 1
			} else if _, _, err := genericProviderConfigPaths(runtime); err != nil {
				fmt.Fprintf(os.Stderr, "witself: resolve %s provider config: %v\n", runtime, err)
				return 1
			}
		}
		if runtime == transcriptcapture.RuntimeOpenClaw {
			if installed, loadErr := transcriptcapture.LoadConfig(runtime); loadErr == nil {
				runtimeWorkspace = installed.RuntimeWorkspace
			} else if !errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "witself: read existing integration: %v\n", loadErr)
				return 1
			} else {
				environment, environmentErr := captureOpenClawMCPEnvironment()
				if environmentErr != nil {
					fmt.Fprintf(os.Stderr, "witself: %v\n", environmentErr)
					return 1
				}
				runtimeCLI, cliErr := findRuntimeCLIWithEnvironment(runtime, environment)
				if cliErr != nil {
					fmt.Fprintf(os.Stderr, "witself: %v\n", cliErr)
					return 1
				}
				openClawAgent, inspectErr := inspectOpenClawDefaultAgentWithEnvironment(runtimeCLI, environment)
				cliErr = inspectErr
				if cliErr != nil {
					fmt.Fprintf(os.Stderr, "witself: %v\n", cliErr)
					return 1
				}
				runtimeWorkspace = openClawAgent.Workspace
			}
		}
		if runtime == transcriptcapture.RuntimeCopilot {
			if installed, loadErr := transcriptcapture.LoadConfig(runtime); loadErr == nil {
				currentRoot, rootErr := currentCopilotConfigRoot()
				if rootErr != nil {
					fmt.Fprintf(os.Stderr, "witself: resolve GitHub Copilot config root: %v\n", rootErr)
					return 1
				}
				if currentRoot != installed.RuntimeConfigRoot {
					fmt.Fprintf(os.Stderr, "witself: COPILOT_HOME changed from installed %s to %s; restore the installed value before refreshing routing\n", installed.RuntimeConfigRoot, currentRoot)
					return 1
				}
			} else if !errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "witself: read existing integration: %v\n", loadErr)
				return 1
			}
		}
		if runtime == transcriptcapture.RuntimeDSH {
			if installed, loadErr := transcriptcapture.LoadConfig(runtime); loadErr == nil {
				currentRoot, rootErr := currentDSHConfigRoot()
				if rootErr != nil {
					fmt.Fprintf(os.Stderr, "witself: resolve DeepSeek Harness config root: %v\n", rootErr)
					return 1
				}
				if currentRoot != installed.RuntimeConfigRoot {
					fmt.Fprintf(os.Stderr, "witself: DSH_HOME changed from installed %s to %s; restore the installed value before refreshing routing\n", installed.RuntimeConfigRoot, currentRoot)
					return 1
				}
			} else if !errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "witself: read existing integration: %v\n", loadErr)
				return 1
			}
		}
		routing, err := installRuntimeMemoryRoutingInstructionsAt(runtime, runtimeWorkspace)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if !routing.managed {
			fmt.Fprintf(os.Stderr, "witself: %s has no managed static routing instructions\n", runtime)
			return 1
		}
		if !suppressIntegrationSuccessOutput {
			fmt.Printf("refreshed %s static routing instructions\n", routing.displayName)
			fmt.Printf("memory routing: %s (managed)\n", routing.path)
			fmt.Printf("next: restart %s or start a new task to load the refreshed instructions\n", routing.displayName)
		}
		return 0
	}
	useManagedHooks := *managedHooks && !*userHooks
	if runtime == transcriptcapture.RuntimeAntigravity {
		configRoot, rootErr := antigravityOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve Antigravity config root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadAntigravityTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted Antigravity transaction: %v\n", pendingErr)
			return 1
		}
		if recoveryErr := recoverAntigravityTransaction(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted Antigravity transaction: %v\n", recoveryErr)
			return 1
		}
		recoveredRoot, recoveredRootErr := antigravityOperationLockRoot()
		if recoveredRootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve Antigravity config root after recovery: %v\n", recoveredRootErr)
			return 1
		}
		if recoveredRoot != configRoot {
			fmt.Fprintln(os.Stderr, "witself: Antigravity recovery changed the provider lock root; rerun install so the current provider selector is locked before any new mutation")
			return 1
		}
		if pendingOperation == antigravityTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeAntigravity); errors.Is(loadErr, os.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "witself: recovered an interrupted Antigravity uninstall; rerun install so the current provider selector is locked before any new mutation")
				return 1
			}
		}
	}
	previousConfig, previousConfigErr := transcriptcapture.LoadConfig(runtime)
	previousConfigOriginal := previousConfig
	if previousConfigErr != nil && !errors.Is(previousConfigErr, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "witself: read existing integration: %v\n", previousConfigErr)
		return 1
	}
	if refusal != nil && setFlags["token-file"] && selectedEndpoint != "" && !bulkTokenMatches(previousConfig, selectedEndpoint) {
		installRefusal(errors.New("not installed for this endpoint"))
		return 2
	}
	plan, err := resolveInstallConnection(previousConfig, *account, *endpoint, *tokenFile, setFlags)
	if err != nil {
		installRefusal(err)
		return 2
	}
	if err := plan.resolveDestination(checked); err != nil {
		installRefusal(err)
		return 1
	}
	if previousConfigErr == nil {
		*realm, *agent = plan.selectors(previousConfig, *realm, *agent, setFlags)
		if !setFlags["location"] && strings.TrimSpace(os.Getenv("WITSELF_LOCATION")) == "" {
			*location = previousConfig.Location.Name
		}
		if !setFlags["capture"] {
			*mode = previousConfig.CaptureMode
		}
	}
	*account, *endpoint, *tokenFile = plan.account, plan.endpoint, plan.tokenFile
	if strings.TrimSpace(*agent) == "" && strings.TrimSpace(os.Getenv("WITSELF_AGENT")) == "" && strings.TrimSpace(*tokenFile) == "" {
		inferredAgent, err := inferInstallAgent(*account, *realm)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 2
		}
		*agent = inferredAgent
	}
	captureMode, err := transcriptcapture.NormalizeMode(*mode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	hookMode := transcriptcapture.HookModeNone
	if supportsTranscriptHooks(runtime) {
		hookMode = transcriptcapture.HookModeUser
	}
	if useManagedHooks {
		hookMode = transcriptcapture.HookModeManaged
	}
	var openClawEnvironment map[string]string
	if runtime == transcriptcapture.RuntimeOpenClaw {
		openClawEnvironment, err = captureOpenClawMCPEnvironment()
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if previousConfigErr == nil &&
			!equalOpenClawMCPEnvironment(previousConfig.MCPEnvironment, openClawEnvironment) &&
			!legacyOpenClawDefaultEnvironmentCanMigrate(previousConfig.MCPEnvironment, openClawEnvironment) {
			fmt.Fprintln(os.Stderr, "witself: OpenClaw selector environment changed since installation; restore the installed OPENCLAW_CONFIG_PATH, OPENCLAW_STATE_DIR, and OPENCLAW_PROFILE values before reinstalling or uninstall the existing integration first")
			return 1
		}
	}
	runtimeCLI, err := findRuntimeCLIWithEnvironment(runtime, openClawEnvironment)
	if err != nil {
		if runtime == transcriptcapture.RuntimeCursor && !strings.Contains(err.Error(), cursorDesktopAppHint) {
			err = fmt.Errorf("%w; %s", err, cursorDesktopAppHint)
		}
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	openClawWorkspace := ""
	openClawAgentID := ""
	if runtime == transcriptcapture.RuntimeOpenClaw {
		var openClawAgent openClawAgent
		openClawAgent, err = inspectOpenClawDefaultAgentWithEnvironment(runtimeCLI, openClawEnvironment)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		openClawWorkspace = openClawAgent.Workspace
		openClawAgentID = openClawAgent.ID
		if errors.Is(previousConfigErr, os.ErrNotExist) {
			_, exists, inspectErr := inspectOpenClawMCPWithEnvironment(runtimeCLI, openClawEnvironment)
			if inspectErr != nil {
				fmt.Fprintf(os.Stderr, "witself: inspect OpenClaw-managed mcp.servers before install: %v\n", inspectErr)
				return 1
			}
			if exists {
				fmt.Fprintln(os.Stderr, "witself: OpenClaw-managed mcp.servers.witself exists without a Witself integration record; refusing to claim or replace it; "+openClawUnrecordedServerAdvice)
				return 1
			}
		}
	}
	runtimeVersion := detectRuntimeVersionWithEnvironment(runtime, runtimeCLI, openClawEnvironment)
	if runtimeVersion == "" && previousConfigErr == nil {
		runtimeVersion = previousConfig.RuntimeVersion
	}
	witselfExecutable, err := currentExecutablePath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: locate current executable: %v\n", err)
		return 1
	}
	if runtime == transcriptcapture.RuntimeGrokBuild {
		report, inspectErr := inspectGrokCompatibility(runtimeCLI)
		if inspectErr != nil {
			fmt.Fprintf(os.Stderr, "witself: Grok compatibility preflight failed: %v\n", inspectErr)
			return 1
		}
		if err := validateGrokCompatibilityReport(report, witselfExecutable); err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		writeGrokCompatibilityWarnings(os.Stderr, report)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Provider inspection can change the account binding or a file link.
	if err := checkIndependentTokenFile(*tokenFile, previousConfig); err != nil {
		installRefusal(err)
		return 2
	}
	conn, err := connectAgentWithLocator(ctx, *account, *realm, *agent, plan.destination, *tokenFile, connectionLocate)
	if err != nil {
		if plan.migratingFile && errors.Is(err, os.ErrNotExist) {
			r, a := agentSelectors(*realm, *agent)
			err = plan.missingAgentFile(previousConfig, r, a)
		} else if *tokenFile != "" && !setFlags["token-file"] {
			err = fmt.Errorf("%w. Use --token-file= to drop the saved pair", err)
		}
		installRefusal(err)
		return 1
	}
	if plan.binding != nil {
		if err := checkConnectionBinding(conn.AccountName, *plan.binding, errConnectionChanged); err != nil {
			installRefusal(err)
			return 1
		}
	}
	self, err := client.GetSelf(ctx, conn.Endpoint, conn.Token, client.SelfOptions{})
	if err != nil {
		installRefusal(fmt.Errorf("verify agent identity: %w", err))
		return 1
	}
	if err := verifyInstallAgentIdentity(conn, self.Identity); err != nil {
		installRefusal(err)
		return 1
	}
	loc, err := transcriptcapture.EnsureLocation(*location)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	accountName := conn.AccountName
	if accountName == "" {
		// A token file needs no local account. Its recorded name selects the
		// vault key, so only --account changes it.
		if setFlags["account"] {
			accountName = strings.TrimSpace(*account)
		} else if previousConfigErr == nil {
			accountName = previousConfig.Account
		}
		if accountName == "" {
			accountName = "default"
		}
	}
	tokenPath := *tokenFile
	cfg := transcriptcapture.Config{
		Runtime: runtime, RuntimeVersion: runtimeVersion, CaptureMode: captureMode, HookMode: hookMode,
		Account: accountName, AccountID: self.Identity.AccountID,
		Realm: conn.RealmName, RealmID: self.Identity.RealmID,
		Agent: self.Identity.AgentName, AgentID: self.Identity.AgentID, AgentName: self.Identity.AgentName,
		Endpoint: strings.TrimSpace(*endpoint), TokenFile: tokenPath,
		Location: loc, InstalledAt: time.Now().UTC(),
	}
	var genericPreviousBinding *transcriptcapture.Config
	var genericProviderBefore genericMCPConfigSnapshot
	if isGenericProviderRuntime(runtime) {
		if err := configureGenericProviderBinding(&cfg, runtimeCLI, witselfExecutable); err != nil {
			fmt.Fprintf(os.Stderr, "witself: configure %s provider binding: %v\n", runtime, err)
			return 1
		}
		runtimeCLI = cfg.RuntimeCLICommand
		witselfExecutable = cfg.MCPCommand
		if previousConfigErr == nil {
			if err := validateGenericProviderPreviousSelection(cfg, previousConfig); err != nil {
				fmt.Fprintf(os.Stderr, "witself: %v\n", err)
				return 1
			}
			previous, err := hydrateLegacyGenericProviderConfig(previousConfig, runtimeCLI, witselfExecutable)
			if err != nil {
				fmt.Fprintf(os.Stderr, "witself: reconstruct existing %s binding: %v\n", runtime, err)
				return 1
			}
			genericPreviousBinding = &previous
		}
		genericProviderBefore, err = prepareGenericMCPInstallSnapshot(runtimeCLI, cfg, genericPreviousBinding)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: preflight %s MCP ownership: %v\n", runtime, err)
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		cfg.RuntimeCLICommand = runtimeCLI
		cfg.MCPCommand = witselfExecutable
		cfg.MCPEnvironment = cloneOpenClawEnvironment(openClawEnvironment)
		cfg.MCPConnectTimeoutSeconds = openClawMCPConnectTimeoutSeconds
		cfg.RuntimeWorkspace = openClawWorkspace
		cfg.RuntimeAgentID = openClawAgentID
		if previousConfigErr == nil {
			switch {
			case previousConfig.RuntimeCLICommand != cfg.RuntimeCLICommand:
				fmt.Fprintf(os.Stderr, "witself: OpenClaw CLI changed from %s to %s; uninstall the existing integration before reinstalling it\n", previousConfig.RuntimeCLICommand, cfg.RuntimeCLICommand)
				return 1
			case previousConfig.RuntimeAgentID != cfg.RuntimeAgentID:
				fmt.Fprintf(os.Stderr, "witself: OpenClaw default agent changed from %s to %s; uninstall the existing integration before reinstalling it\n", previousConfig.RuntimeAgentID, cfg.RuntimeAgentID)
				return 1
			case previousConfig.RuntimeWorkspace != cfg.RuntimeWorkspace:
				fmt.Fprintf(os.Stderr, "witself: OpenClaw default workspace changed from %s to %s; uninstall the existing integration before reinstalling it\n", previousConfig.RuntimeWorkspace, cfg.RuntimeWorkspace)
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeAntigravity {
		if err := configureAntigravityBinding(&cfg, runtimeCLI, witselfExecutable); err != nil {
			fmt.Fprintf(os.Stderr, "witself: configure Antigravity plugin: %v\n", err)
			return 1
		}
		if previousConfigErr == nil {
			switch {
			case previousConfig.RuntimeCLICommand != cfg.RuntimeCLICommand:
				fmt.Fprintf(os.Stderr, "witself: Antigravity CLI changed from %s to %s; uninstall the existing integration before reinstalling it\n", previousConfig.RuntimeCLICommand, cfg.RuntimeCLICommand)
				return 1
			case previousConfig.RuntimeConfigRoot != cfg.RuntimeConfigRoot:
				fmt.Fprintf(os.Stderr, "witself: Antigravity config root changed from %s to %s; restore the installed HOME before reinstalling or uninstall the existing integration first\n", previousConfig.RuntimeConfigRoot, cfg.RuntimeConfigRoot)
				return 1
			case previousConfig.RuntimePluginPath != cfg.RuntimePluginPath:
				fmt.Fprintln(os.Stderr, "witself: Antigravity plugin path changed; uninstall the existing integration before reinstalling it")
				return 1
			case previousConfig.MCPEnvironment["WITSELF_HOME"] != cfg.MCPEnvironment["WITSELF_HOME"]:
				fmt.Fprintln(os.Stderr, "witself: WITSELF_HOME changed since Antigravity installation; restore it before reinstalling or uninstall the existing integration first")
				return 1
			}
		}
		var previous *transcriptcapture.Config
		if previousConfigErr == nil {
			previousConfigCopy := previousConfig
			previous = &previousConfigCopy
		}
		if err := preflightAntigravityInstall(cfg, previous); err != nil {
			fmt.Fprintf(os.Stderr, "witself: preflight Antigravity integration: %v\n", err)
			return 1
		}
		if err := stageAntigravitySourceBundle(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		cfg.SchemaVersion = transcriptcapture.SchemaVersion
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		if err := configureCopilotBinding(&cfg, runtimeCLI, witselfExecutable); err != nil {
			fmt.Fprintf(os.Stderr, "witself: configure GitHub Copilot integration: %v\n", err)
			return 1
		}
		if previousConfigErr == nil {
			switch {
			case previousConfig.RuntimeCLICommand != cfg.RuntimeCLICommand:
				fmt.Fprintf(os.Stderr, "witself: GitHub Copilot CLI changed from %s to %s; uninstall the existing integration before reinstalling it\n", previousConfig.RuntimeCLICommand, cfg.RuntimeCLICommand)
				return 1
			case previousConfig.RuntimeConfigRoot != cfg.RuntimeConfigRoot:
				fmt.Fprintf(os.Stderr, "witself: COPILOT_HOME changed from %s to %s; restore the installed value before reinstalling or uninstall the existing integration first\n", previousConfig.RuntimeConfigRoot, cfg.RuntimeConfigRoot)
				return 1
			case previousConfig.RuntimeMCPConfigPath != cfg.RuntimeMCPConfigPath:
				fmt.Fprintln(os.Stderr, "witself: GitHub Copilot MCP config path changed; uninstall the existing integration before reinstalling it")
				return 1
			case !equalCopilotEnvironment(previousConfig.MCPEnvironment, cfg.MCPEnvironment):
				fmt.Fprintln(os.Stderr, "witself: WITSELF_HOME changed since GitHub Copilot installation; restore it before reinstalling or uninstall the existing integration first")
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeDSH {
		if err := configureDSHBinding(&cfg, runtimeCLI, witselfExecutable); err != nil {
			fmt.Fprintf(os.Stderr, "witself: configure DeepSeek Harness integration: %v\n", err)
			return 1
		}
		if previousConfigErr == nil {
			switch {
			case previousConfig.RuntimeCLICommand != cfg.RuntimeCLICommand:
				fmt.Fprintf(os.Stderr, "witself: DeepSeek Harness CLI changed from %s to %s; uninstall the existing integration before reinstalling it\n", previousConfig.RuntimeCLICommand, cfg.RuntimeCLICommand)
				return 1
			case previousConfig.RuntimeConfigRoot != cfg.RuntimeConfigRoot:
				fmt.Fprintf(os.Stderr, "witself: DSH_HOME changed from %s to %s; restore the installed value before reinstalling or uninstall the existing integration first\n", previousConfig.RuntimeConfigRoot, cfg.RuntimeConfigRoot)
				return 1
			case previousConfig.RuntimeMCPConfigPath != cfg.RuntimeMCPConfigPath:
				fmt.Fprintln(os.Stderr, "witself: DeepSeek Harness patch file path changed; uninstall the existing integration before reinstalling it")
				return 1
			case !equalDSHEnvironment(previousConfig.MCPEnvironment, cfg.MCPEnvironment):
				fmt.Fprintln(os.Stderr, "witself: WITSELF_HOME changed since DeepSeek Harness installation; restore it before reinstalling or uninstall the existing integration first")
				return 1
			}
		}
	}
	if previousConfigErr == nil && previousConfig.HookMode != transcriptcapture.HookModeNone {
		previousForHooks := &previousConfig
		if genericPreviousBinding != nil {
			previousForHooks = genericPreviousBinding
		}
		if err := hydrateLegacyRuntimeHookOwnership(previousForHooks, previousForHooks.MCPCommand); err != nil {
			fmt.Fprintf(os.Stderr, "witself: inspect prior runtime hook ownership: %v\n", err)
			return 1
		}
		copyHookOwnership(&previousConfig, *previousForHooks)
		if genericPreviousBinding != nil {
			previousHooksCopy := *previousForHooks
			genericPreviousBinding = &previousHooksCopy
		}
	}
	if supportsTranscriptHooks(runtime) {
		var previousForHooks *transcriptcapture.Config
		if previousConfigErr == nil {
			previousForHooks = &previousConfig
			if genericPreviousBinding != nil {
				previousForHooks = genericPreviousBinding
			}
		}
		if err := planRuntimeHooksOwned(&cfg, previousForHooks); err != nil {
			fmt.Fprintf(os.Stderr, "witself: plan runtime hook ownership: %v\n", err)
			return 1
		}
	}
	var antigravityJournal *antigravityTransactionJournal
	var antigravityPreviousBinding *transcriptcapture.Config
	if runtime == transcriptcapture.RuntimeAntigravity {
		if previousConfigErr == nil {
			previous := previousConfig
			antigravityPreviousBinding = &previous
		}
		journal, journalErr := beginAntigravityTransaction(
			antigravityTransactionInstall,
			antigravityPreviousBinding,
			&cfg,
		)
		if journalErr != nil {
			_, journalStatErr := os.Lstat(antigravityTransactionPath(cfg.RuntimeConfigRoot))
			if errors.Is(journalStatErr, os.ErrNotExist) &&
				(antigravityPreviousBinding == nil || antigravityPreviousBinding.RuntimePluginSource != cfg.RuntimePluginSource) {
				_ = removeAntigravitySourceBundle(cfg)
			}
			fmt.Fprintf(os.Stderr, "witself: begin Antigravity transaction: %v\n", journalErr)
			return 1
		}
		antigravityJournal = &journal
	}
	var openClawJournal *openClawTransactionJournal
	if runtime == transcriptcapture.RuntimeOpenClaw {
		var previous *transcriptcapture.Config
		if previousConfigErr == nil {
			previousCopy := previousConfigOriginal
			previous = &previousCopy
		}
		desired := cfg
		announceOpenClawChange()
		journal, journalErr := beginOpenClawTransaction(openClawTransactionInstall, previous, &desired)
		if journalErr != nil {
			fmt.Fprintf(os.Stderr, "witself: begin OpenClaw transaction: %v\n", journalErr)
			return 1
		}
		openClawJournal = &journal
	}
	var copilotJournal *copilotTransactionJournal
	if runtime == transcriptcapture.RuntimeCopilot {
		var previous *transcriptcapture.Config
		if previousConfigErr == nil {
			previousCopy := previousConfigOriginal
			previous = &previousCopy
		}
		desired := cfg
		journal, journalErr := beginCopilotTransaction(copilotTransactionInstall, previous, &desired)
		if journalErr != nil {
			fmt.Fprintf(os.Stderr, "witself: begin GitHub Copilot transaction: %v\n", journalErr)
			return 1
		}
		copilotJournal = &journal
	}
	var dshJournal *dshTransactionJournal
	if runtime == transcriptcapture.RuntimeDSH {
		var previous *transcriptcapture.Config
		if previousConfigErr == nil {
			previousCopy := previousConfigOriginal
			previous = &previousCopy
		}
		desired := cfg
		journal, journalErr := beginDSHTransaction(dshTransactionInstall, previous, &desired)
		if journalErr != nil {
			fmt.Fprintf(os.Stderr, "witself: begin DeepSeek Harness transaction: %v\n", journalErr)
			return 1
		}
		dshJournal = &journal
	}
	var cursorPermissionSnapshot cursorCLIConfigSnapshot
	if runtime == transcriptcapture.RuntimeCursor {
		cursorPermissionSnapshot, err = snapshotCursorCLIConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: inspect Cursor CLI permissions: %v\n", err)
			return 1
		}
		if previousConfigErr == nil {
			cfg.ManagedPermissions = append([]string(nil), previousConfig.ManagedPermissions...)
		}
	}
	stagedConfig := cfg
	if previousConfigErr == nil && supportsTranscriptHooks(runtime) {
		stagedConfig.HookMode = previousConfig.HookMode
		copyHookOwnership(&stagedConfig, previousConfig)
	}
	var genericProviderJournal *genericProviderTransactionJournal
	if isGenericProviderRuntime(runtime) {
		var previous *transcriptcapture.Config
		if previousConfigErr == nil {
			previousCopy := previousConfigOriginal
			previous = &previousCopy
		}
		journal, journalErr := beginGenericProviderInstallTransaction(
			previous,
			genericPreviousBinding,
			stagedConfig,
			cfg,
			genericProviderBefore,
		)
		if journalErr != nil {
			fmt.Fprintf(os.Stderr, "witself: begin %s transaction: %v\n", integrationDisplayName(runtime), journalErr)
			return 1
		}
		genericProviderJournal = &journal
	}
	if (runtime != transcriptcapture.RuntimeOpenClaw && runtime != transcriptcapture.RuntimeCopilot &&
		runtime != transcriptcapture.RuntimeDSH) ||
		errors.Is(previousConfigErr, os.ErrNotExist) {
		if err := saveRuntimeIntegrationConfig(stagedConfig); err != nil {
			journalCleared := antigravityJournal == nil
			if antigravityJournal != nil {
				if clearErr := clearAntigravityTransaction(cfg.RuntimeConfigRoot, *antigravityJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed Antigravity transaction: %v\n", clearErr)
				} else {
					journalCleared = true
				}
			}
			if journalCleared && runtime == transcriptcapture.RuntimeAntigravity &&
				(previousConfigErr != nil || previousConfig.RuntimePluginSource != cfg.RuntimePluginSource) {
				if cleanupErr := removeAntigravitySourceBundle(cfg); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
					fmt.Fprintf(os.Stderr, "witself: warning: remove unrecorded Antigravity recovery bundle: %v\n", cleanupErr)
				}
			}
			if genericProviderJournal != nil {
				if recoveryErr := recoverGenericProviderTransaction(runtime); recoveryErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: recover failed %s staging transaction: %v\n", integrationDisplayName(runtime), recoveryErr)
				}
			}
			if openClawJournal != nil {
				configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
				if rootErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: resolve OpenClaw transaction root: %v\n", rootErr)
				} else if clearErr := clearOpenClawTransaction(configRoot, *openClawJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed OpenClaw transaction: %v\n", clearErr)
				}
			}
			if copilotJournal != nil {
				if clearErr := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed GitHub Copilot transaction: %v\n", clearErr)
				}
			}
			if dshJournal != nil {
				if clearErr := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed DeepSeek Harness transaction: %v\n", clearErr)
				}
			}
			fmt.Fprintf(os.Stderr, "witself: save integration: %v\n", err)
			return 1
		}
	}
	restoreConfig := func() error {
		if previousConfigErr == nil {
			return transcriptcapture.SaveConfig(previousConfigOriginal)
		}
		return transcriptcapture.RemoveConfig(runtime)
	}
	memoryRouting, err := installRuntimeMemoryRoutingInstructionsAt(runtime, cfg.RuntimeWorkspace)
	if err != nil {
		rollbackErr := restoreConfig()
		if rollbackErr != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: restore integration config: %v\n", rollbackErr)
		} else if antigravityJournal != nil {
			if clearErr := clearAntigravityTransaction(cfg.RuntimeConfigRoot, *antigravityJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed Antigravity transaction: %v\n", clearErr)
			} else if previousConfigErr != nil || previousConfig.RuntimePluginSource != cfg.RuntimePluginSource {
				if cleanupErr := removeAntigravitySourceBundle(cfg); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
					fmt.Fprintf(os.Stderr, "witself: warning: remove unrecorded Antigravity recovery bundle: %v\n", cleanupErr)
				}
			}
		}
		if openClawJournal != nil {
			configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
			if rootErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: resolve OpenClaw transaction root: %v\n", rootErr)
			} else if clearErr := clearOpenClawTransaction(configRoot, *openClawJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed OpenClaw transaction: %v\n", clearErr)
			}
		}
		if copilotJournal != nil {
			if clearErr := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed GitHub Copilot transaction: %v\n", clearErr)
			}
		}
		if dshJournal != nil {
			if clearErr := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed DeepSeek Harness transaction: %v\n", clearErr)
			}
		}
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	var previousBinding *transcriptcapture.Config
	if previousConfigErr == nil {
		if genericPreviousBinding != nil {
			previousBinding = genericPreviousBinding
		} else if antigravityPreviousBinding != nil {
			previousBinding = antigravityPreviousBinding
		} else {
			previous := previousConfig
			previousBinding = &previous
		}
	}
	cursorPermissionTouched := false
	rollbackInstall := func(mcpTouched, hooksTouched bool) {
		if runtime == transcriptcapture.RuntimeAntigravity {
			if mcpTouched {
				if rollbackErr := restoreAntigravityPlugin(previousBinding, &cfg); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore Antigravity plugin: %v; preserving the current safety policy and integration recovery state\n", rollbackErr)
					return
				}
			}
			if rollbackErr := restoreConfig(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore integration config: %v\n", rollbackErr)
				return
			}
			if antigravityJournal != nil {
				if clearErr := clearAntigravityTransaction(cfg.RuntimeConfigRoot, *antigravityJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed Antigravity transaction: %v\n", clearErr)
					return
				}
			}
			if previousBinding == nil || previousBinding.RuntimePluginSource != cfg.RuntimePluginSource {
				if cleanupErr := removeAntigravitySourceBundle(cfg); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
					fmt.Fprintf(os.Stderr, "witself: warning: remove attempted Antigravity recovery bundle: %v\n", cleanupErr)
				}
			}
			return
		}
		if runtime == transcriptcapture.RuntimeOpenClaw || runtime == transcriptcapture.RuntimeCopilot ||
			runtime == transcriptcapture.RuntimeDSH {
			if previousBinding != nil {
				if runtime == transcriptcapture.RuntimeDSH && hooksTouched {
					if rollbackErr := restoreRuntimeHooksOwned(&cfg, previousBinding); rollbackErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v; preserving integration recovery state\n", rollbackErr)
						return
					}
					hooksTouched = false
				}
				// Keep the newly installed policy in place until the previous exact
				// MCP binding is restored. An older policy may not cover tools added
				// by the attempted binding if MCP rollback itself fails.
				if mcpTouched {
					if rollbackErr := restoreRuntimeMCPBinding(runtime, runtimeCLI, witselfExecutable, previousBinding, &cfg); rollbackErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: restore MCP registration: %v; preserving current %s routing and integration recovery state\n", rollbackErr, integrationDisplayName(runtime))
						return
					}
				}
				if hooksTouched {
					if rollbackErr := restoreRuntimeHooksOwned(&cfg, previousBinding); rollbackErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v; preserving integration recovery state\n", rollbackErr)
						return
					}
				}
				if memoryRouting.managed {
					if rollbackErr := memoryRouting.restore(); rollbackErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: restore %s memory routing instructions: %v\n", memoryRouting.displayName, rollbackErr)
						return
					}
				}
				if rollbackErr := restoreConfig(); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore integration config: %v\n", rollbackErr)
					return
				}
				if openClawJournal != nil {
					configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
					if rootErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: resolve OpenClaw transaction root: %v\n", rootErr)
					} else if clearErr := clearOpenClawTransaction(configRoot, *openClawJournal); clearErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: clear failed OpenClaw transaction: %v\n", clearErr)
					}
				}
				if copilotJournal != nil {
					if clearErr := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); clearErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: clear failed GitHub Copilot transaction: %v\n", clearErr)
					}
				}
				if dshJournal != nil {
					if clearErr := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); clearErr != nil {
						fmt.Fprintf(os.Stderr, "witself: warning: clear failed DeepSeek Harness transaction: %v\n", clearErr)
					}
				}
				return
			}

			// On a first install, the newly installed policy and staged config are
			// the only durable recovery fence for a credential-bound MCP that may
			// still be live. Remove neither until exact MCP absence is proven.
			if mcpTouched {
				if rollbackErr := restoreRuntimeMCPBinding(runtime, runtimeCLI, witselfExecutable, nil, &cfg); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: remove attempted MCP registration: %v; preserving %s routing and integration recovery state\n", rollbackErr, integrationDisplayName(runtime))
					return
				}
			}
			if hooksTouched {
				if rollbackErr := restoreRuntimeHooksOwned(&cfg, nil); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v; preserving integration recovery state\n", rollbackErr)
					return
				}
			}
			if memoryRouting.managed {
				if rollbackErr := memoryRouting.restore(); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore %s memory routing instructions: %v\n", memoryRouting.displayName, rollbackErr)
					return
				}
			}
			if rollbackErr := restoreConfig(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore integration config: %v\n", rollbackErr)
				return
			}
			if openClawJournal != nil {
				configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
				if rootErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: resolve OpenClaw transaction root: %v\n", rootErr)
				} else if clearErr := clearOpenClawTransaction(configRoot, *openClawJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed OpenClaw transaction: %v\n", clearErr)
				}
			}
			if copilotJournal != nil {
				if clearErr := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed GitHub Copilot transaction: %v\n", clearErr)
				}
			}
			if dshJournal != nil {
				if clearErr := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed DeepSeek Harness transaction: %v\n", clearErr)
				}
			}
			return
		}
		if isGenericProviderRuntime(runtime) {
			// The staged config is the recovery fence for the exact-owned provider
			// binding. Keep it until MCP, hooks, provider permissions, and routing
			// have all been restored successfully.
			if mcpTouched {
				if rollbackErr := restoreRuntimeMCPBinding(runtime, runtimeCLI, witselfExecutable, previousBinding, &cfg); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore MCP registration: %v; preserving current %s routing and integration recovery state\n", rollbackErr, integrationDisplayName(runtime))
					return
				}
			}
			if cursorPermissionTouched {
				if rollbackErr := cursorPermissionSnapshot.restore(); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore Cursor CLI permissions: %v; preserving integration recovery state\n", rollbackErr)
					return
				}
			}
			if hooksTouched {
				if rollbackErr := restoreRuntimeHooksOwned(&cfg, previousBinding); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v; preserving integration recovery state\n", rollbackErr)
					return
				}
			}
			if memoryRouting.managed {
				if rollbackErr := memoryRouting.restore(); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore %s memory routing instructions: %v; preserving integration recovery state\n", memoryRouting.displayName, rollbackErr)
					return
				}
			}
			if rollbackErr := restoreConfig(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore integration config: %v\n", rollbackErr)
				return
			}
			if genericProviderJournal != nil {
				if clearErr := clearGenericProviderTransaction(*genericProviderJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed %s transaction: %v\n", integrationDisplayName(runtime), clearErr)
				}
			}
			return
		}
		if rollbackErr := restoreConfig(); rollbackErr != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: restore integration config: %v\n", rollbackErr)
		}
		if cursorPermissionTouched {
			if rollbackErr := cursorPermissionSnapshot.restore(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore Cursor CLI permissions: %v\n", rollbackErr)
			}
		}
		if hooksTouched {
			if rollbackErr := restoreRuntimeHooksOwned(&cfg, previousBinding); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v\n", rollbackErr)
			}
		}
		if mcpTouched {
			if rollbackErr := restoreRuntimeMCPBinding(runtime, runtimeCLI, witselfExecutable, previousBinding, &cfg); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore MCP registration: %v\n", rollbackErr)
			}
		}
		if !memoryRouting.managed {
			return
		}
		if rollbackErr := memoryRouting.restore(); rollbackErr != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: restore %s memory routing instructions: %v\n", memoryRouting.displayName, rollbackErr)
		}
	}
	if runtime == transcriptcapture.RuntimeCursor {
		cursorPermissionTouched, err = cursorPermissionSnapshot.ensureWitselfMCPPermission()
		if err != nil {
			rollbackInstall(false, false)
			fmt.Fprintf(os.Stderr, "witself: configure Cursor CLI permissions: %v\n", err)
			return 1
		}
		if cursorPermissionTouched {
			cfg.ManagedPermissions = addManagedCursorMCPPermission(cfg.ManagedPermissions)
		}
	}
	openClawMCPPreTouched := false
	var openClawMCPPlan openClawMCPInstallPlan
	if runtime == transcriptcapture.RuntimeOpenClaw {
		if openClawJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: OpenClaw transaction journal is missing before MCP mutation")
			return 1
		}
		if err = validateOpenClawTransactionProviderBefore(*openClawJournal); err == nil {
			openClawMCPPlan, openClawMCPPreTouched, err = prepareOpenClawMCPInstallPlan(runtimeCLI, witselfExecutable, cfg, previousBinding)
		}
		if err != nil {
			if providerMutationUncertain(err) ||
				(providerPreflightChanged(err) && openClawMCPPreTouched) {
				fmt.Fprintf(os.Stderr, "witself: register MCP: %v; preserving OpenClaw routing and transaction journal\n", err)
				return 1
			}
			rollbackInstall(openClawMCPPreTouched, false)
			fmt.Fprintf(os.Stderr, "witself: register MCP: %v\n", err)
			return 1
		}
	}
	copilotMCPPreTouched := false
	var copilotMCPPlan copilotMCPInstallPlan
	if runtime == transcriptcapture.RuntimeCopilot {
		if copilotJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: GitHub Copilot transaction journal is missing before MCP mutation")
			return 1
		}
		if err = validateCopilotTransactionProviderBefore(*copilotJournal); err == nil {
			copilotMCPPlan, copilotMCPPreTouched, err = prepareCopilotMCPInstallPlan(runtimeCLI, witselfExecutable, cfg, previousBinding)
		}
		if err != nil {
			if providerMutationUncertain(err) ||
				(providerPreflightChanged(err) && copilotMCPPreTouched) {
				fmt.Fprintf(os.Stderr, "witself: register MCP: %v; preserving GitHub Copilot routing and transaction journal\n", err)
				return 1
			}
			rollbackInstall(copilotMCPPreTouched, false)
			fmt.Fprintf(os.Stderr, "witself: register MCP: %v\n", err)
			return 1
		}
	}
	dshPatchPreTouched := false
	var dshPatchPlan dshPatchInstallPlan
	if runtime == transcriptcapture.RuntimeDSH {
		if dshJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: DeepSeek Harness transaction journal is missing before patch mutation")
			return 1
		}
		if err = validateDSHTransactionProviderBefore(*dshJournal); err == nil {
			dshPatchPlan, dshPatchPreTouched, err = prepareDSHPatchInstallPlan(runtimeCLI, cfg, previousBinding)
		}
		if err != nil {
			if providerMutationUncertain(err) ||
				(providerPreflightChanged(err) && dshPatchPreTouched) {
				fmt.Fprintf(os.Stderr, "witself: register MCP: %v; preserving DeepSeek Harness routing and transaction journal\n", err)
				return 1
			}
			rollbackInstall(dshPatchPreTouched, false)
			fmt.Fprintf(os.Stderr, "witself: register MCP: %v\n", err)
			return 1
		}
	}
	var hookPath string
	hooksTouched := false
	if runtime == transcriptcapture.RuntimeDSH {
		hookPath, hooksTouched, err = installRuntimeHooksOwned(&cfg, previousBinding)
		if err != nil {
			var selectionChanged *dshHookSelectionChangedError
			if !hooksTouched || errors.As(err, &selectionChanged) {
				fmt.Fprintf(os.Stderr, "witself: install hooks: %v; preserving DeepSeek Harness transaction journal\n", err)
				return 1
			}
			rollbackInstall(false, hooksTouched)
			fmt.Fprintf(os.Stderr, "witself: install hooks: %v\n", err)
			return 1
		}
	}
	var registerErr error
	registerTouched := false
	switch runtime {
	case transcriptcapture.RuntimeOpenClaw:
		registerTouched, registerErr = registerOpenClawMCPBindingWithPlan(runtimeCLI, openClawMCPPlan)
	case transcriptcapture.RuntimeAntigravity:
		registerTouched, registerErr = installAntigravityPlugin(cfg, previousBinding)
	case transcriptcapture.RuntimeCopilot:
		registerTouched, registerErr = registerCopilotMCPWithPlan(runtimeCLI, copilotMCPPlan)
	case transcriptcapture.RuntimeDSH:
		registerTouched, registerErr = installDSHPatchBlockWithPlan(dshPatchPlan)
	case transcriptcapture.RuntimeCodex,
		transcriptcapture.RuntimeClaudeCode,
		transcriptcapture.RuntimeGrokBuild,
		transcriptcapture.RuntimeCursor:
		registerTouched, registerErr = registerGenericMCPWithMutation(runtimeCLI, cfg, previousBinding)
	default:
		registerErr = fmt.Errorf("unsupported runtime %q", runtime)
	}
	if registerErr != nil {
		mcpTouched := registerTouched
		switch runtime {
		case transcriptcapture.RuntimeOpenClaw:
			mcpTouched = mcpTouched || openClawMCPPreTouched
		case transcriptcapture.RuntimeCopilot:
			mcpTouched = mcpTouched || copilotMCPPreTouched
		case transcriptcapture.RuntimeDSH:
			mcpTouched = mcpTouched || dshPatchPreTouched
		}
		var dshSelectionChanged *dshHookSelectionChangedError
		if runtime == transcriptcapture.RuntimeDSH && errors.As(registerErr, &dshSelectionChanged) {
			fmt.Fprintf(os.Stderr, "witself: register MCP: %v; preserving DeepSeek Harness transaction journal\n", registerErr)
			return 1
		}
		if providerMutationUncertain(registerErr) ||
			(providerPreflightChanged(registerErr) && mcpTouched) {
			fmt.Fprintf(os.Stderr, "witself: register MCP: %v; preserving %s routing and integration recovery state\n", registerErr, integrationDisplayName(runtime))
			return 1
		}
		rollbackInstall(mcpTouched, hooksTouched)
		fmt.Fprintf(os.Stderr, "witself: register MCP: %v\n", registerErr)
		return 1
	}
	registerTouched = registerTouched || openClawMCPPreTouched || copilotMCPPreTouched || dshPatchPreTouched
	// Phase-one OpenClaw, Antigravity, and Copilot integrations intentionally
	// retain HookModeNone and install no transcript hooks.
	if supportsTranscriptHooks(runtime) {
		if runtime != transcriptcapture.RuntimeDSH {
			hookPath, hooksTouched, err = installRuntimeHooksOwned(&cfg, previousBinding)
		}
	} else if previousConfigErr == nil && previousConfig.HookMode == transcriptcapture.HookModeUser {
		// A prior release could serialize an untested POSIX hook command for a
		// native Windows Claude or Grok profile. When upgrading to the MCP-only
		// Windows contract, remove that exact user hook instead of leaving a
		// stale launcher behind.
		hooksTouched, err = removeRuntimeHooksOwned(previousConfig)
	}
	if err != nil {
		rollbackInstall(registerTouched, hooksTouched)
		fmt.Fprintf(os.Stderr, "witself: install hooks: %v\n", err)
		return 1
	}
	if err := finalizeRuntimeIntegrationConfig(cfg); err != nil {
		rollbackInstall(registerTouched, hooksTouched)
		fmt.Fprintf(os.Stderr, "witself: finalize integration: %v\n", err)
		return 1
	}
	if isGenericProviderRuntime(runtime) {
		if err := validateGenericInstalledTopology(cfg); err != nil {
			rollbackInstall(registerTouched, hooksTouched)
			fmt.Fprintf(os.Stderr, "witself: finalize %s topology: %v\n", runtime, err)
			return 1
		}
		if err := verifyRuntimeHooksOwned(cfg); err != nil {
			rollbackInstall(registerTouched, hooksTouched)
			fmt.Fprintf(os.Stderr, "witself: finalize %s hooks: %v\n", runtime, err)
			return 1
		}
		if genericProviderJournal != nil {
			if err := clearGenericProviderTransaction(*genericProviderJournal); err != nil {
				fmt.Fprintf(os.Stderr, "witself: finalize %s transaction: %v\n", integrationDisplayName(runtime), err)
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeAntigravity && antigravityJournal != nil {
		if err := validateAntigravityInstalledArtifacts(cfg); err != nil {
			rollbackInstall(registerTouched, true)
			fmt.Fprintf(os.Stderr, "witself: finalize Antigravity topology: %v\n", err)
			return 1
		}
		if err := clearAntigravityTransaction(cfg.RuntimeConfigRoot, *antigravityJournal); err != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize Antigravity transaction: %v\n", err)
			return 1
		}
		if err := verifyAntigravityRuleApplies(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: %v\n", err)
		}
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		if err := validateOpenClawInstalledIntegration(cfg); err != nil {
			rollbackInstall(registerTouched, true)
			fmt.Fprintf(os.Stderr, "witself: finalize OpenClaw topology: %v\n", err)
			return 1
		}
		if openClawJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: finalize OpenClaw transaction: journal is missing")
			return 1
		}
		configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize OpenClaw transaction: %v\n", rootErr)
			return 1
		}
		if err := clearOpenClawTransaction(configRoot, *openClawJournal); err != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize OpenClaw transaction: %v\n", err)
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		if err := validateCopilotInstalledTopology(cfg); err != nil {
			rollbackInstall(registerTouched, true)
			fmt.Fprintf(os.Stderr, "witself: finalize GitHub Copilot topology: %v\n", err)
			return 1
		}
		if copilotJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: finalize GitHub Copilot transaction: journal is missing")
			return 1
		}
		if err := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); err != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize GitHub Copilot transaction: %v\n", err)
			return 1
		}
		if err := verifyCopilotServerEnabled(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: %v\n", err)
		}
	}
	if runtime == transcriptcapture.RuntimeDSH {
		warning, err := validateDSHCommitTopology(cfg)
		if err != nil {
			rollbackInstall(registerTouched, true)
			fmt.Fprintf(os.Stderr, "witself: finalize DeepSeek Harness topology: %v\n", err)
			return 1
		}
		if err := verifyRuntimeHooksOwned(cfg); err != nil {
			rollbackInstall(registerTouched, true)
			fmt.Fprintf(os.Stderr, "witself: finalize DeepSeek Harness hooks: %v\n", err)
			return 1
		}
		if warning != "" {
			fmt.Fprintf(os.Stderr, "witself: warning: %s\n", warning)
		}
		if dshJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: finalize DeepSeek Harness transaction: journal is missing")
			return 1
		}
		if err := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); err != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize DeepSeek Harness transaction: %v\n", err)
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeAntigravity && previousBinding != nil &&
		previousBinding.RuntimePluginSource != cfg.RuntimePluginSource {
		if cleanupErr := removeAntigravitySourceBundle(*previousBinding); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: warning: remove superseded Antigravity recovery bundle: %v\n", cleanupErr)
		}
	}

	if suppressIntegrationSuccessOutput {
		return 0
	}
	if loc.Name == "" {
		fmt.Printf("installed %s for agent %s\n", runtime, self.Identity.AgentName)
	} else {
		fmt.Printf("installed %s for agent %s at %s\n", runtime, self.Identity.AgentName, loc.Name)
	}
	if supportsTranscriptHooks(runtime) {
		fmt.Printf("hooks: %s (%s)\n", hookPath, hookMode)
	} else {
		fmt.Printf("transcript capture: unavailable (no supported %s hooks)\n", runtime)
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		serverName, nameErr := copilotMCPServerName(cfg)
		if nameErr != nil {
			fmt.Println("mcp: Witself-managed server")
		} else {
			fmt.Printf("mcp: %s\n", serverName)
		}
	} else {
		fmt.Println("mcp: witself")
	}
	if runtime == transcriptcapture.RuntimeAntigravity {
		fmt.Printf("plugin: %s (managed)\n", cfg.RuntimePluginPath)
	}
	hydrationCapability := memoryhydration.CapabilityFor(runtime)
	fmt.Printf("memory hydration: session=%s automatic=%t task=%s automatic=%t\n",
		hydrationCapability.SessionHydration.Delivery, hydrationCapability.SessionHydration.Automatic,
		hydrationCapability.TaskRecall.Delivery, hydrationCapability.TaskRecall.Automatic)
	if memoryRouting.managed {
		fmt.Printf("memory routing: %s (managed)\n", memoryRouting.path)
	}
	fmt.Println("next: " + installNextStep(runtime, runtimepkg.GOOS, useManagedHooks, memoryRouting))
	return 0
}

// installNextStep says what the person does after an install. It speaks of hooks only where the platform has them.
func installNextStep(runtime, platform string, managedHooks bool, memoryRouting runtimeMemoryRoutingSnapshot) string {
	bridge, userHooks := "", ""
	if supportsTranscriptHooksForPlatform(runtime, platform) {
		bridge, userHooks = " and hook bridge", "; global user hooks require no project trust"
	}
	restart := "restart " + runtime
	if memoryRouting.managed {
		restart = "restart " + memoryRouting.displayName + " and start a new task to load the managed memory-routing instructions"
	}
	switch {
	case managedHooks:
		return restart + "; managed hooks require no per-hook review"
	case runtime == transcriptcapture.RuntimeCodex:
		return "open /hooks in Codex once to review and trust the installed command hook; then start a new Codex task (or restart Codex) to load the managed memory-routing instructions"
	case runtime == transcriptcapture.RuntimeOpenClaw:
		return "start a new OpenClaw task to load the managed memory-routing instructions and guided MCP fallback"
	case runtime == transcriptcapture.RuntimeAntigravity:
		return "refresh MCP servers in Antigravity (or run /mcp in agy), then start a new task to load the managed plugin rule and guided MCP fallback"
	case runtime == transcriptcapture.RuntimeCopilot:
		return "start a new GitHub Copilot CLI session to load the managed instructions and guided MCP fallback"
	case runtime == transcriptcapture.RuntimeDSH:
		return "start a new DeepSeek Harness session to mount the patched MCP client" + bridge + " and load the managed instructions and guided MCP fallback"
	default:
		return restart + userHooks
	}
}

func validateIntegrationInstallPlatform(runtimeName, platform string) error {
	support := integrationPlatformSupport(runtimeName, platform)
	if support.SupportedOnPlatform {
		return nil
	}
	if support.Reason != "" {
		return errors.New(support.Reason)
	}
	return fmt.Errorf("%s integration is not supported on %s", runtimeName, platform)
}

// verifyInstallAgentIdentity pins an integration to the principal selected by
// the caller instead of merely trusting that the supplied token authenticates.
// Managed account resolution gives us an exact account id; explicit endpoint
// installs may not, but their requested realm and agent names still bind the
// token. The authenticated ids are persisted after this check and become the
// stronger runtime guard used by MCP.
func verifyInstallAgentIdentity(conn agentConnection, identity client.SelfIdentity) error {
	if identity.AccountID == "" || identity.RealmID == "" || identity.AgentID == "" ||
		identity.RealmName == "" || identity.AgentName == "" {
		return errors.New("server returned an incomplete agent identity; refusing to install")
	}
	if conn.AccountID != "" && conn.AccountID != identity.AccountID {
		return fmt.Errorf("local account %s authenticates against account %s; refusing to install an ambiguous binding", conn.AccountID, identity.AccountID)
	}
	if conn.RealmName != "" && conn.RealmName != identity.RealmName {
		return fmt.Errorf("requested realm %q authenticates as %q; refusing to install an ambiguous binding", conn.RealmName, identity.RealmName)
	}
	if conn.AgentName != "" && conn.AgentName != identity.AgentName {
		return fmt.Errorf("requested agent %q authenticates as %q; refusing to install an ambiguous binding", conn.AgentName, identity.AgentName)
	}
	return nil
}

func inferInstallAgent(accountName, realmName string) (string, error) {
	resolvedAccount, _, err := local.ResolveAccount(accountName)
	if err != nil {
		return "", err
	}
	realmName = strings.TrimSpace(realmName)
	if realmName == "" {
		realmName = strings.TrimSpace(os.Getenv("WITSELF_REALM"))
	}
	if realmName == "" {
		realmName = "default"
	}
	names, err := local.AgentNames(resolvedAccount, realmName)
	if err != nil {
		return "", err
	}
	switch len(names) {
	case 0:
		return "", fmt.Errorf("no local agent credential found for %s/%s; pass --agent after creating its token", resolvedAccount, realmName)
	case 1:
		return names[0], nil
	default:
		return "", fmt.Errorf("multiple local agents found for %s/%s (%s); pass --agent NAME", resolvedAccount, realmName, strings.Join(names, ", "))
	}
}

func uninstallCmd(args []string) int {
	const groupUsage = "usage: witself uninstall RUNTIME[,RUNTIME...]|all [flags]"
	if commandHelpRequested(args) {
		printCommandGroupHelp(os.Stdout, groupUsage,
			"witself uninstall RUNTIME[,RUNTIME...] [--managed-hooks]",
			"witself uninstall all [--dry-run] [--json]",
		)
		return 0
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, groupUsage)
		return 2
	}
	if strings.EqualFold(strings.TrimSpace(args[0]), "all") {
		return uninstallAllCmd(args[1:])
	}
	targets, err := runtimeTargets(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	if len(targets) > 1 {
		code := 0
		for _, target := range targets {
			if targetCode := uninstallCmd(append([]string{target}, args[1:]...)); targetCode != 0 {
				code = targetCode
			}
		}
		return code
	}
	runtime := targets[0]
	fs := flag.NewFlagSet("uninstall "+args[0], flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself uninstall RUNTIME[,RUNTIME...] [--managed-hooks]")
	managedHooks := fs.Bool("managed-hooks", false, "also remove administrator-managed hooks")
	flagArgs := args[1:]
	if commandHelpRequested(flagArgs) {
		flagArgs = []string{"--help"}
	}
	if parsed, code := parseCommandFlags(fs, flagArgs); !parsed {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself uninstall RUNTIME[,RUNTIME...] [--managed-hooks]")
		return 2
	}
	if *managedHooks && !supportsManagedHooks(runtime) {
		fmt.Fprintf(os.Stderr, "witself: %s does not support administrator-managed hooks\n", runtime)
		return 2
	}
	releaseOperationLock, lockErr := acquireRuntimeIntegrationOperationLock(runtime)
	if lockErr != nil {
		fmt.Fprintf(os.Stderr, "witself: acquire %s integration lock: %v\n", integrationDisplayName(runtime), lockErr)
		return 1
	}
	defer releaseOperationLock()
	if isGenericProviderRuntime(runtime) {
		pendingOperation := ""
		if pending, pendingErr := loadGenericProviderTransactionJournal(runtime); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted %s transaction: %v\n", integrationDisplayName(runtime), pendingErr)
			return 1
		}
		if recoveryErr := recoverGenericProviderTransaction(runtime); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted %s transaction: %v\n", integrationDisplayName(runtime), recoveryErr)
			return 1
		}
		if pendingOperation == genericProviderTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(runtime); errors.Is(loadErr, os.ErrNotExist) {
				if !suppressIntegrationSuccessOutput {
					fmt.Printf("recovered and completed interrupted %s uninstall; tokens and pending transcript events were preserved\n", runtime)
				}
				return 0
			}
		}
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		configRoot, rootErr := openClawOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve OpenClaw transaction root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadOpenClawTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted OpenClaw transaction: %v\n", pendingErr)
			return 1
		}
		if pendingOperation != "" {
			announceOpenClawChange()
		}
		if recoveryErr := recoverOpenClawTransactionForUninstall(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted OpenClaw transaction: %v\n", recoveryErr)
			return 1
		}
		if pendingOperation != "" {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeOpenClaw); errors.Is(loadErr, os.ErrNotExist) {
				if !suppressIntegrationSuccessOutput {
					fmt.Printf("recovered and removed interrupted openclaw %s; tokens and pending transcript events were preserved\n", pendingOperation)
				}
				return 0
			}
		}
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		configRoot, rootErr := copilotOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve GitHub Copilot config root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadCopilotTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted GitHub Copilot transaction: %v\n", pendingErr)
			return 1
		}
		if recoveryErr := recoverCopilotTransactionForUninstall(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted GitHub Copilot transaction: %v\n", recoveryErr)
			return 1
		}
		if pendingOperation != "" {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeCopilot); errors.Is(loadErr, os.ErrNotExist) {
				if !suppressIntegrationSuccessOutput {
					fmt.Printf("recovered and removed interrupted copilot %s; tokens and pending transcript events were preserved\n", pendingOperation)
				}
				return 0
			}
		}
	}
	if runtime == transcriptcapture.RuntimeDSH {
		configRoot, rootErr := dshOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve DeepSeek Harness config root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadDSHTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted DeepSeek Harness transaction: %v\n", pendingErr)
			return 1
		}
		if recoveryErr := recoverDSHTransaction(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted DeepSeek Harness transaction: %v\n", recoveryErr)
			return 1
		}
		if pendingOperation == dshTransactionUninstall {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeDSH); errors.Is(loadErr, os.ErrNotExist) {
				if !suppressIntegrationSuccessOutput {
					fmt.Println("recovered and completed interrupted dsh uninstall; tokens and pending transcript events were preserved")
				}
				return 0
			}
		}
	}
	antigravityCurrentConfigRoot := ""
	if runtime == transcriptcapture.RuntimeAntigravity {
		configRoot, rootErr := antigravityOperationLockRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve Antigravity config root: %v\n", rootErr)
			return 1
		}
		pendingOperation := ""
		if pending, pendingErr := loadAntigravityTransactionJournal(configRoot); pendingErr == nil {
			pendingOperation = pending.Operation
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "witself: inspect interrupted Antigravity transaction: %v\n", pendingErr)
			return 1
		}
		if recoveryErr := recoverAntigravityTransaction(configRoot); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: recover interrupted Antigravity transaction: %v\n", recoveryErr)
			return 1
		}
		if pendingOperation != "" {
			if _, loadErr := transcriptcapture.LoadConfig(transcriptcapture.RuntimeAntigravity); errors.Is(loadErr, os.ErrNotExist) {
				if !suppressIntegrationSuccessOutput {
					fmt.Printf("recovered and removed interrupted antigravity %s; tokens and pending transcript events were preserved\n", pendingOperation)
				}
				return 0
			}
		}
		currentRoot, currentRootErr := currentAntigravityConfigRoot()
		if currentRootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve current Antigravity config root: %v\n", currentRootErr)
			return 1
		}
		antigravityCurrentConfigRoot = currentRoot
	}
	cfg, cfgErr := transcriptcapture.LoadConfig(runtime)
	if cfgErr != nil && !errors.Is(cfgErr, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "witself: read integration: %v\n", cfgErr)
		return 1
	}
	if errors.Is(cfgErr, os.ErrNotExist) {
		fmt.Fprintf(
			os.Stderr,
			"witself: no %s integration record; no changes made (reinstall it to reconstruct a rollback-safe binding, then uninstall)\n",
			runtime,
		)
		return 1
	}
	if runtime == transcriptcapture.RuntimeAntigravity {
		if cfg.RuntimeConfigRoot != antigravityCurrentConfigRoot {
			fmt.Fprintf(os.Stderr, "witself: Antigravity config root changed from %s to %s; restore the HOME used for installation before uninstalling\n", cfg.RuntimeConfigRoot, antigravityCurrentConfigRoot)
			return 1
		}
		if err := restoreMissingAntigravityPieces(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "witself: restore missing Antigravity plugin or server entry: %v\n", err)
			return 1
		}
		if err := validateAntigravityInstalledTopology(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "witself: preflight Antigravity integration: %v\n", err)
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		currentEnvironment, environmentErr := captureOpenClawMCPEnvironment()
		if environmentErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve OpenClaw MCP environment: %v\n", environmentErr)
			return 1
		}
		if !equalOpenClawMCPEnvironment(currentEnvironment, cfg.MCPEnvironment) {
			fmt.Fprintln(os.Stderr, "witself: OpenClaw selector environment changed from the installed namespace; restore OPENCLAW_STATE_DIR, OPENCLAW_CONFIG_PATH, and WITSELF_HOME before uninstalling")
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		currentRoot, rootErr := currentCopilotConfigRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve GitHub Copilot config root: %v\n", rootErr)
			return 1
		}
		if currentRoot != cfg.RuntimeConfigRoot {
			fmt.Fprintf(os.Stderr, "witself: COPILOT_HOME changed from installed %s to %s; restore the installed value before uninstalling\n", cfg.RuntimeConfigRoot, currentRoot)
			return 1
		}
		currentEnvironment, environmentErr := captureCopilotMCPEnvironment()
		if environmentErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve GitHub Copilot MCP environment: %v\n", environmentErr)
			return 1
		}
		if !equalCopilotEnvironment(currentEnvironment, cfg.MCPEnvironment) {
			fmt.Fprintln(os.Stderr, "witself: WITSELF_HOME changed from the installed GitHub Copilot binding; restore it before uninstalling")
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeDSH {
		currentRoot, rootErr := currentDSHConfigRoot()
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve DeepSeek Harness config root: %v\n", rootErr)
			return 1
		}
		if currentRoot != cfg.RuntimeConfigRoot {
			fmt.Fprintf(os.Stderr, "witself: DSH_HOME changed from installed %s to %s; restore the installed value before uninstalling\n", cfg.RuntimeConfigRoot, currentRoot)
			return 1
		}
		currentEnvironment, environmentErr := captureDSHMCPEnvironment()
		if environmentErr != nil {
			fmt.Fprintf(os.Stderr, "witself: resolve DeepSeek Harness MCP environment: %v\n", environmentErr)
			return 1
		}
		if !equalDSHEnvironment(currentEnvironment, cfg.MCPEnvironment) {
			fmt.Fprintln(os.Stderr, "witself: WITSELF_HOME changed from the installed DeepSeek Harness binding; restore it before uninstalling")
			return 1
		}
	}
	witselfExecutable := ""
	var genericPersistedConfig *transcriptcapture.Config
	if isGenericProviderRuntime(runtime) {
		persisted := cfg
		genericPersistedConfig = &persisted
		witselfExecutable, err = currentExecutablePath()
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: locate current executable for %s ownership verification: %v\n", runtime, err)
			return 1
		}
		currentCLI, selectionErr := genericProviderRemovalCLI(cfg)
		if selectionErr != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", selectionErr)
			return 1
		}
		cfg, err = hydrateLegacyGenericProviderConfig(cfg, currentCLI, witselfExecutable)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: reconstruct existing %s binding: %v\n", runtime, err)
			return 1
		}
		witselfExecutable = cfg.MCPCommand
		if err := validateGenericInstalledTopology(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "witself: preflight %s MCP ownership: %v\n", runtime, err)
			return 1
		}
	}
	if cfg.HookMode != transcriptcapture.HookModeNone {
		if err := hydrateLegacyRuntimeHookOwnership(&cfg, cfg.MCPCommand); err != nil {
			fmt.Fprintf(os.Stderr, "witself: inspect installed runtime hook ownership: %v\n", err)
			return 1
		}
	}
	if *managedHooks && cfg.HookMode != transcriptcapture.HookModeManaged {
		fmt.Fprintln(os.Stderr, "witself: no administrator-managed hooks are owned by this integration; refusing an unscoped managed-hook removal")
		return 1
	}
	var cursorPermissionSnapshot cursorCLIConfigSnapshot
	cursorPermissionManaged := runtime == transcriptcapture.RuntimeCursor &&
		cursorConfigManagesWitselfMCPPermission(cfg.ManagedPermissions)
	if cursorPermissionManaged {
		cursorPermissionSnapshot, err = snapshotCursorCLIConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: inspect Cursor CLI permissions: %v\n", err)
			return 1
		}
	}
	// Reject malformed managed routing before invoking any runtime CLI. This is
	// intentionally read-only: CLI availability is the second preflight, and no
	// local integration state is changed unless both checks pass.
	if err := preflightRuntimeMemoryRoutingRemovalAt(runtime, cfg.RuntimeWorkspace); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	var previousBinding *transcriptcapture.Config
	var antigravityJournal *antigravityTransactionJournal
	var openClawJournal *openClawTransactionJournal
	var copilotJournal *copilotTransactionJournal
	var dshJournal *dshTransactionJournal
	var genericProviderJournal *genericProviderTransactionJournal
	if cfgErr == nil {
		previous := cfg
		previousBinding = &previous
		if runtime == transcriptcapture.RuntimeOpenClaw {
			witselfExecutable = cfg.MCPCommand
		}
		if witselfExecutable == "" {
			witselfExecutable, err = currentExecutablePath()
			if err != nil {
				witselfExecutable, err = os.Executable()
				if err != nil {
					fmt.Fprintf(os.Stderr, "witself: locate current executable for rollback: %v\n", err)
					return 1
				}
			}
		}
	}
	runtimeCLI := ""
	var runtimeCLIErr error
	switch runtime {
	case transcriptcapture.RuntimeOpenClaw:
		// The OpenClaw namespace is selected by the installed CLI binding.
		// Uninstall through that exact persisted command instead of whichever
		// `openclaw` binary now happens to win PATH lookup.
		runtimeCLI = cfg.RuntimeCLICommand
		_, _, runtimeCLIErr = inspectOpenClawMCPWithEnvironment(runtimeCLI, cfg.MCPEnvironment)
	case transcriptcapture.RuntimeAntigravity:
		// The plugin is an exact-owned directory and does not require a provider
		// CLI mutation to remove. Keep using the persisted CLI path only as part
		// of the durable binding; uninstall remains possible if agy was removed.
		runtimeCLI = cfg.RuntimeCLICommand
	case transcriptcapture.RuntimeCopilot:
		// Use the exact CLI and COPILOT_HOME recorded at installation instead of
		// whichever binary or profile happens to win the current shell lookup.
		runtimeCLI = cfg.RuntimeCLICommand
		runtimeCLIErr = validateCopilotCLISelection(runtimeCLI, cfg)
	case transcriptcapture.RuntimeDSH:
		// The home-level patch file is an exact-owned file, so removal needs no
		// provider CLI. Keep the persisted path as part of the durable binding and
		// let uninstall succeed even if dsh itself was removed.
		runtimeCLI = cfg.RuntimeCLICommand
	case transcriptcapture.RuntimeCodex,
		transcriptcapture.RuntimeClaudeCode,
		transcriptcapture.RuntimeGrokBuild,
		transcriptcapture.RuntimeCursor:
		runtimeCLI = cfg.RuntimeCLICommand
	default:
		runtimeCLI, runtimeCLIErr = findRuntimeCLI(runtime)
	}
	if runtime != transcriptcapture.RuntimeCursor && runtime != transcriptcapture.RuntimeAntigravity &&
		runtime != transcriptcapture.RuntimeDSH && runtimeCLIErr != nil {
		// Non-Cursor MCP registrations are owned by the runtime CLI. Preserve all
		// local state so a later retry can remove the complete integration.
		fmt.Fprintf(os.Stderr, "witself: cannot remove MCP registration: %v\n", runtimeCLIErr)
		return 1
	}
	if isGenericProviderRuntime(runtime) {
		if genericPersistedConfig == nil {
			fmt.Fprintln(os.Stderr, "witself: generic provider uninstall is missing its persisted integration preimage")
			return 1
		}
		_, exists, providerBefore, inspectErr := inspectGenericMCP(cfg)
		if inspectErr != nil || !exists {
			if inspectErr == nil {
				inspectErr = errors.New("exact-owned MCP registration disappeared before uninstall transaction")
			}
			fmt.Fprintf(os.Stderr, "witself: begin %s transaction: %v\n", integrationDisplayName(runtime), inspectErr)
			return 1
		}
		journal, journalErr := beginGenericProviderUninstallTransaction(*genericPersistedConfig, cfg, providerBefore)
		if journalErr != nil {
			fmt.Fprintf(os.Stderr, "witself: begin %s transaction: %v\n", integrationDisplayName(runtime), journalErr)
			return 1
		}
		genericProviderJournal = &journal
	}
	// OpenClaw, Copilot, and DeepSeek Harness retain their static policy until
	// the exact credential-bound MCP registration is gone. Other runtimes retain
	// the existing routing-first teardown, whose snapshot supports rollback.
	var memoryRouting runtimeMemoryRoutingSnapshot
	if runtime != transcriptcapture.RuntimeOpenClaw && runtime != transcriptcapture.RuntimeCopilot &&
		runtime != transcriptcapture.RuntimeDSH {
		memoryRouting, err = removeRuntimeMemoryRoutingInstructionsAt(runtime, cfg.RuntimeWorkspace)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
	}
	cursorPermissionTouched := false
	rollbackUninstall := func(hooksTouched, mcpTouched bool) {
		if runtime == transcriptcapture.RuntimeAntigravity {
			if mcpTouched && previousBinding != nil {
				if rollbackErr := restoreAntigravityUninstall(previousBinding); rollbackErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore Antigravity plugin: %v; preserving the transaction journal for recovery\n", rollbackErr)
					return
				}
			}
			if antigravityJournal != nil {
				if clearErr := clearAntigravityTransaction(cfg.RuntimeConfigRoot, *antigravityJournal); clearErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: clear failed Antigravity transaction: %v\n", clearErr)
				}
			}
			return
		}
		routingHandled := false
		mcpRestoreAllowed := true
		rollbackComplete := true
		if (runtime == transcriptcapture.RuntimeOpenClaw || runtime == transcriptcapture.RuntimeCopilot ||
			runtime == transcriptcapture.RuntimeDSH) && memoryRouting.managed {
			routingHandled = true
			if rollbackErr := memoryRouting.restore(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore %s memory routing instructions: %v\n", memoryRouting.displayName, rollbackErr)
				mcpRestoreAllowed = false
				rollbackComplete = false
			}
		}
		if cursorPermissionTouched {
			if rollbackErr := cursorPermissionSnapshot.restore(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore Cursor CLI permissions: %v\n", rollbackErr)
				rollbackComplete = false
			}
		}
		if runtime == transcriptcapture.RuntimeDSH && hooksTouched && previousBinding != nil {
			if rollbackErr := restoreRuntimeHooksOwned(nil, previousBinding); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v; preserving integration recovery state\n", rollbackErr)
				return
			}
			hooksTouched = false
		}
		if mcpTouched && mcpRestoreAllowed && previousBinding != nil && (runtimeCLIErr == nil || runtime == transcriptcapture.RuntimeCursor) {
			if rollbackErr := restoreRuntimeMCPBinding(runtime, runtimeCLI, witselfExecutable, previousBinding, previousBinding); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore MCP registration: %v\n", rollbackErr)
				rollbackComplete = false
			}
		}
		if hooksTouched && previousBinding != nil {
			if rollbackErr := restoreRuntimeHooksOwned(nil, previousBinding); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore runtime hooks: %v\n", rollbackErr)
				rollbackComplete = false
			}
		}
		if memoryRouting.managed && !routingHandled {
			if rollbackErr := memoryRouting.restore(); rollbackErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: restore %s memory routing instructions: %v\n", memoryRouting.displayName, rollbackErr)
				rollbackComplete = false
			}
		}
		if copilotJournal != nil && rollbackComplete {
			if clearErr := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed GitHub Copilot transaction: %v\n", clearErr)
			}
		}
		if dshJournal != nil && rollbackComplete {
			if clearErr := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed DeepSeek Harness transaction: %v\n", clearErr)
			}
		}
		if openClawJournal != nil && rollbackComplete {
			configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
			if rootErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: resolve failed OpenClaw transaction root: %v\n", rootErr)
			} else if clearErr := clearOpenClawTransaction(configRoot, *openClawJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed OpenClaw transaction: %v\n", clearErr)
			}
		}
		if genericProviderJournal != nil && rollbackComplete {
			if clearErr := clearGenericProviderTransaction(*genericProviderJournal); clearErr != nil {
				fmt.Fprintf(os.Stderr, "witself: warning: clear failed %s transaction: %v\n", integrationDisplayName(runtime), clearErr)
			}
		}
	}
	hooksTouched := false
	if runtime != transcriptcapture.RuntimeDSH {
		hooksTouched, err = removeRuntimeHooksOwned(cfg)
	}
	if err != nil {
		rollbackUninstall(hooksTouched, false)
		fmt.Fprintf(os.Stderr, "witself: remove runtime hooks: %v\n", err)
		return 1
	}
	if runtime == transcriptcapture.RuntimeAntigravity {
		previous := cfg
		journal, journalErr := beginAntigravityTransaction(antigravityTransactionUninstall, &previous, nil)
		if journalErr != nil {
			fmt.Fprintf(os.Stderr, "witself: begin Antigravity transaction: %v\n", journalErr)
			return 1
		}
		antigravityJournal = &journal
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		previous := cfg
		announceOpenClawChange()
		journal, journalErr := beginOpenClawTransaction(openClawTransactionUninstall, &previous, nil)
		if journalErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: begin OpenClaw transaction: %v\n", journalErr)
			return 1
		}
		openClawJournal = &journal
	}
	if runtime == transcriptcapture.RuntimeCopilot {
		previous := cfg
		journal, journalErr := beginCopilotTransaction(copilotTransactionUninstall, &previous, nil)
		if journalErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: begin GitHub Copilot transaction: %v\n", journalErr)
			return 1
		}
		copilotJournal = &journal
	}
	if runtime == transcriptcapture.RuntimeDSH {
		previous := cfg
		journal, journalErr := beginDSHTransaction(dshTransactionUninstall, &previous, nil)
		if journalErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: begin DeepSeek Harness transaction: %v\n", journalErr)
			return 1
		}
		dshJournal = &journal
	}
	mcpMutationTouched := false
	if runtime == transcriptcapture.RuntimeAntigravity {
		if _, removeErr := removeAntigravityPlugin(cfg); removeErr != nil {
			rollbackUninstall(hooksTouched, true)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", removeErr)
			return 1
		}
	} else if runtime == transcriptcapture.RuntimeOpenClaw {
		if openClawJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: OpenClaw transaction journal is missing before MCP removal")
			return 1
		}
		if err := validateOpenClawTransactionProviderBefore(*openClawJournal); err != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", err)
			return 1
		}
		expected, expectedErr := openClawMCPBindingFromConfig(witselfExecutable, cfg)
		if expectedErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: resolve installed MCP binding: %v\n", expectedErr)
			return 1
		}
		_, _, removalSnapshot, inspectErr := inspectOpenClawMCPState(runtimeCLI, cfg.MCPEnvironment)
		if inspectErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", inspectErr)
			return 1
		}
		mcpTouched, removeErr := unregisterOpenClawMCPWithSnapshot(runtimeCLI, &expected, &removalSnapshot)
		if removeErr != nil {
			if providerMutationUncertain(removeErr) {
				fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v; preserving OpenClaw routing and transaction journal\n", removeErr)
				return 1
			}
			rollbackUninstall(hooksTouched, mcpTouched)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", removeErr)
			return 1
		}
		mcpMutationTouched = mcpTouched
		memoryRouting, err = removeRuntimeMemoryRoutingInstructionsAt(runtime, cfg.RuntimeWorkspace)
		if err != nil {
			// Preserve the integration record and transaction journal. A retry
			// can finish the exact removal without restoring credential-bound
			// tools into a partially removed policy state.
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
	} else if runtime == transcriptcapture.RuntimeCopilot {
		if copilotJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: GitHub Copilot transaction journal is missing before MCP removal")
			return 1
		}
		if err := validateCopilotTransactionProviderBefore(*copilotJournal); err != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", err)
			return 1
		}
		_, _, removalSnapshot, inspectErr := inspectCopilotMCPState(runtimeCLI, cfg)
		if inspectErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", inspectErr)
			return 1
		}
		mcpTouched, removeErr := unregisterCopilotMCPWithSnapshot(runtimeCLI, &cfg, &removalSnapshot)
		if removeErr != nil {
			if providerMutationUncertain(removeErr) {
				fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v; preserving GitHub Copilot routing and transaction journal\n", removeErr)
				return 1
			}
			rollbackUninstall(hooksTouched, mcpTouched)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", removeErr)
			return 1
		}
		mcpMutationTouched = mcpTouched
		memoryRouting, err = removeRuntimeMemoryRoutingInstructionsAt(runtime, cfg.RuntimeWorkspace)
		if err != nil {
			// Preserve the integration record when exact policy removal cannot be
			// proven. MCP stays absent so no credential-bound tools lack policy.
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
	} else if runtime == transcriptcapture.RuntimeDSH {
		if dshJournal == nil {
			fmt.Fprintln(os.Stderr, "witself: DeepSeek Harness transaction journal is missing before patch removal")
			return 1
		}
		if err := validateDSHTransactionProviderBefore(*dshJournal); err != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", err)
			return 1
		}
		removalSnapshot, inspectErr := readDSHPatchSnapshot(cfg.RuntimeMCPConfigPath)
		if inspectErr != nil {
			rollbackUninstall(hooksTouched, false)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", inspectErr)
			return 1
		}
		mcpTouched, removeErr := removeDSHPatchBlockWithSnapshot(cfg, &removalSnapshot)
		if removeErr != nil {
			if providerMutationUncertain(removeErr) {
				fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v; preserving DeepSeek Harness routing and transaction journal\n", removeErr)
				return 1
			}
			rollbackUninstall(hooksTouched, mcpTouched)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", removeErr)
			return 1
		}
		mcpMutationTouched = mcpTouched
		hooksTouched, err = removeRuntimeHooksOwned(cfg)
		if err != nil {
			// Ownership drift cannot authorize reactivating a private bridge.
			fmt.Fprintf(os.Stderr, "witself: remove runtime hooks: %v; preserving DeepSeek Harness transaction journal\n", err)
			return 1
		}
		memoryRouting, err = removeRuntimeMemoryRoutingInstructionsAt(runtime, cfg.RuntimeWorkspace)
		if err != nil {
			// Preserve the integration record when exact policy removal cannot be
			// proven. MCP stays absent so no credential-bound tools lack policy.
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
	} else if isGenericProviderRuntime(runtime) {
		if err := unregisterGenericMCP(runtimeCLI, cfg); err != nil {
			rollbackUninstall(true, true)
			fmt.Fprintf(os.Stderr, "witself: unregister MCP: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(os.Stderr, "witself: warning: MCP registration was not removed: %v\n", runtimeCLIErr)
	}
	if runtime == transcriptcapture.RuntimeAntigravity {
		absent, stateErr := antigravitySharedMCPMatches(nil, &cfg)
		if stateErr != nil || !absent {
			rollbackUninstall(true, true)
			if stateErr != nil {
				fmt.Fprintf(os.Stderr, "witself: verify Antigravity shared MCP removal: %v\n", stateErr)
			} else {
				fmt.Fprintln(os.Stderr, "witself: Antigravity shared MCP entry reappeared during uninstall; restored the managed plugin and retained the integration")
			}
			return 1
		}
	}
	if cursorPermissionManaged && genericProviderJournal == nil {
		cursorPermissionTouched, err = cursorPermissionSnapshot.removeWitselfMCPPermission()
		if err != nil {
			mcpTouched := runtime == transcriptcapture.RuntimeCursor || runtimeCLIErr == nil
			if runtime == transcriptcapture.RuntimeOpenClaw || runtime == transcriptcapture.RuntimeCopilot ||
				runtime == transcriptcapture.RuntimeDSH {
				mcpTouched = mcpMutationTouched
			}
			rollbackUninstall(hooksTouched, mcpTouched)
			fmt.Fprintf(os.Stderr, "witself: remove Cursor CLI permissions: %v\n", err)
			return 1
		}
	}
	if err := removeRuntimeIntegrationConfig(runtime); err != nil {
		mcpTouched := runtime == transcriptcapture.RuntimeCursor || runtimeCLIErr == nil
		if runtime == transcriptcapture.RuntimeOpenClaw || runtime == transcriptcapture.RuntimeCopilot ||
			runtime == transcriptcapture.RuntimeDSH {
			mcpTouched = mcpMutationTouched
		}
		rollbackUninstall(hooksTouched, mcpTouched)
		fmt.Fprintf(os.Stderr, "witself: remove integration: %v\n", err)
		return 1
	}
	if runtime == transcriptcapture.RuntimeAntigravity {
		if antigravityJournal != nil {
			if recoveryErr := recoverAntigravityUninstallTransaction(cfg.RuntimeConfigRoot, *antigravityJournal); recoveryErr != nil {
				// The integration config was the uninstall commit marker. If final
				// convergence fails, make a best-effort exact restoration before
				// returning and retain the journal whenever restoration is incomplete.
				if saveErr := transcriptcapture.SaveConfig(cfg); saveErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore Antigravity integration config: %v\n", saveErr)
				} else if restoreErr := restoreAntigravityUninstall(&cfg); restoreErr != nil {
					fmt.Fprintf(os.Stderr, "witself: warning: restore Antigravity policy after finalization failure: %v\n", restoreErr)
				}
				fmt.Fprintf(os.Stderr, "witself: finalize Antigravity transaction: %v\n", recoveryErr)
				return 1
			}
		}
	}
	if runtime == transcriptcapture.RuntimeCopilot && copilotJournal != nil {
		if recoveryErr := recoverCopilotUninstallTransaction(*copilotJournal); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize GitHub Copilot transaction: %v\n", recoveryErr)
			return 1
		}
		if clearErr := clearCopilotTransaction(cfg.RuntimeConfigRoot, *copilotJournal); clearErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize GitHub Copilot transaction: %v\n", clearErr)
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeDSH && dshJournal != nil {
		if recoveryErr := recoverDSHUninstallTransaction(*dshJournal); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize DeepSeek Harness transaction: %v\n", recoveryErr)
			return 1
		}
		if clearErr := clearDSHTransaction(cfg.RuntimeConfigRoot, *dshJournal); clearErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize DeepSeek Harness transaction: %v\n", clearErr)
			return 1
		}
	}
	if runtime == transcriptcapture.RuntimeOpenClaw && openClawJournal != nil {
		if recoveryErr := recoverOpenClawUninstallTransaction(*openClawJournal); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize OpenClaw transaction: %v\n", recoveryErr)
			return 1
		}
		configRoot, rootErr := openClawTransactionRootFromConfig(cfg)
		if rootErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize OpenClaw transaction: %v\n", rootErr)
			return 1
		}
		if clearErr := clearOpenClawTransaction(configRoot, *openClawJournal); clearErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize OpenClaw transaction: %v\n", clearErr)
			return 1
		}
	}
	if genericProviderJournal != nil {
		if recoveryErr := recoverGenericProviderTransaction(runtime); recoveryErr != nil {
			fmt.Fprintf(os.Stderr, "witself: finalize %s transaction: %v\n", integrationDisplayName(runtime), recoveryErr)
			return 1
		}
	}
	if !suppressIntegrationSuccessOutput {
		fmt.Printf("uninstalled %s integration; tokens and pending transcript events were preserved\n", runtime)
	}
	return 0
}

func runtimeTargets(value string) ([]string, error) {
	parts := strings.Split(value, ",")
	targets := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, errors.New("runtime list contains an empty item")
		}
		runtimeName, err := transcriptcapture.NormalizeRuntime(part)
		if err != nil {
			return nil, err
		}
		if !seen[runtimeName] {
			targets = append(targets, runtimeName)
			seen[runtimeName] = true
		}
	}
	return targets, nil
}

func transcriptHook(args []string) int {
	started := time.Now()
	// Curator processes intentionally inherit provider/runtime credentials so
	// they can run local inference, but their own hooks must not feed the
	// resulting synthesis conversation back into the transcript ledger. That
	// would create a self-sustaining curation loop.
	if strings.TrimSpace(os.Getenv("WITSELF_CURATOR_SESSION")) != "" {
		return 0
	}
	fs := flag.NewFlagSet("transcript hook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	runtime := fs.String("runtime", "", "codex|claude-code|grok-build|cursor|dsh")
	account := fs.String("account", "", "installed account name")
	realm := fs.String("realm", "", "installed realm name")
	agent := fs.String("agent", "", "installed agent name")
	location := fs.String("location", "", "optional installation location label")
	witselfHome := fs.String("witself-home", "", "installed Witself state root")
	if err := fs.Parse(args); err != nil {
		return 0
	}
	if foreignGrokCompatibilityHook(*runtime, os.Getenv(grokHookEventEnv)) {
		return 0
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxHookInputBytes+1))
	if err != nil || len(raw) > maxHookInputBytes {
		fmt.Fprintln(os.Stderr, "witself capture: hook input could not be queued")
		return 0
	}
	if strings.TrimSpace(*witselfHome) != "" {
		canonicalHome, homeErr := cleanCopilotAbsolutePath("hook WITSELF_HOME", *witselfHome)
		if homeErr != nil || canonicalHome != *witselfHome {
			if homeErr == nil {
				homeErr = errors.New("hook WITSELF_HOME must be canonical")
			}
			fmt.Fprintf(os.Stderr, "witself capture: %v\n", homeErr)
			return 0
		}
		priorHome, hadPriorHome := os.LookupEnv("WITSELF_HOME")
		if homeErr = os.Setenv("WITSELF_HOME", canonicalHome); homeErr != nil {
			fmt.Fprintf(os.Stderr, "witself capture: set WITSELF_HOME: %v\n", homeErr)
			return 0
		}
		defer func() {
			if hadPriorHome {
				_ = os.Setenv("WITSELF_HOME", priorHome)
			} else {
				_ = os.Unsetenv("WITSELF_HOME")
			}
		}()
		installed, loadErr := transcriptcapture.LoadConfig(*runtime)
		if loadErr != nil {
			recordHydrationSetupFailure(*runtime, raw, *account, *realm, *agent, *location, started)
			fmt.Fprintf(os.Stderr, "witself capture: verify WITSELF_HOME binding: %v\n", loadErr)
			return 0
		}
		if isGenericProviderRuntime(installed.Runtime) && installed.MCPEnvironment["WITSELF_HOME"] != canonicalHome {
			fmt.Fprintln(os.Stderr, "witself capture: WITSELF_HOME does not match the installed provider binding")
			return 0
		}
	}
	event, err := transcriptcapture.EnqueueHookForBinding(*runtime, *account, *realm, *agent, *location, raw)
	if errors.Is(err, transcriptcapture.ErrEphemeralSessionSkipped) {
		return 0
	}
	if err != nil {
		recordHydrationSetupFailure(*runtime, raw, *account, *realm, *agent, *location, started)
		fmt.Fprintf(os.Stderr, "witself capture: %v\n", err)
		return 0
	}
	if os.Getenv("WITSELF_CAPTURE_NO_FLUSH") == "" {
		if (event.HookEvent == "Stop" && event.Runtime != transcriptcapture.RuntimeDSH) || event.HookEvent == "SessionEnd" {
			// A one-shot runtime can exit immediately after its terminal hook.
			// Deliver the common case before returning, then leave any retry or
			// longer drain to a flusher independent of the runtime's lifetime.
			_ = runHookForegroundFlush(*runtime)
		}
		// dsh appends turn/end only after its synchronous Stop returns. Keep
		// that event durable and let the detached flusher wait for the fence.
		if err := startBackgroundFlush(*runtime); err != nil {
			fmt.Fprintf(os.Stderr, "witself capture: queued locally; background flush did not start: %v\n", err)
		}
	}
	output, err := automaticHydrationHook(context.Background(), event)
	if err != nil {
		// Hydration is optional context, never an availability dependency for a
		// user prompt. The transcript event remains queued and the runtime must
		// continue without model-visible Witself context.
		fmt.Fprintf(os.Stderr, "witself hydration: unavailable; continuing without automatic context: %v\n", err)
		return 0
	}
	if len(output) > 0 {
		_, _ = fmt.Fprintln(os.Stdout, string(output))
	}
	return 0
}

// recordHydrationSetupFailure covers failures before capture can return a
// normalized event. Only native automatic lifecycle names are eligible; raw
// input and binding selectors never enter the observation.
func recordHydrationSetupFailure(runtime string, raw []byte, account, realm, agent, location string, started time.Time) {
	runtimeName, err := transcriptcapture.NormalizeRuntime(runtime)
	if err != nil {
		return
	}
	var input struct {
		HookEventName  string `json:"hook_event_name"`
		SessionID      string `json:"session_id"`
		TranscriptPath string `json:"transcript_path"`
	}
	if json.Unmarshal(raw, &input) != nil || input.SessionID == "" ||
		(runtimeName == transcriptcapture.RuntimeCodex && strings.TrimSpace(input.TranscriptPath) == "") {
		return
	}
	capability := memoryhydration.CapabilityFor(runtimeName)
	eligible := (input.HookEventName == memoryhydration.EventSessionStart && capability.SessionHydration.Automatic) ||
		(input.HookEventName == memoryhydration.EventUserPromptSubmit && capability.TaskRecall.Automatic)
	if !eligible {
		return
	}
	outcome := memoryhydration.OutcomeConfigError
	if cfg, err := transcriptcapture.LoadConfig(runtimeName); err == nil {
		for _, pair := range [][2]string{{account, cfg.Account}, {realm, cfg.Realm}, {agent, cfg.Agent}, {location, cfg.Location.Name}} {
			if expected := strings.TrimSpace(pair[0]); expected != "" && expected != pair[1] {
				outcome = memoryhydration.OutcomeBindingMismatch
				break
			}
		}
	}
	_ = memoryhydration.AppendObservation(runtimeName, memoryhydration.NewObservation(memoryhydration.Result{
		Outcome: outcome, Elapsed: time.Since(started),
	}))
}

type installedHydrationSource struct {
	cfg     transcriptcapture.Config
	conn    *agentConnection
	surface string
}

func (s *installedHydrationSource) connect(ctx context.Context) (agentConnection, error) {
	if s.conn != nil {
		return *s.conn, nil
	}
	conn, err := connectInstalledAgent(ctx, s.cfg, nil)
	if err != nil {
		return agentConnection{}, err
	}
	s.conn = &conn
	return conn, nil
}

func (s *installedHydrationSource) Self(ctx context.Context, opts client.SelfOptions) (client.SelfDigest, error) {
	conn, err := s.connect(ctx)
	if err != nil {
		return client.SelfDigest{}, err
	}
	opts.HydrationSurface = s.surface
	return client.GetSelf(ctx, conn.Endpoint, conn.Token, opts)
}

func (s *installedHydrationSource) Recall(ctx context.Context, in client.MemoryRecallInput) (client.MemoryRecallPage, error) {
	conn, err := s.connect(ctx)
	if err != nil {
		return client.MemoryRecallPage{}, err
	}
	page, err := client.RecallMemories(ctx, conn.Endpoint, conn.Token, in)
	if err != nil {
		return client.MemoryRecallPage{}, err
	}
	return *page, nil
}

// automaticHydrationHook uses the exact installed identity and emits context
// only for runtime/event pairs with a documented model-visible hook channel.
// Execute owns the short deadline and the renderer's byte/sensitivity bounds.
func automaticHydrationHook(ctx context.Context, event transcriptcapture.Event) (output []byte, err error) {
	started := time.Now()
	capability := memoryhydration.CapabilityFor(event.Runtime)
	eligible := (event.HookEvent == memoryhydration.EventSessionStart && capability.SessionHydration.Automatic) ||
		(event.HookEvent == memoryhydration.EventUserPromptSubmit && capability.TaskRecall.Automatic)
	result := memoryhydration.Result{Outcome: memoryhydration.OutcomeConfigError}
	defer func() {
		if eligible {
			result.Elapsed = time.Since(started)
			// Observation persistence is best effort and must never interfere
			// with output delivery or the hook's fail-open exit contract.
			_ = memoryhydration.AppendObservation(event.Runtime, memoryhydration.NewObservation(result))
		}
	}()
	cfg, err := transcriptcapture.LoadConfig(event.Runtime)
	if err != nil {
		return nil, err
	}
	surface := "session"
	if event.HookEvent == memoryhydration.EventUserPromptSubmit {
		surface = "prompt"
	}
	result, err = memoryhydration.Execute(ctx, memoryhydration.Config{}, memoryhydration.Binding{
		AccountID: cfg.AccountID, RealmID: cfg.RealmID, RealmName: cfg.Realm,
		AgentID: cfg.AgentID, AgentName: cfg.AgentName,
	}, memoryhydration.Request{
		Runtime: event.Runtime, Event: event.HookEvent, Prompt: event.Body,
	}, &installedHydrationSource{cfg: cfg, surface: surface})
	if err != nil || !result.Injected {
		return nil, err
	}
	return hydrationHookOutput(event.Runtime, event.HookEvent, &result)
}

func hydrationHookOutput(runtime, event string, result *memoryhydration.Result) ([]byte, error) {
	output, err := memoryhydration.HookOutput(runtime, event, result.Context)
	if err != nil {
		result.Outcome = memoryhydration.OutcomeOutputRejected
		result.Injected = false
	}
	return output, err
}

func integrationCmd(args []string) int {
	if len(args) == 0 || args[0] != "status" {
		fmt.Fprintln(os.Stderr, "usage: witself integration status --runtime RUNTIME")
		if commandHelpRequested(args) {
			return 0
		}
		return 2
	}
	fs := flag.NewFlagSet("integration status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself integration status --runtime RUNTIME")
	runtime := fs.String("runtime", "", "installed runtime name")
	if parsed, code := parseCommandFlags(fs, args[1:]); !parsed {
		return code
	}
	runtimeName, err := transcriptcapture.NormalizeRuntime(*runtime)
	if err != nil || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself integration status --runtime RUNTIME")
		return 2
	}
	now := time.Now().UTC()
	observations, err := memoryhydration.ReadObservations(runtimeName, now.Add(-24*time.Hour), now)
	if err != nil {
		fmt.Println("memory hydration: local ledger unavailable")
		return 0
	}
	summary := memoryhydration.SummarizeObservations(observations)
	if summary.Attempts == 0 {
		fmt.Println("memory hydration: no recent hydration (last 24h)")
		return 0
	}
	fmt.Printf("memory hydration (last 24h): attempts=%d injected=%d failures=%d p95_latency_ms=%.1f elided_count=%d\n",
		summary.Attempts, summary.Injected, summary.Failures, summary.P95LatencyMS, summary.ElidedCount)
	return 0
}

func transcriptFlush(args []string) int {
	return transcriptFlushWithClock(args, time.Now, transcriptFlushContext)
}

func transcriptFlushWithClock(args []string, now func() time.Time, newContext func(bool) (context.Context, context.CancelFunc)) int {
	return transcriptFlushWithLease(args, now, newContext, transcriptcapture.AcquireFlushLock)
}

func transcriptFlushWithLease(
	args []string, now func() time.Time, newContext func(bool) (context.Context, context.CancelFunc),
	acquire func(string) (func(), bool, error),
) (exitCode int) {
	fs := flag.NewFlagSet("transcript flush", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	runtime := fs.String("runtime", "", "codex|claude-code|grok-build|cursor")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runtimeName, err := transcriptcapture.NormalizeRuntime(*runtime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	detached := strings.TrimSpace(os.Getenv(captureDetachedFlushEnv)) != ""
	lockDeadline := time.Now().Add(foregroundFlushLockMaxWait)
	var release func()
	for {
		var acquired bool
		release, acquired, err = acquire(runtimeName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: acquire capture lock: %v\n", err)
			return 1
		}
		if acquired {
			break
		}
		if detached {
			return 0
		}
		if !time.Now().Before(lockDeadline) {
			fmt.Fprintln(os.Stderr, "witself: timed out waiting for the active transcript flush")
			return 1
		}
		time.Sleep(foregroundFlushLockPollPeriod)
	}
	d := &captureDrain{
		runtime: runtimeName, now: now, started: now(), pacing: loadCapturePacing(runtimeName),
		created: make(map[string]client.Transcript), closed: make(map[string]bool),
		failed: make(map[string]bool), activityFailed: make(map[string]bool), attempted: make(map[string]struct{}),
		charged: make(map[captureChargeKey]captureBackoff),
	}
	initial := make(map[string]struct{})
	seen := make(map[string]struct{})
	held := make(map[string]error)
	blocked := make(map[string]error)
	lockHeld, handoffEligible := true, false
	pacingReported := false
	var handoffErr error
	tryHandoff := func(pending []transcriptcapture.PendingEvent, known map[string]struct{}) {
		if d.handoff(pending, known, blocked, held) {
			handoffErr = startBackgroundFlush(runtimeName)
		}
	}
	defer func() {
		if lockHeld {
			release()
			if handoffEligible {
				if pending, err := transcriptcapture.Pending(runtimeName); err == nil {
					tryHandoff(pending, initial)
				}
			}
		}
		if !pacingReported {
			d.pacing.writeProblems(os.Stderr)
		}
		if handoffErr != nil {
			fmt.Fprintf(os.Stderr, "witself: restart capture flush: %v\n", handoffErr)
			exitCode = 1
		}
	}()

	// Scan after releasing the lease so an enqueue that raced the owner
	// can be picked up by at most one successor.
	releaseScan := func() ([]transcriptcapture.PendingEvent, error) {
		release()
		lockHeld = false
		remaining, err := transcriptcapture.Pending(runtimeName)
		if err == nil {
			tryHandoff(remaining, seen)
		}
		return remaining, err
	}
	pending, err := transcriptcapture.Pending(runtimeName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "transcript flush: %v\n", err)
		return 1
	}
	rememberCapturePaths(pending, initial)
	rememberCapturePaths(pending, seen)
	pending, quarantined := partitionEphemeralCodex(runtimeName, pending, held)
	if len(pending) == 0 {
		remaining, err := releaseScan()
		if err != nil {
			fmt.Fprintf(os.Stderr, "transcript flush: %v\n", err)
			return 1
		}
		remaining, _ = dropEphemeralCodex(runtimeName, remaining, held)
		deferred := countBlockedCaptureEvents(remaining, nil, held)
		if quarantined > 0 || deferred > 0 {
			writeTranscriptFlushSummary(runtimeName, 0, deferred, quarantined, remaining, nil)
		}
		writeSkippedEphemeralSessionSummary(runtimeName)
		if deferred > 0 {
			return 1
		}
		return 0
	}
	d.cfg, err = transcriptcapture.LoadConfig(runtimeName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "transcript flush: %v\n", err)
		if quarantined > 0 {
			writeTranscriptFlushSummary(runtimeName, 0, 0, quarantined, nil, nil)
			writeSkippedEphemeralSessionSummary(runtimeName)
		}
		return 1
	}
	handoffEligible = true
	ctx, cancel := newContext(detached)
	defer cancel()
	var deferredErr error

	for {
		// A new fence can unblock preparation. A failed or previously attempted
		// request cannot be reopened by a new event on this owner.
		reopenRetryableBlockedTranscripts(pending, blocked, seen)
		ready, err := prepareTranscriptFlushEvents(pending, d.cfg, blocked, held)
		if deferredErr == nil {
			deferredErr = err
		}
		ready = slices.DeleteFunc(ready, func(item transcriptcapture.PendingEvent) bool {
			_, attempted := d.attempted[item.Path]
			return attempted || !d.eligible(captureGroupKey(item.Event))
		})
		if len(ready) == 0 {
			if !detached || (runtimeName != transcriptcapture.RuntimeDSH && runtimeName != transcriptcapture.RuntimeGrokBuild) {
				break
			}
			var retried bool
			pending, retried, err = waitNativeFlushRetry(ctx, runtimeName, blocked, held)
			if err != nil {
				fmt.Fprintf(os.Stderr, "witself: retry native capture completion: %v\n", err)
				return 1
			}
			if !retried {
				break
			}
			// Use the new view after the native readiness delay.
			rememberCapturePaths(pending, seen)
			nativeReady, prepareErr := prepareTranscriptFlushEvents(pending, d.cfg, blocked, held)
			if deferredErr == nil {
				deferredErr = prepareErr
			}
			ready = slices.DeleteFunc(nativeReady, func(item transcriptcapture.PendingEvent) bool {
				_, attempted := d.attempted[item.Path]
				return attempted || !d.eligible(captureGroupKey(item.Event))
			})
		}
		if err := d.snapshot(ctx, ready); err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		pending, err = transcriptcapture.Pending(runtimeName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: read capture outbox: %v\n", err)
			return 1
		}
		var moved int
		pending, moved = partitionEphemeralCodex(runtimeName, pending, held)
		quarantined += moved
	}

	d.prunePacing(pending)
	remaining, err := releaseScan()
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: recheck capture outbox: %v\n", err)
		return 1
	}
	remaining, _ = dropEphemeralCodex(runtimeName, remaining, held)
	deferred := countBlockedCaptureEvents(remaining, blocked, held)
	for _, item := range remaining {
		if _, heldForPath := held[item.Path]; heldForPath {
			continue
		}
		if _, blockedForGroup := blocked[item.Event.TranscriptExternalID()]; blockedForGroup {
			continue
		}
		key := captureGroupKey(item.Event)
		state := d.pacing.Groups[key]
		if d.failed[key] || state.Parked || state.Ledger.Step != 0 || state.Activity.Step != 0 {
			deferred++
		}
	}
	hasUnresolved := deferred > countHeldForBindingCaptureEvents(remaining, held)
	if hasUnresolved && deferredErr != nil {
		fmt.Fprintf(os.Stderr, "witself: finalize capture event: %v\n", deferredErr)
	}
	if d.flushed != 0 || quarantined != 0 || !d.onlyActivityFailed(remaining, held, blocked) {
		writeTranscriptFlushSummary(runtimeName, d.flushed, deferred, quarantined, remaining, &d.cfg)
	}
	if len(d.pacing.Groups) != 0 || d.pacing.hasProblems() {
		writeCapturePacingStatus(os.Stderr, remaining, &d.cfg, d.pacing, d.now(), held, blocked, d.failed, 32)
		pacingReported = true
	}
	writeSkippedEphemeralSessionSummary(runtimeName)
	if hasUnresolved {
		return 1
	}
	return 0
}

func dropEphemeralCodex(
	runtimeName string,
	pending []transcriptcapture.PendingEvent,
	held map[string]error,
) (kept []transcriptcapture.PendingEvent, dropped int) {
	if runtimeName != transcriptcapture.RuntimeCodex {
		return pending, 0
	}
	kept = make([]transcriptcapture.PendingEvent, 0, len(pending))
	for _, pendingEvent := range pending {
		if strings.TrimSpace(pendingEvent.Event.SourceTranscriptPath) == "" {
			if _, isHeld := held[pendingEvent.Path]; !isHeld {
				dropped++
				continue
			}
		}
		kept = append(kept, pendingEvent)
	}
	return kept, dropped
}

// partitionEphemeralCodex applies the upload boundary to every outbox snapshot
// taken while this flush holds the lock, including snapshots taken while a
// long-running flush is draining. An older hooked binary can continue to queue
// pathless Codex events until it is upgraded, so the initial partition alone is
// not a sufficient boundary. Failed moves are retained and held for the rest
// of this run; excluding those already-held paths from later attempts also
// reports each failure only once.
func partitionEphemeralCodex(
	runtimeName string,
	pending []transcriptcapture.PendingEvent,
	held map[string]error,
) (remaining []transcriptcapture.PendingEvent, quarantined int) {
	if runtimeName != transcriptcapture.RuntimeCodex || len(pending) == 0 {
		return pending, 0
	}
	candidates := make([]transcriptcapture.PendingEvent, 0, len(pending))
	for _, pendingEvent := range pending {
		if strings.TrimSpace(pendingEvent.Event.SourceTranscriptPath) != "" {
			continue
		}
		if _, isHeld := held[pendingEvent.Path]; !isHeld {
			candidates = append(candidates, pendingEvent)
		}
	}
	if len(candidates) == 0 {
		return pending, 0
	}
	moved, unmoved, err := transcriptcapture.QuarantineEphemeral(runtimeName, candidates)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: quarantine ephemeral capture event: %v\n", err)
	}
	unmovedPaths := make(map[string]struct{}, len(unmoved))
	for _, pendingEvent := range unmoved {
		unmovedPaths[pendingEvent.Path] = struct{}{}
	}
	remaining = make([]transcriptcapture.PendingEvent, 0, len(pending)-len(moved))
	for _, pendingEvent := range pending {
		if strings.TrimSpace(pendingEvent.Event.SourceTranscriptPath) == "" {
			if _, wasHeld := held[pendingEvent.Path]; !wasHeld {
				if _, wasNotMoved := unmovedPaths[pendingEvent.Path]; !wasNotMoved {
					continue
				}
			}
			held[pendingEvent.Path] = errors.New("ephemeral Codex capture event could not be quarantined")
		}
		remaining = append(remaining, pendingEvent)
	}
	return remaining, len(moved)
}

func writeTranscriptFlushSummary(
	runtime string,
	flushed, deferred, quarantined int,
	remaining []transcriptcapture.PendingEvent,
	cfg *transcriptcapture.Config,
) {
	if deferred > 0 {
		fmt.Fprintf(os.Stderr, "flushed %d %s transcript event(s); deferred %d incomplete or mismatched event(s)",
			flushed, runtime, deferred)
		writeDeferredBuckets(runtime, deferred, remaining, cfg)
	} else {
		fmt.Fprintf(os.Stderr, "flushed %d %s transcript event(s)", flushed, runtime)
	}
	if quarantined > 0 {
		fmt.Fprintf(os.Stderr, "; quarantined %d ephemeral event(s)", quarantined)
	}
	fmt.Fprintln(os.Stderr)
}

// writeDeferredBuckets shows the backlog's shape, not its content. Events the
// upload gate holds are attributed to a missing terminal, an orphaned run, or a
// session with no local state. With a readable binding, identity mismatches
// have their own bucket. Other reasons, such as a server rejection, are the
// remainder.
func writeDeferredBuckets(runtime string, deferred int, remaining []transcriptcapture.PendingEvent, cfg *transcriptcapture.Config) {
	summary, err := transcriptcapture.SummarizeDeferred(runtime, remaining, cfg)
	if err != nil {
		return
	}
	fmt.Fprintf(os.Stderr, " (%s %d, %s %d, %s %d",
		transcriptcapture.DeferredBucketNoFence, summary.NoFence,
		transcriptcapture.DeferredBucketRunMismatch, summary.RunMismatch,
		transcriptcapture.DeferredBucketSessionUnbound, summary.SessionUnbound)
	if cfg != nil {
		fmt.Fprintf(os.Stderr, ", %s %d", transcriptcapture.DeferredBucketIdentityMismatch, summary.IdentityMismatch)
	}
	if other := deferred - summary.Total(); other > 0 {
		fmt.Fprintf(os.Stderr, ", other %d", other)
	}
	fmt.Fprint(os.Stderr, ")")
}

const transcriptStatusUsage = "usage: witself transcript status --runtime RUNTIME"

// transcriptStatus reports the local capture backlog for one runtime, using the
// same value-free buckets that a flush prints when it defers work.
func transcriptStatus(args []string) int {
	return transcriptStatusWithClock(args, time.Now)
}

func transcriptStatusWithClock(args []string, now func() time.Time) int {
	fs := flag.NewFlagSet("transcript status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, transcriptStatusUsage)
	runtime := fs.String("runtime", "", "capture runtime (codex|claude-code|grok-build|cursor|openclaw|antigravity|copilot)")
	if parsed, code := parseCommandFlags(fs, args); !parsed {
		return code
	}
	runtimeName, err := transcriptcapture.NormalizeRuntime(*runtime)
	if err != nil || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, transcriptStatusUsage)
		return 2
	}
	pending, err := transcriptcapture.Pending(runtimeName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: read capture outbox: %v\n", err)
		return 1
	}
	var binding *transcriptcapture.Config
	if cfg, err := transcriptcapture.LoadConfig(runtimeName); err == nil {
		binding = &cfg
	}
	summary, err := transcriptcapture.SummarizeDeferred(runtimeName, pending, binding)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: read capture state: %v\n", err)
		return 1
	}
	fmt.Printf("%s capture: %d queued event(s); deferred %d (%s %d, %s %d, %s %d",
		runtimeName, len(pending), summary.Total(),
		transcriptcapture.DeferredBucketNoFence, summary.NoFence,
		transcriptcapture.DeferredBucketRunMismatch, summary.RunMismatch,
		transcriptcapture.DeferredBucketSessionUnbound, summary.SessionUnbound)
	if binding != nil {
		fmt.Printf(", %s %d", transcriptcapture.DeferredBucketIdentityMismatch, summary.IdentityMismatch)
	}
	fmt.Println(")")
	// Finish the stdout line first, so a shared terminal never splits it.
	if binding == nil && len(pending) > 0 {
		fmt.Fprintf(os.Stderr, "witself: identity-mismatch not classified: no readable %s binding\n", runtimeName)
	}
	writeSkippedEphemeralSessionSummary(runtimeName)
	pacing := loadCapturePacing(runtimeName)
	if len(pacing.Groups) != 0 || pacing.hasProblems() {
		writeCapturePacingStatus(os.Stdout, pending, binding, pacing, now(), nil, nil, nil, maxCapturePacingKeys)
	}
	return 0
}

func writeSkippedEphemeralSessionSummary(runtime string) {
	skipped, err := transcriptcapture.SkippedSessions(runtime)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: read skipped ephemeral sessions: %v\n", err)
		return
	}
	if len(skipped) == 0 {
		return
	}
	var events uint64
	for _, session := range skipped {
		events += session.Events
	}
	fmt.Fprintf(os.Stderr,
		"skipped ephemeral sessions: %d session(s), %d event(s) (not captured; see ~/.witself/capture/skipped/%s/)\n",
		len(skipped), events, runtime)
}

type captureActivitySelection struct {
	index int
	transcriptcapture.PendingEvent
}

// latestCaptureActivitySelections retains the first event at an equal maximum
// timestamp. The activity projection advances only on a strictly newer
// EventOccurredAt, so this matches the event that the old per-event loop left
// visible while reducing the HTTP work to one request per transcript. The
// selections are emitted at their original event indexes so equal maxima from
// different transcripts retain their old request order too.
func latestCaptureActivitySelections(
	ready []transcriptcapture.PendingEvent,
) []captureActivitySelection {
	latest := make(map[string]captureActivitySelection)
	for index, pendingEvent := range ready {
		key := captureGroupKey(pendingEvent.Event)
		selection, exists := latest[key]
		if !exists || pendingEvent.Event.OccurredAt.After(selection.Event.OccurredAt) {
			latest[key] = captureActivitySelection{index: index, PendingEvent: pendingEvent}
		}
	}
	selections := make([]captureActivitySelection, 0, len(latest))
	for index, pendingEvent := range ready {
		selection, exists := latest[captureGroupKey(pendingEvent.Event)]
		if exists && selection.index == index {
			selections = append(selections, selection)
		}
	}
	return selections
}

func transcriptFlushContext(detached bool) (context.Context, context.CancelFunc) {
	if detached {
		return context.WithTimeout(context.Background(), detachedFlushMaxDuration)
	}
	// An explicit foreground flush is the deterministic delivery fence. Each
	// HTTP request remains bounded by the client timeout, but a valid large
	// backlog must not fail merely because the full drain takes two minutes.
	return context.WithCancel(context.Background())
}

// prepareTranscriptFlushEvents selects the events this flush may upload.
// blocked is keyed by transcript and covers retryable transcript-wide waits
// (turn gates, deferred finalization) and per-run rejections. held is keyed
// by outbox path: an event captured under a different runtime binding, or an
// ephemeral Codex event whose quarantine move failed, cannot be uploaded in
// this run. The transcript key is identity-free, so holding one path aside
// must not block later eligible events in the same session. Held events stay
// pending and never count as uploadable work. Identity-mismatched events are
// held for their binding and are not a flush error.
func prepareTranscriptFlushEvents(
	pending []transcriptcapture.PendingEvent,
	cfg transcriptcapture.Config,
	blocked map[string]error,
	held map[string]error,
) ([]transcriptcapture.PendingEvent, error) {
	ready := make([]transcriptcapture.PendingEvent, 0, len(pending))
	readiness := transcriptcapture.NewReadinessIndex(pending)
	var firstErr error
	for _, pendingEvent := range pending {
		if _, exists := held[pendingEvent.Path]; exists {
			continue
		}
		transcriptID := pendingEvent.Event.TranscriptExternalID()
		if _, exists := blocked[transcriptID]; exists {
			continue
		}
		if err := captureEventBindingError(pendingEvent.Event, cfg); err != nil {
			held[pendingEvent.Path] = err
			if firstErr == nil && !errors.Is(err, transcriptcapture.ErrIdentityMismatch) {
				firstErr = err
			}
			continue
		}
		if !readiness.UploadReady(pendingEvent) {
			// A prompt and its turn stay local until a terminal fence reveals
			// whether a later sealed tool requires synchronous suppression.
			// Durable completion keeps partially rejected turns ready after the
			// terminal file is acknowledged, but holds stale unredacted snapshots.
			// A later hook creates a new outbox path and reopens this retryable
			// transcript through the normal background-flush logic.
			blocked[transcriptID] = nil
			continue
		}
		finalized, uploadReady, err := transcriptcapture.FinalizePending(pendingEvent)
		if err != nil {
			blocked[transcriptID] = err
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !uploadReady {
			blocked[transcriptID] = nil
			continue
		}
		ready = append(ready, finalized)
	}
	return ready, firstErr
}

func captureEventBindingError(event transcriptcapture.Event, cfg transcriptcapture.Config) error {
	return transcriptcapture.EventBindingError(event, cfg)
}

func hasUnblockedCaptureEvent(pending []transcriptcapture.PendingEvent, blocked, held map[string]error) bool {
	for _, pendingEvent := range pending {
		if _, isHeld := held[pendingEvent.Path]; isHeld {
			continue
		}
		if _, exists := blocked[pendingEvent.Event.TranscriptExternalID()]; !exists {
			return true
		}
	}
	return false
}

func countBlockedCaptureEvents(pending []transcriptcapture.PendingEvent, blocked, held map[string]error) int {
	count := 0
	for _, pendingEvent := range pending {
		if _, isHeld := held[pendingEvent.Path]; isHeld {
			count++
			continue
		}
		if _, exists := blocked[pendingEvent.Event.TranscriptExternalID()]; exists {
			count++
		}
	}
	return count
}

// countHeldForBindingCaptureEvents exempts only the held reason recorded by
// this flush. Another failure stays a failure even when its identity differs.
func countHeldForBindingCaptureEvents(pending []transcriptcapture.PendingEvent, held map[string]error) int {
	count := 0
	for _, pendingEvent := range pending {
		if errors.Is(held[pendingEvent.Path], transcriptcapture.ErrIdentityMismatch) {
			count++
		}
	}
	return count
}

type pendingCaptureAppendBatch struct {
	inputs []client.AppendTranscriptEntryInput
	events []transcriptcapture.PendingEvent
}

// capturePendingAppendBatches coalesces whole events in pending order. An
// event that exceeds either append limit by itself retains the exact batches
// produced by the old per-event path; only such an event may span batches.
func capturePendingAppendBatches(
	pending []transcriptcapture.PendingEvent,
) ([]pendingCaptureAppendBatch, map[string]int, error) {
	const envelopeBytes = len(`{"entries":[]}`)
	batches := make([]pendingCaptureAppendBatch, 0, len(pending)/maxCaptureAppendBatchEntries+1)
	remainingBatches := make(map[string]int, len(pending))
	current := pendingCaptureAppendBatch{
		inputs: make([]client.AppendTranscriptEntryInput, 0, min(len(pending), maxCaptureAppendBatchEntries)),
		events: make([]transcriptcapture.PendingEvent, 0, min(len(pending), maxCaptureAppendBatchEntries)),
	}
	currentBytes := envelopeBytes
	flushCurrent := func() {
		if len(current.inputs) == 0 {
			return
		}
		batches = append(batches, current)
		current = pendingCaptureAppendBatch{
			inputs: make([]client.AppendTranscriptEntryInput, 0, min(len(pending), maxCaptureAppendBatchEntries)),
			events: make([]transcriptcapture.PendingEvent, 0, min(len(pending), maxCaptureAppendBatchEntries)),
		}
		currentBytes = envelopeBytes
	}
	for _, pendingEvent := range pending {
		remainingBatches[pendingEvent.Path] = 0
		eventBatches, err := captureAppendBatches(pendingEvent.Event.Entries())
		if err != nil {
			return nil, nil, err
		}
		if len(eventBatches) == 0 {
			continue
		}
		if len(eventBatches) > 1 {
			flushCurrent()
			for _, inputs := range eventBatches {
				batches = append(batches, pendingCaptureAppendBatch{
					inputs: inputs,
					events: []transcriptcapture.PendingEvent{pendingEvent},
				})
				remainingBatches[pendingEvent.Path]++
			}
			continue
		}

		inputs := eventBatches[0]
		eventBytes, err := captureAppendRequestBytes(inputs)
		if err != nil {
			return nil, nil, err
		}
		separatorBytes := 0
		if len(current.inputs) > 0 {
			separatorBytes = 1
		}
		if len(current.inputs)+len(inputs) > maxCaptureAppendBatchEntries ||
			currentBytes+separatorBytes+eventBytes-envelopeBytes > maxCaptureAppendRequestBytes {
			flushCurrent()
			separatorBytes = 0
		}
		if len(inputs) > maxCaptureAppendBatchEntries || eventBytes > maxCaptureAppendRequestBytes {
			return nil, nil, errors.New("one capture event batch exceeds the safe append request size")
		}
		current.inputs = append(current.inputs, inputs...)
		current.events = append(current.events, pendingEvent)
		currentBytes += separatorBytes + eventBytes - envelopeBytes
		remainingBatches[pendingEvent.Path]++
	}
	flushCurrent()
	return batches, remainingBatches, nil
}

func captureAppendRequestBytes(inputs []client.AppendTranscriptEntryInput) (int, error) {
	bytes := len(`{"entries":[]}`)
	for index, input := range inputs {
		raw, err := json.Marshal(input)
		if err != nil {
			return 0, err
		}
		if index > 0 {
			bytes++
		}
		bytes += len(raw)
	}
	return bytes, nil
}

var errCaptureAppendReceipt = errors.New("uncorrelated capture append receipt")

func appendCaptureEntries(ctx context.Context, conn agentConnection, transcriptID string, inputs []client.AppendTranscriptEntryInput) error {
	entries, err := client.AppendTranscriptEntries(ctx, conn.Endpoint, conn.Token, transcriptID, inputs)
	if err != nil {
		return err
	}
	if !captureAppendReceiptMatches(transcriptID, inputs, entries) {
		return errCaptureAppendReceipt
	}
	return nil
}

func captureAppendReceiptMatches(transcriptID string, inputs []client.AppendTranscriptEntryInput, entries []client.TranscriptEntry) bool {
	if len(inputs) != len(entries) {
		return false
	}
	rowsByKey := make(map[string]string, len(entries))
	keysByRow := make(map[string]string, len(entries))
	for index, entry := range entries {
		key := strings.TrimSpace(inputs[index].ExternalID)
		if key == "" || entry.ExternalID != key || entry.TranscriptID != transcriptID || strings.TrimSpace(entry.ID) == "" {
			return false
		}
		if row, exists := rowsByKey[key]; exists && row != entry.ID {
			return false
		}
		if priorKey, exists := keysByRow[entry.ID]; exists && priorKey != key {
			return false
		}
		rowsByKey[key] = entry.ID
		keysByRow[entry.ID] = key
	}
	return true
}

// appendSingleCaptureEvent isolates an event from a shared batch that could not
// acknowledge any of its events.
func captureAppendBatches(entries []transcriptcapture.Entry) ([][]client.AppendTranscriptEntryInput, error) {
	const envelopeBytes = len(`{"entries":[]}`)
	batches := make([][]client.AppendTranscriptEntryInput, 0, len(entries)/maxCaptureAppendBatchEntries+1)
	current := make([]client.AppendTranscriptEntryInput, 0, min(len(entries), maxCaptureAppendBatchEntries))
	currentBytes := envelopeBytes
	flushCurrent := func() {
		if len(current) == 0 {
			return
		}
		batches = append(batches, current)
		current = make([]client.AppendTranscriptEntryInput, 0, min(len(entries), maxCaptureAppendBatchEntries))
		currentBytes = envelopeBytes
	}
	for _, entry := range entries {
		input := client.AppendTranscriptEntryInput{
			// Captured terminal output can contain NUL, which PostgreSQL TEXT
			// and jsonb reject; sanitizing here also repairs events already
			// queued in the outbox, so a wedged backlog flushes on upgrade.
			ExternalID: entry.ExternalID, Role: entry.Role, Body: nulsafe.ReplaceString(entry.Body),
			Payload: entry.Payload, Model: entry.Model,
			ReplyToExternalID: entry.ReplyToExternalID,
		}
		if len(input.Payload) > 0 {
			if sanitized, _, err := nulsafe.SanitizeJSON(input.Payload); err == nil {
				input.Payload = sanitized
			}
		}
		raw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		separatorBytes := 0
		if len(current) > 0 {
			separatorBytes = 1
		}
		if len(current) == maxCaptureAppendBatchEntries ||
			currentBytes+separatorBytes+len(raw) > maxCaptureAppendRequestBytes {
			flushCurrent()
			separatorBytes = 0
		}
		if currentBytes+separatorBytes+len(raw) > maxCaptureAppendRequestBytes {
			return nil, errors.New("one capture entry exceeds the safe append request size")
		}
		current = append(current, input)
		currentBytes += separatorBytes + len(raw)
	}
	flushCurrent()
	return batches, nil
}

func rememberCapturePaths(pending []transcriptcapture.PendingEvent, seen map[string]struct{}) {
	for _, pendingEvent := range pending {
		seen[pendingEvent.Path] = struct{}{}
	}
}

func reopenRetryableBlockedTranscripts(
	pending []transcriptcapture.PendingEvent,
	blocked map[string]error,
	seen map[string]struct{},
) {
	for _, pendingEvent := range pending {
		if _, alreadySeen := seen[pendingEvent.Path]; alreadySeen {
			continue
		}
		transcriptID := pendingEvent.Event.TranscriptExternalID()
		if reason, exists := blocked[transcriptID]; exists && reason == nil {
			delete(blocked, transcriptID)
		}
	}
	rememberCapturePaths(pending, seen)
}

// waitNativeFlushRetry reopens only unfinished native Stops whose durable
// retry schedule is due. The detached process must make progress without a
// subsequent hook or a new outbox path. Each finalizer's persisted deadline
// bounds retries across process restarts.
func waitNativeFlushRetry(
	ctx context.Context,
	runtimeName string,
	blocked, held map[string]error,
) ([]transcriptcapture.PendingEvent, bool, error) {
	var retryAt func(transcriptcapture.PendingEvent) (time.Time, bool)
	switch runtimeName {
	case transcriptcapture.RuntimeDSH:
		retryAt = transcriptcapture.DSHNativeRetryAt
	case transcriptcapture.RuntimeGrokBuild:
		retryAt = transcriptcapture.GrokNativeRetryAt
	default:
		return nil, false, nil
	}
	pending, err := transcriptcapture.Pending(runtimeName)
	if err != nil {
		return nil, false, err
	}
	var next time.Time
	for _, candidate := range pending {
		if _, exists := held[candidate.Path]; exists {
			continue
		}
		reason, exists := blocked[candidate.Event.TranscriptExternalID()]
		if !exists || reason != nil {
			continue
		}
		if at, ok := retryAt(candidate); ok && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	if next.IsZero() {
		return pending, false, nil
	}
	if err := ctx.Err(); err != nil {
		return pending, false, err
	}
	timer := time.NewTimer(max(time.Until(next), 0))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return pending, false, ctx.Err()
	case <-timer.C:
	}
	if err := ctx.Err(); err != nil {
		return pending, false, err
	}
	now := time.Now()
	for _, candidate := range pending {
		if _, exists := held[candidate.Path]; exists {
			continue
		}
		transcriptID := candidate.Event.TranscriptExternalID()
		if reason, exists := blocked[transcriptID]; !exists || reason != nil {
			continue
		}
		if at, ok := retryAt(candidate); ok && !at.After(now) {
			delete(blocked, transcriptID)
		}
	}
	return pending, true, nil
}

func transcriptTail(args []string) int {
	transcriptID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		transcriptID = strings.TrimSpace(args[0])
		args = args[1:]
	}
	fs := flag.NewFlagSet("transcript tail", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	realm := fs.String("realm", "default", "local realm name")
	agent := fs.String("agent", "", "local agent name")
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent or operator token")
	limit := fs.Int("limit", 20, "newest entries to return (1-500)")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if transcriptID == "" {
		transcriptID = strings.TrimSpace(fs.Arg(0))
	}
	if transcriptID == "" || *limit < 1 || *limit > 500 {
		fmt.Fprintln(os.Stderr, "usage: witself transcript tail TRANSCRIPT_ID [--limit 20]")
		return 2
	}
	ctx := context.Background()
	var ep, tok string
	var err error
	if strings.TrimSpace(*agent) != "" {
		conn, connectErr := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
		err = connectErr
		ep, tok = conn.Endpoint, conn.Token
	} else {
		ep, tok, err = connectDomain(ctx, *account, *endpoint, *tokenFile)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	page, err := client.GetTranscriptPage(ctx, ep, tok, transcriptID, client.TranscriptPageOptions{Limit: *limit, Tail: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(page)
	}
	for _, entry := range page.Entries {
		fmt.Printf("--- %d  %s  %s  %s ---\n", entry.Sequence, entry.Role, entry.ID, formatTime(entry.CreatedAt))
		if entry.Body != "" {
			fmt.Printf("%s\n", safeText(entry.Body))
		}
		fmt.Println()
	}
	return 0
}

// runHookForegroundFlush bounds the entire optional delivery attempt, including
// lock acquisition and native transcript finalization. Running the existing
// flush command keeps its delivery and redaction rules identical; an explicit
// manual foreground flush retains its full, unbounded drain semantics.
func runHookForegroundFlush(runtime string) error {
	ctx, cancel := context.WithTimeout(context.Background(), hookForegroundFlushMaxDuration)
	defer cancel()
	executable, err := currentExecutablePath()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, executable, "transcript", "flush", "--runtime", runtime)
	// Nil standard streams connect directly to os.DevNull, with no parent-owned
	// pipes or copy goroutines. Clear an inherited detached flag so this attempt
	// uses the normal foreground drain while its outer deadline bounds it.
	cmd.Env = append(os.Environ(), captureDetachedFlushEnv+"=")
	return cmd.Run()
}

func startBackgroundFlush(runtime string) error {
	executable, err := currentExecutablePath()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, "transcript", "flush", "--runtime", runtime)
	// Nil standard streams use os.DevNull directly. io.Discard would create
	// pipes whose readers disappear as soon as the hook process exits.
	detachCaptureFlush(cmd)
	cmd.Env = append(os.Environ(), captureDetachedFlushEnv+"=1")
	return startCaptureFlushProcess(cmd)
}

// Tests retain the exact started process here so even a child delayed before
// its first instruction remains owned and can be reaped on assertion failure.
var startCaptureFlushProcess = func(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// startBackgroundAutomaticCuratorIfPending remains only for the explicitly
// invoked legacy `memory curate auto` command. Runtime transcript hooks never
// call it; normal curation is performed by an active foreground agent.
func startBackgroundAutomaticCuratorIfPending(runtimeName string, cfg transcriptcapture.Config) error {
	if strings.TrimSpace(cfg.AgentID) == "" {
		return nil
	}
	store, err := memorycurator.DefaultAutoStore(cfg.AgentID)
	if err != nil {
		return err
	}
	inspection, err := store.Inspect()
	if err != nil {
		return err
	}
	if !inspection.Configured || !inspection.Config.Enabled || inspection.PendingWakeCount == 0 {
		return nil
	}
	executable, err := currentExecutablePath()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, "memory", "curate", "auto", "run", "--runtime", runtimeName, "--supervise")
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func currentExecutablePath() (string, error) {
	if override := strings.TrimSpace(os.Getenv(witselfExecutableTestEnv)); override != "" {
		return filepath.Abs(override)
	}
	var path string
	var err error
	if strings.ContainsRune(os.Args[0], filepath.Separator) {
		path, err = filepath.Abs(os.Args[0])
	} else {
		path, err = exec.LookPath(os.Args[0])
	}
	if err != nil {
		return "", err
	}
	for _, part := range strings.Split(filepath.Clean(path), string(filepath.Separator)) {
		if strings.HasPrefix(part, "go-build") {
			return "", errors.New("go run uses a temporary executable; build Witself to a persistent path before installing")
		}
	}
	return path, nil
}

func supportsManagedHooks(runtime string) bool {
	return supportsManagedHooksForPlatform(runtime, runtimepkg.GOOS)
}

func supportsManagedHooksForPlatform(runtime, platform string) bool {
	if platform != "darwin" && platform != "linux" {
		return false
	}
	return runtime == transcriptcapture.RuntimeCodex || runtime == transcriptcapture.RuntimeClaudeCode
}

func supportsTranscriptHooks(runtime string) bool {
	return supportsTranscriptHooksForPlatform(runtime, runtimepkg.GOOS)
}

func supportsTranscriptHooksForPlatform(runtime, platform string) bool {
	if platform != "darwin" && platform != "linux" && platform != "windows" {
		return false
	}
	switch runtime {
	case transcriptcapture.RuntimeCodex:
		return true
	case transcriptcapture.RuntimeClaudeCode,
		transcriptcapture.RuntimeGrokBuild,
		transcriptcapture.RuntimeCursor,
		transcriptcapture.RuntimeDSH:
		// Codex has a dedicated commandWindows contract. The other providers'
		// hook command fields currently use POSIX shell quoting, so advertise
		// their hook surface only where that execution contract is tested.
		return platform == "darwin" || platform == "linux"
	default:
		return false
	}
}

var semanticVersionPattern = regexp.MustCompile(`(?i)\bv?([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:[-+][0-9a-z][0-9a-z.-]*)?)\b`)

var (
	runtimeVersionProbeTimeout = 5 * time.Second
	runtimeVersionProbeWait    = 2 * time.Second
	errRuntimeCLIIncompatible  = errors.New("runtime CLI is incompatible with this operating-system boundary")
	errRuntimeCLICapability    = errors.New("runtime CLI was found but its required integration capability probe failed")
)

func detectRuntimeVersion(runtimeName, runtimeCLI string) string {
	return detectRuntimeVersionWithEnvironment(runtimeName, runtimeCLI, nil)
}

func detectRuntimeVersionWithEnvironment(runtimeName, runtimeCLI string, environment map[string]string) string {
	if runtimeName == transcriptcapture.RuntimeCopilot {
		configRoot, err := currentCopilotConfigRoot()
		if err != nil {
			return ""
		}
		raw, err := runCopilotCLI(runtimeCLI, configRoot, runtimeVersionProbeTimeout, "--version")
		if err != nil {
			return ""
		}
		return parseRuntimeVersionOutput(raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runtimeVersionProbeTimeout)
	defer cancel()
	// Version output is part of the executable's stdout contract. Keep stderr
	// separate: GUI-backed CLIs such as Cursor can emit unrelated diagnostics
	// there before printing their real semantic version on stdout.
	args := []string{"--version"}
	cmd := providerCommandContext(ctx, runtimeCLI, args...)
	if runtimeName == transcriptcapture.RuntimeOpenClaw && environment != nil {
		cmd = openClawCommandContext(ctx, runtimeCLI, environment, args...)
	}
	cleanup, err := isolateProviderCLIWorkingDirectory(cmd, runtimeName)
	if err != nil {
		return ""
	}
	defer cleanup()
	output := &antigravityValidationOutput{limit: antigravityPluginValidationOutputLimit}
	cmd.Stdout = output
	cmd.WaitDelay = runtimeVersionProbeWait
	err = cmd.Run()
	if err != nil {
		return ""
	}
	return parseRuntimeVersionOutput([]byte(output.String()))
}

func parseRuntimeVersionOutput(raw []byte) string {
	if match := semanticVersionPattern.FindSubmatch(raw); len(match) == 2 {
		return string(match[1])
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > 256 {
			line = line[:256]
		}
		return line
	}
	return ""
}

func findRuntimeCLI(runtime string) (string, error) {
	return findRuntimeCLIWithEnvironment(runtime, nil)
}

func findRuntimeCLIWithEnvironment(runtime string, environment map[string]string) (string, error) {
	candidates := []string{}
	var probeArgs []string
	switch runtime {
	case transcriptcapture.RuntimeCodex:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("CODEX_CLI_PATH")))
		if path, err := exec.LookPath("codex"); err == nil {
			candidates = append(candidates, path)
		}
		candidates = append(candidates, "/Applications/ChatGPT.app/Contents/Resources/codex")
		probeArgs = []string{"mcp", "add", "--help"}
	case transcriptcapture.RuntimeClaudeCode:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("CLAUDE_CLI_PATH")))
		if path, err := exec.LookPath("claude"); err == nil {
			candidates = append(candidates, path)
		}
		probeArgs = []string{"mcp", "add-json", "--help"}
	case transcriptcapture.RuntimeGrokBuild:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("GROK_CLI_PATH")))
		if path, err := exec.LookPath("grok"); err == nil {
			candidates = append(candidates, path)
		}
		probeArgs = []string{"mcp", "add", "--help"}
	case transcriptcapture.RuntimeCursor:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("CURSOR_CLI_PATH")))
		if path, err := exec.LookPath("cursor-agent"); err == nil {
			candidates = append(candidates, path)
		}
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(home, ".local", "bin", "cursor-agent"))
		}
		// Some installations expose an MCP-capable binary as `cursor`. Keep it
		// as a compatibility candidate only after the exact capability output
		// below proves that it is the Agent CLI rather than the desktop launcher.
		if path, err := exec.LookPath("cursor"); err == nil {
			candidates = append(candidates, path)
		}
		// identifyCursorCLI below runs the probe.
	case transcriptcapture.RuntimeOpenClaw:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("OPENCLAW_CLI_PATH")))
		if path, err := exec.LookPath("openclaw"); err == nil {
			candidates = append(candidates, path)
		}
		probeArgs = []string{"mcp", "add", "--help"}
	case transcriptcapture.RuntimeAntigravity:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("ANTIGRAVITY_CLI_PATH")))
		if path, err := exec.LookPath("agy"); err == nil {
			candidates = append(candidates, path)
		}
		if home, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(home, ".local", "bin", "agy"))
		}
		// Antigravity plugin subcommands do not implement conventional nested
		// --help handling; `plugin uninstall --help` targets a plugin literally
		// named --help. Probe only the read-only top-level version contract.
		probeArgs = []string{"--version"}
	case transcriptcapture.RuntimeCopilot:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("COPILOT_CLI_PATH")))
		if path, err := exec.LookPath("copilot"); err == nil {
			candidates = append(candidates, path)
		}
		probeArgs = []string{"mcp", "add", "--help"}
	case transcriptcapture.RuntimeDSH:
		candidates = append(candidates, strings.TrimSpace(os.Getenv("DSH_CLI_PATH")))
		if path, err := exec.LookPath("dsh"); err == nil {
			candidates = append(candidates, path)
		}
		// dsh registers MCP servers through its profile patch files, not a `mcp
		// add` subcommand, so the read-only version contract is the only probe
		// that does not boot a profile or create a session.
		probeArgs = []string{"--version"}
	}
	seen := map[string]bool{}
	foundExistingCandidate := false
	foundIncompatibleCandidate := false
	grokAsCursorCLI := ""
	foundOtherCursorCLI := false
	probeTimeout := runtimeCLICapabilityProbeTimeout
	if runtime == transcriptcapture.RuntimeOpenClaw {
		probeTimeout = openClawCLIReadTimeout
	}
	for _, candidate := range candidates {
		if candidate == "" || seen[candidate] {
			continue
		}
		seen[candidate] = true
		absolute, absoluteErr := filepath.Abs(candidate)
		if absoluteErr != nil {
			continue
		}
		candidatePath := filepath.Clean(absolute)
		info, statErr := os.Stat(candidatePath)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		foundExistingCandidate = true
		// The desktop launcher `cursor` is not a cursor-agent, so it does not
		// hide that the only cursor-agent here is Grok Build.
		cursorAgent := runtime == transcriptcapture.RuntimeCursor && filepath.Base(candidatePath) != "cursor"
		if err := validateRuntimeCLIPlatformBoundary(candidatePath); err != nil {
			foundOtherCursorCLI = foundOtherCursorCLI || cursorAgent
			if errors.Is(err, errRuntimeCLIIncompatible) {
				foundIncompatibleCandidate = true
			}
			continue
		}
		if runtime == transcriptcapture.RuntimeCursor {
			switch identifyCursorCLI(candidatePath) {
			case cursorCLICursor:
				return candidatePath, nil
			case cursorCLIGrok:
				grokAsCursorCLI = defaultString(grokAsCursorCLI, candidatePath)
			default:
				foundOtherCursorCLI = foundOtherCursorCLI || cursorAgent
			}
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		cmd := providerCommandContext(ctx, candidatePath, probeArgs...)
		if runtime == transcriptcapture.RuntimeOpenClaw && environment != nil {
			cmd = openClawCommandContext(ctx, candidatePath, environment, probeArgs...)
		}
		if runtime == transcriptcapture.RuntimeCopilot {
			cancel()
			configRoot, rootErr := currentCopilotConfigRoot()
			if rootErr != nil {
				continue
			}
			if _, probeErr := runCopilotCLI(candidatePath, configRoot, probeTimeout, probeArgs...); probeErr == nil {
				return candidatePath, nil
			}
			continue
		}
		cleanup, isolateErr := isolateProviderCLIWorkingDirectory(cmd, runtime)
		if isolateErr != nil {
			cancel()
			continue
		}
		err := cmd.Run()
		cleanup()
		cancel()
		if err == nil {
			return candidatePath, nil
		}
	}
	if grokAsCursorCLI != "" && !foundOtherCursorCLI {
		return "", cursorCLIIsGrokError(grokAsCursorCLI)
	}
	if foundIncompatibleCandidate {
		return "", fmt.Errorf("%w: %s resolved to a Windows executable; install and run both Witself and the provider CLI inside the same Windows or WSL environment", errRuntimeCLIIncompatible, runtime)
	}
	if foundExistingCandidate {
		if runtime == transcriptcapture.RuntimeCursor {
			return "", fmt.Errorf("%w: no cursor executable passed its MCP capability probe; %s", errRuntimeCLICapability, cursorDesktopAppHint)
		}
		return "", fmt.Errorf("%w: no %s executable passed its MCP capability probe", errRuntimeCLICapability, runtime)
	}
	return "", fmt.Errorf("no %s executable with MCP support was found", runtime)
}

func validateRuntimeCLIPlatformBoundary(path string) error {
	return validateRuntimeCLIPlatformBoundaryForPlatform(runtimepkg.GOOS, path)
}

func validateRuntimeCLIPlatformBoundaryForPlatform(platform, path string) error {
	if platform != "linux" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	var magic [2]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil {
		return nil
	}
	if magic == [2]byte{'M', 'Z'} {
		return errRuntimeCLIIncompatible
	}
	return nil
}

func registerMCP(runtime, runtimeCLI, witselfExecutable, account, realm, agent, location string) error {
	serveArgs := runtimeMCPServeArgs(runtime, witselfExecutable, account, realm, agent, location)
	if runtime == transcriptcapture.RuntimeCursor {
		if err := registerCursorMCP(serveArgs); err != nil {
			return err
		}
		if err := requireCursorCLI(runtimeCLI); err != nil {
			_ = unregisterCursorMCP()
			return fmt.Errorf("approve Cursor MCP: %w", err)
		}
		output, err := runLegacyProviderCLI(runtimeCLI, 15*time.Second, "mcp", "enable", "witself")
		if err != nil {
			_ = unregisterCursorMCP()
			return fmt.Errorf("approve Cursor MCP: %w: %s", err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	var removeArgs, addArgs []string
	switch runtime {
	case transcriptcapture.RuntimeCodex:
		removeArgs = []string{"mcp", "remove", "witself"}
		addArgs = append([]string{"mcp", "add", "witself", "--"}, serveArgs...)
	case transcriptcapture.RuntimeClaudeCode:
		removeArgs = []string{"mcp", "remove", "--scope", "user", "witself"}
		addArgs = append([]string{"mcp", "add", "--scope", "user", "--transport", "stdio", "witself", "--"}, serveArgs...)
	case transcriptcapture.RuntimeGrokBuild:
		removeArgs = []string{"mcp", "remove", "--scope", "user", "witself"}
		addArgs = append([]string{"mcp", "add", "--scope", "user", "witself", "--"}, serveArgs...)
	case transcriptcapture.RuntimeOpenClaw:
		return registerOpenClawMCP(runtimeCLI, serveArgs)
	default:
		return fmt.Errorf("unsupported runtime %q", runtime)
	}
	_, _ = runLegacyProviderCLI(runtimeCLI, 15*time.Second, removeArgs...)
	output, err := runLegacyProviderCLI(runtimeCLI, 15*time.Second, addArgs...)
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	if runtime == transcriptcapture.RuntimeGrokBuild {
		_, err := verifyGrokNativeMCPBinding(runtimeCLI, serveArgs)
		if err != nil {
			return fmt.Errorf("verify native Grok MCP registration: %w", err)
		}
	}
	return nil
}

func runtimeMCPServeArgs(runtime, witselfExecutable, account, realm, agent, location string) []string {
	serveArgs := []string{
		witselfExecutable, "mcp", "serve", "--runtime", runtime,
		"--account", account, "--realm", realm, "--agent", agent,
	}
	if location != "" {
		serveArgs = append(serveArgs, "--location", location)
	}
	return serveArgs
}

func unregisterMCP(runtime, runtimeCLI string) error {
	if runtime == transcriptcapture.RuntimeCursor {
		if requireCursorCLI(runtimeCLI) == nil {
			_, _ = runLegacyProviderCLI(runtimeCLI, 15*time.Second, "mcp", "disable", "witself")
		}
		removeErr := unregisterCursorMCP()
		if removeErr != nil {
			return removeErr
		}
		return nil
	}
	if runtime == transcriptcapture.RuntimeOpenClaw {
		return unregisterOpenClawMCP(runtimeCLI, nil)
	}
	args := []string{"mcp", "remove", "witself"}
	if runtime == transcriptcapture.RuntimeClaudeCode || runtime == transcriptcapture.RuntimeGrokBuild {
		args = []string{"mcp", "remove", "--scope", "user", "witself"}
	}
	output, err := runLegacyProviderCLI(runtimeCLI, 15*time.Second, args...)
	if err != nil {
		if mcpRegistrationAlreadyMissing(output) {
			return nil
		}
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func runLegacyProviderCLI(runtimeCLI string, timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := providerCommandContext(ctx, runtimeCLI, args...)
	cleanup, err := isolateProviderCLIWorkingDirectory(cmd, "provider")
	if err != nil {
		return nil, err
	}
	defer cleanup()
	cmd.WaitDelay = genericProviderCLIWaitDelay
	output := &antigravityValidationOutput{limit: genericProviderCLIOutputLimit}
	cmd.Stdout = output
	cmd.Stderr = output
	err = cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return []byte(output.String()), fmt.Errorf("provider CLI timed out after %s", timeout)
	}
	if err != nil {
		message := strings.TrimSpace(output.String())
		if message == "" {
			message = err.Error()
		}
		return []byte(output.String()), errors.New(message)
	}
	return []byte(output.String()), nil
}
