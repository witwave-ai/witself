// Command ws is the Witself CLI. The full command surface is specified under
// docs/; this early build supports version, gen-bootstrap-token, and auth login.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/cliout"
	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/legacyrunnercleanup"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/placement"
	"github.com/witwave-ai/witself/internal/textsafe"
	"github.com/witwave-ai/witself/internal/token"
	"github.com/witwave-ai/witself/internal/version"
)

var (
	cellNamePattern              = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	factCandidateRevisionPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func main() {
	localcell.DispatchUpdateProcessHelper(context.Background())
	args := os.Args[1:]
	if len(args) == 1 && args[0] == tuiConsoleChildArgument {
		os.Exit(runTUIConsoleChild(os.Stdin, os.Stdout))
	}
	if len(args) == 1 && args[0] == tuiConsoleBrowserArgument {
		os.Exit(runTUIConsoleBrowserChild(os.Stdin))
	}
	// Hook commands serialize the integration's exact WITSELF_HOME as an
	// argument. Apply it before any startup migration or cleanup can inspect
	// local state; transcriptHook validates the same binding again before use.
	if err := applyStartupWitselfHome(args); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		os.Exit(2)
	}
	explicitCleanup := len(args) >= 3 && args[0] == "message" && args[1] == "runner" && args[2] == "disable"
	if runtimeName, tombstone := legacyRunnerServeRuntime(args); tombstone {
		if err := retireLegacyMessageRunnerServeTombstone(runtimeName); err != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: retire active legacy message runner: %v\n", err)
		}
	} else if !explicitCleanup && !localCellInvocation(args) {
		if err := retireLegacyMessageRunnersOnStartup(); err != nil {
			fmt.Fprintf(os.Stderr, "witself: warning: retire legacy message runner: %v\n", err)
			if errors.Is(err, legacyrunnercleanup.ErrUnownedService) {
				fmt.Fprintln(os.Stderr, "witself: no unverified service definition was removed; follow the exact remediation above after checking the loaded command")
			} else {
				fmt.Fprintln(os.Stderr, "witself: run `witself message runner disable --all` (add --force only to discard preserved local state)")
			}
		}
	}
	os.Exit(run(args))
}

// Skip unrelated service cleanup even for usage errors and help.
func localCellInvocation(args []string) bool {
	if len(args) < 2 || args[0] != "local" {
		return false
	}
	switch args[1] {
	case "install", "status", "remove", "start", "register", "repair":
		return true
	}
	return len(args) >= 3 && args[1] == "checkpoint" && args[2] == "repair-journal"
}

func localCmd(args []string) int {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "install":
		return runLocalCell(localInstallCommand, args[1:])
	case "status":
		return runLocalCell(localStatusCommand, args[1:])
	case "remove":
		return runLocalCell(localRemoveCommand, args[1:])
	case "start":
		return runLocalService("start", args[1:])
	case "register":
		return runLocalService("register", args[1:])
	case "repair":
		return runLocalCell(localRepairCommand, args[1:])
	}
	return localCheckpointNamespace(args)
}

func applyStartupWitselfHome(args []string) error {
	start := -1
	if len(args) >= 2 && args[0] == "transcript" && args[1] == "hook" {
		start = 2
	} else if len(args) >= 2 && args[0] == "_managed-hooks" {
		start = 2
	}
	if start < 0 {
		return nil
	}

	value := ""
	found := false
	for index := start; index < len(args); index++ {
		argument := args[index]
		if argument == "--" {
			break
		}
		candidate := ""
		matched := false
		switch {
		case argument == "--witself-home":
			if index+1 >= len(args) {
				return errors.New("--witself-home requires a value")
			}
			index++
			candidate = args[index]
			matched = true
		case strings.HasPrefix(argument, "--witself-home="):
			candidate = strings.TrimPrefix(argument, "--witself-home=")
			matched = true
		}
		if !matched {
			continue
		}
		if found {
			return errors.New("--witself-home may be specified only once")
		}
		value, found = candidate, true
	}
	if !found {
		return nil
	}
	canonical, err := cleanCopilotAbsolutePath("hook WITSELF_HOME", value)
	if err != nil {
		return err
	}
	if canonical != value {
		return errors.New("hook WITSELF_HOME must be canonical")
	}
	if err := os.Setenv("WITSELF_HOME", canonical); err != nil {
		return fmt.Errorf("set hook WITSELF_HOME before startup: %w", err)
	}
	return nil
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stdout)
		return 0
	}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Println(version.String("witself"))
		return 0
	case "update":
		return updateCmd(args[1:])
	case "gen-bootstrap-token":
		return genBootstrapToken(args[1:])
	case "auth":
		return authCmd(args[1:])
	case "account":
		return accountCmd(args[1:])
	case "realm":
		return realmCmd(args[1:])
	case "agent":
		return agentCmd(args[1:])
	case "plan":
		return planCmd(args[1:])
	case "legal":
		return legalCmd(args[1:])
	case "export":
		return exportCmd(args[1:])
	case "billing":
		return billingCmd(args[1:])
	case "operator":
		return operatorCmd(args[1:])
	case "token":
		return tokenCmd(args[1:])
	case "self":
		return selfCmd(args[1:])
	case "usage":
		return usageCmd(args[1:])
	case "fact":
		return factCmd(args[1:])
	case "password":
		return passwordCmd(args[1:])
	case "secret":
		return secretCmd(args[1:])
	case "vault":
		return vaultCmd(args[1:])
	case "totp":
		return totpCmd(args[1:])
	case "memory":
		return memoryCmd(args[1:])
	case "avatar":
		return avatarCmd(args[1:])
	case "transcript":
		return transcriptCmd(args[1:])
	case "message":
		return messageCmd(args[1:])
	case "email":
		return emailCmd(args[1:])
	case "email-domain":
		return emailDomainCmd(args[1:])
	case "integrations":
		return integrationsCmd(args[1:])
	case "integration":
		return integrationCmd(args[1:])
	case "install":
		return installCmd(args[1:])
	case "uninstall":
		return uninstallCmd(args[1:])
	case "_managed-hooks":
		return managedHooksCmd(args[1:])
	case "mcp":
		return mcpCmd(args[1:])
	case "dashboard":
		return dashboardCmd(args[1:])
	case "tui":
		return tuiCmd(args[1:])
	case "local":
		localcell.ClearPostgresEnvironment()
		return localCmd(args[1:])
	case "help", "--help", "-h":
		usage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "witself: unknown command %q\n\n", args[0])
		usage(os.Stderr)
		return 2
	}
}

// genBootstrapToken mints an operator bootstrap token. This is the one token
// generated client-side (a pre-shared secret): it is inert until a server
// adopts it at init and binds it to the seeded operator.
func genBootstrapToken(args []string) int {
	fs := flag.NewFlagSet("gen-bootstrap-token", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cell := fs.String("cell", "", "cell name for the default output path (~/.witself/tokens/<cell>/bootstrap.token)")
	out := fs.String("out", "", "write the token to this file (0600) instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *out == "" && *cell != "" {
		p, err := defaultBootstrapTokenPath(*cell)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		*out = p
	}

	tok, err := token.New(token.KindBootstrap)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}

	if *out == "" {
		fmt.Println(tok)
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*out, []byte(tok+"\n"), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "wrote operator bootstrap token to %s\n", *out)
	return 0
}

func defaultBootstrapTokenPath(cell string) (string, error) {
	if !cellNamePattern.MatchString(cell) {
		return "", fmt.Errorf("invalid cell name %q", cell)
	}
	root := os.Getenv("WITSELF_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".witself")
	}
	return filepath.Join(root, "tokens", cell, "bootstrap.token"), nil
}

func authCmd(args []string) int {
	if len(args) == 0 || args[0] != "login" {
		fmt.Fprintln(os.Stderr, "usage: witself auth login --endpoint URL --bootstrap-token-file FILE [--out FILE]")
		return 2
	}
	return authLogin(args[1:])
}

// authLogin exchanges a bootstrap token for an operator token at a witself-server
// endpoint — the CLI's first round-trip to a backend.
func authLogin(args []string) int {
	fs := flag.NewFlagSet("auth login", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("bootstrap-token-file", "", "file containing the bootstrap token")
	out := fs.String("out", "", "write the operator token to this file (0600) instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *endpoint == "" || *tokenFile == "" {
		fmt.Fprintln(os.Stderr, "witself: --endpoint and --bootstrap-token-file are required")
		return 2
	}

	owner, err := savedTokenOwner(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if owner != "" {
		fmt.Fprintf(os.Stderr, "witself: --bootstrap-token-file belongs to --account %s. Use a separate bootstrap file outside saved accounts with witself auth login --endpoint URL --bootstrap-token-file FILE\n", owner)
		return 1
	}
	if err := checkNewTokenOutput("auth login", *out); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	bootstrap, err := readToken(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	res, err := client.BootstrapLogin(context.Background(), *endpoint, bootstrap)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}

	fmt.Fprintf(os.Stderr, "logged in as operator %s\n", res.OperatorID)
	if *out != "" {
		if err := writeNewTokenOutput(*out, res.OperatorToken); err != nil {
			return printUnwrittenToken(*out, res.OperatorToken, err)
		}
		fmt.Fprintf(os.Stderr, "wrote operator token to %s\n", *out)
		return 0
	}
	fmt.Println(res.OperatorToken)
	return 0
}

// printUnwrittenToken never strands the only copy of a fresh credential, and
// prints no second one of a token that the file holds.
func printUnwrittenToken(out, token string, err error) int {
	if errors.Is(err, local.ErrTokenNotFlushed) {
		fmt.Fprintf(os.Stderr, "witself: writing %s: %v\n", out, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "witself: writing %s: %v — printing the token once instead:\n", out, err)
	fmt.Println(token)
	return 1
}

var (
	errConnectionChanged  = errors.New("the local account changed while the command started; run it again")
	errTokenOutputChanged = errors.New("the output path changed while creating the token")
	errInstalledEndpoint  = errors.New("the account or its connection route changed after this integration was installed; install it again with --endpoint= and restart the client")
	errMCPRouteChanged    = errors.New("the account's connection route changed after this client started; restart the client")
)

// Only the ID and route determine which server owns a named credential.
func sameConnection(a, b local.Account) bool {
	return a.ID == b.ID && (a.Route == b.Route || (a.Route != nil && b.Route != nil && *a.Route == *b.Route))
}

// Check again after the token read, before directory lookup or any request.
func checkConnectionBinding(name string, before local.Account, changed error) error {
	_, after, err := local.ResolveAccount(name)
	if err != nil {
		return err
	}
	if !sameConnection(before, after) {
		return changed
	}
	return nil
}

// Keep the source names alongside the selected inputs so a refusal can name
// the environment overrides without displaying their contents.
type connectionSelection struct {
	name                   string
	requested              string
	managedFile            bool
	acct                   local.Account
	lookupErr              error
	endpoint, file, inline string
	fromEnv                []string
}

func selectConnection(accountName, endpoint, tokenFile string) connectionSelection {
	c := connectionSelection{requested: accountName, endpoint: endpoint, file: tokenFile}
	if c.requested == "" {
		c.requested = strings.TrimSpace(os.Getenv("WITSELF_ACCOUNT"))
		if c.requested != "" {
			c.fromEnv = append(c.fromEnv, "account from WITSELF_ACCOUNT")
		}
	}
	c.name, c.acct, c.lookupErr = local.ResolveAccount(c.requested)
	// Without a state directory there can be no local credential to
	// override. Allow an unattended, self-contained pair in that case only.
	if c.lookupErr != nil && endpoint == "" && tokenFile == "" {
		if _, err := local.Home(); err != nil {
			ep := strings.TrimSpace(os.Getenv("WITSELF_ENDPOINT"))
			file := strings.TrimSpace(os.Getenv("WITSELF_TOKEN_FILE"))
			if ep != "" && file != "" {
				c.endpoint, c.file = ep, file
			}
		}
	}
	return c
}

func (c *connectionSelection) environmentDefaults() {
	if c.endpoint == "" {
		if c.endpoint = strings.TrimSpace(os.Getenv("WITSELF_ENDPOINT")); c.endpoint != "" {
			c.fromEnv = append(c.fromEnv, "endpoint from WITSELF_ENDPOINT")
		}
	}
	if c.file == "" {
		if c.file = strings.TrimSpace(os.Getenv("WITSELF_TOKEN_FILE")); c.file != "" {
			c.fromEnv = append(c.fromEnv, "token file from WITSELF_TOKEN_FILE")
		} else if c.inline = strings.TrimSpace(os.Getenv("WITSELF_TOKEN")); c.inline != "" {
			c.fromEnv = append(c.fromEnv, "token from WITSELF_TOKEN")
		}
	}
}

func (c connectionSelection) sources() string {
	if len(c.fromEnv) == 0 {
		return ""
	}
	return " (" + strings.Join(c.fromEnv, ", ") + ")"
}

func (c connectionSelection) foreignEndpoint() bool {
	return c.acct.Route != nil && c.endpoint != "" && !sameEndpoint(c.acct.Route.Endpoint, c.endpoint)
}

// An explicit file in account storage selects its owner, even when the
// default account points elsewhere. Never use a caller's address as evidence
// of where a hosted account lives.
func (c *connectionSelection) checkRoute() error {
	owner, err := savedTokenOwner(c.file)
	if err != nil {
		return err
	}
	if owner != "" {
		c.managedFile = true
		if c.requested != "" && c.requested != owner {
			return fmt.Errorf("this token file belongs to --account %s. Use that account or select another file%s", owner, c.sources())
		}
		if owner != c.name {
			c.name = owner
			_, c.acct, c.lookupErr = local.ResolveAccount(owner)
			if c.lookupErr != nil {
				return c.fileError(c.lookupErr)
			}
		}
		return nil
	}
	if c.acct.Route == nil {
		return nil
	}
	if c.endpoint == "" && (c.file != "" || c.inline != "") {
		return fmt.Errorf("give --endpoint for that token%s", c.sources())
	}
	if !c.foreignEndpoint() || c.inline != "" || c.file != "" {
		return nil
	}
	return fmt.Errorf("account %s is routed to %s; drop --endpoint (or WITSELF_ENDPOINT), or give a token file for that server%s", c.name, c.acct.Route.Endpoint, c.sources())
}

func (c connectionSelection) fileError(err error) error {
	if c.managedFile {
		return fmt.Errorf("token file for --account %s%s: %w", c.name, c.sources(), err)
	}
	if len(c.fromEnv) != 0 {
		return fmt.Errorf("%w%s", err, c.sources())
	}
	return err
}

// The file itself supplies the credential, even when the owner has no
// operator token. Verify the binding again before using the directory.
func (c connectionSelection) resolveManagedFile(ctx context.Context) (string, string, error) {
	tok, err := readToken(c.file)
	if err != nil {
		return "", "", c.fileError(err)
	}
	if tok == "" {
		return "", "", c.fileError(errors.New("token file is empty"))
	}
	if err := checkConnectionBinding(c.name, c.acct, errConnectionChanged); err != nil {
		return "", "", c.fileError(err)
	}
	address, err := accountDestination(ctx, c.name, c.acct, connectionLocate)
	if err != nil {
		return "", "", c.fileError(err)
	}
	if c.endpoint != "" && !sameEndpoint(address, c.endpoint) {
		return "", "", fmt.Errorf("this token file belongs to --account %s at %s. Drop the address with --endpoint= or use an independent file for that server%s", c.name, address, c.sources())
	}
	return address, tok, nil
}

// Operator commands never override an account's credentials from the environment.
func connect(ctx context.Context, accountName, endpoint, tokenFile string) (string, string, error) {
	c := selectConnection(accountName, endpoint, tokenFile)
	return c.resolve(ctx, false)
}

func (c connectionSelection) resolve(ctx context.Context, domain bool) (string, string, error) {
	if err := c.checkRoute(); err != nil {
		return "", "", err
	}
	return c.resolveChecked(ctx, domain)
}

// The caller has run checkRoute, which may have selected a saved file's owner.
func (c connectionSelection) resolveChecked(ctx context.Context, domain bool) (string, string, error) {
	if c.managedFile {
		return c.resolveManagedFile(ctx)
	}
	tok := c.inline
	if c.file != "" {
		if !domain && c.endpoint == "" {
			return "", "", fmt.Errorf("--token-file needs --endpoint (or drop both to use a local account name)")
		}
		var err error
		tok, err = readToken(c.file)
		if err != nil {
			return "", "", c.fileError(err)
		}
		if tok == "" {
			return "", "", c.fileError(errors.New("token file is empty"))
		}
	}
	if tok != "" && c.endpoint != "" {
		return c.endpoint, tok, nil
	}
	if c.lookupErr != nil {
		if tok != "" {
			return "", "", fmt.Errorf("an agent token without --endpoint needs a local account for routing: %w", c.lookupErr)
		}
		return "", "", c.lookupErr
	}
	_, binding, operator, err := local.Resolve(c.name)
	if err != nil {
		return "", "", err
	}
	if !sameConnection(binding, c.acct) {
		return "", "", errConnectionChanged
	}
	if err := checkConnectionBinding(c.name, c.acct, errConnectionChanged); err != nil {
		return "", "", err
	}
	if tok == "" {
		tok = operator
	}
	if c.endpoint != "" {
		return c.endpoint, tok, nil
	}
	address, err := accountDestination(ctx, c.name, c.acct, connectionLocate)
	if err != nil {
		return "", "", err
	}
	return address, tok, nil
}

var errLocalRoute = errors.New("this command is not available on a local connection route")

// resolveHostedOperator refuses a local route before opening the operator token.
// It reads the binding once more after the token: if a route was set meanwhile,
// the token may already belong to the local server. Only the route tells the two
// apart, so it is set before that server's token is stored and cleared after that
// token is moved away.
func resolveHostedOperator(accountName string) (name string, acct local.Account, token string, err error) {
	name, metadata, err := local.ResolveAccount(accountName)
	if err != nil {
		return "", local.Account{}, "", err
	}
	if metadata.Route != nil {
		return "", local.Account{}, "", errLocalRoute
	}
	_, _, token, err = local.Resolve(name)
	if err != nil {
		return "", local.Account{}, "", err
	}
	_, acct, err = local.ResolveAccount(name)
	if err != nil {
		return "", local.Account{}, "", err
	}
	if acct.Route != nil || acct.ID != metadata.ID {
		return "", local.Account{}, "", errLocalRoute
	}
	return name, acct, token, nil
}

type accountLocator func(context.Context, string, string) (string, string, error)

// Ordinary connection resolution shares a directory seam. Console trust has
// its own resolver and must still establish directory authority independently.
var connectionLocate accountLocator = client.LookupAccount

// Only a local route or the directory can confirm the destination of an
// account credential. Neither lookup needs the credential itself.
func accountDestination(ctx context.Context, name string, acct local.Account, locate accountLocator) (string, error) {
	if acct.Route != nil {
		return acct.Route.Endpoint, nil
	}
	_, address, err := locate(ctx, defaultControlPlane, acct.ID)
	if err != nil {
		return "", fmt.Errorf("locate account %q (%s): %w. The directory is needed to confirm where this token belongs. Check the connection and run again, or use --endpoint URL --token-file FILE with an independent file outside saved-account storage", name, acct.ID, err)
	}
	if err := checkConnectionBinding(name, acct, errConnectionChanged); err != nil {
		return "", err
	}
	return address, nil
}

type agentConnection struct {
	Endpoint    string
	Token       string
	AccountID   string
	AccountName string
	RealmName   string
	AgentName   string
}

// connectAgent resolves a local agent selector to a realm-scoped token file.
// The selector chooses local credential material only; the server derives the
// authenticated identity from that token and selfShow verifies the result.
func connectAgent(ctx context.Context, accountName, realmName, agentName, endpoint, tokenFile string) (agentConnection, error) {
	c := selectConnection(accountName, endpoint, tokenFile)
	if err := c.checkRoute(); err != nil {
		return agentConnection{}, err
	}
	if c.managedFile {
		ep, tok, err := c.resolveManagedFile(ctx)
		if err != nil {
			return agentConnection{}, err
		}
		realmName, agentName = agentSelectors(realmName, agentName)
		return agentConnection{
			Endpoint: ep, Token: tok, AccountName: c.name, AccountID: c.acct.ID,
			RealmName: realmName, AgentName: agentName,
		}, nil
	}
	conn, err := connectAgentWithLocator(ctx, accountName, realmName, agentName, c.endpoint, c.file, connectionLocate)
	if err == nil && c.file == "" && endpoint != "" {
		err = checkConnectionBinding(conn.AccountName, c.acct, errConnectionChanged)
	}
	if err != nil {
		return agentConnection{}, err
	}
	return conn, nil
}

func connectAgentWithLocator(ctx context.Context, accountName, realmName, agentName, endpoint, tokenFile string, locate accountLocator) (agentConnection, error) {
	return connectAgentWithRoute(ctx, accountName, realmName, agentName, endpoint, tokenFile, locate, nil)
}

func agentSelectors(realmName, agentName string) (string, string) {
	realmName = strings.TrimSpace(realmName)
	if realmName == "" {
		realmName = strings.TrimSpace(os.Getenv("WITSELF_REALM"))
	}
	if realmName == "" {
		realmName = "default"
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = strings.TrimSpace(os.Getenv("WITSELF_AGENT"))
	}
	return realmName, agentName
}

func connectAgentWithRoute(ctx context.Context, accountName, realmName, agentName, endpoint, tokenFile string, locate accountLocator, snapshot *local.Account) (agentConnection, error) {
	realmName, agentName = agentSelectors(realmName, agentName)

	if tokenFile != "" {
		if endpoint == "" {
			return agentConnection{}, fmt.Errorf("--token-file needs --endpoint (or use --account/--agent to resolve managed credentials)")
		}
		tok, err := readToken(tokenFile)
		if err != nil {
			return agentConnection{}, err
		}
		return agentConnection{Endpoint: endpoint, Token: tok, RealmName: realmName, AgentName: agentName}, nil
	}
	// The account comes first: without one no agent can be named, and its
	// error is the one that tells a newcomer how to sign up.
	name, acct, err := local.ResolveAccount(accountName)
	if err != nil {
		return agentConnection{}, err
	}
	if agentName == "" {
		return agentConnection{}, fmt.Errorf("--agent is required when --token-file is not supplied")
	}
	changed := errConnectionChanged
	if snapshot != nil {
		if !sameConnection(*snapshot, acct) {
			return agentConnection{}, errMCPRouteChanged
		}
		changed = errMCPRouteChanged
	}
	tok, _, err := local.ReadAgentToken(name, realmName, agentName)
	if err != nil {
		return agentConnection{}, err
	}
	if err := checkConnectionBinding(name, acct, changed); err != nil {
		return agentConnection{}, err
	}
	if endpoint == "" {
		endpoint, err = accountDestination(ctx, name, acct, locate)
		if err != nil {
			return agentConnection{}, err
		}
	}
	return agentConnection{
		Endpoint: endpoint, Token: tok, AccountID: acct.ID, AccountName: name,
		RealmName: realmName, AgentName: agentName,
	}, nil
}

// accountFlag registers the shared --account flag on a cell command.
func accountFlag(fs *flag.FlagSet) *string {
	return fs.String("account", "", `local account name (default: WITSELF_ACCOUNT or "default")`)
}

// jsonFlag registers the shared --json flag on read commands: self-describing
// output for agents and scripts, instead of positional TSV columns.
func jsonFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("json", false, "print JSON instead of columns")
}

// printJSON writes one compact JSON document to stdout.
func printJSON(v any) int {
	if err := json.NewEncoder(os.Stdout).Encode(v); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	return 0
}

// tableWriter picks where tabular rows go. On a terminal the columns are
// elastically aligned — kubectl's approach (text/tabwriter with its
// minwidth/tabwidth/padding tuning) — and the header joins the table. In a
// pipe, rows stay pure TSV on stdout with the header on stderr, so `cut -f`
// keeps working. Call flush after the last row.
func tableWriter(header string) (w io.Writer, flush func()) {
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		tw := tabwriter.NewWriter(os.Stdout, 6, 4, 3, ' ', 0)
		_, _ = fmt.Fprintln(tw, header)
		return tw, func() { _ = tw.Flush() }
	}
	fmt.Fprintln(os.Stderr, header)
	return os.Stdout, func() {}
}

func flagWasPassed(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func parseCSVList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

type csvListFlag []string

func (v *csvListFlag) String() string { return strings.Join(*v, ",") }

func (v *csvListFlag) Set(raw string) error {
	*v = append(*v, parseCSVList(raw)...)
	return nil
}

func printPlacementPolicy(policy placement.Policy) {
	w, flush := tableWriter("field\tvalues")
	_, _ = fmt.Fprintf(w, "preferred clouds\t%s\n", joinPolicyList(policy.PreferredClouds))
	_, _ = fmt.Fprintf(w, "preferred regions\t%s\n", joinPolicyList(policy.PreferredRegions))
	_, _ = fmt.Fprintf(w, "preferred channels\t%s\n", joinPolicyList(policy.PreferredChannels))
	_, _ = fmt.Fprintf(w, "only clouds\t%s\n", joinPolicyList(policy.AllowedClouds))
	_, _ = fmt.Fprintf(w, "only regions\t%s\n", joinPolicyList(policy.AllowedRegions))
	_, _ = fmt.Fprintf(w, "only channels\t%s\n", joinPolicyList(policy.AllowedChannels))
	_, _ = fmt.Fprintf(w, "rebalance on\t%s\n", joinPolicyListOr(policy.RebalanceOn, "(none)"))
	flush()
}

func joinPolicyList(values []string) string {
	return joinPolicyListOr(values, "(any)")
}

func joinPolicyListOr(values []string, empty string) string {
	if len(values) == 0 {
		return empty
	}
	return strings.Join(values, ",")
}

func realmCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself realm create|list|delete|email-alias [--account NAME]")
		return 2
	}
	switch args[0] {
	case "create":
		return realmCreate(args[1:])
	case "list":
		return realmList(args[1:])
	case "delete":
		return realmDelete(args[1:])
	case "email-alias":
		return realmEmailAliasCmd(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself realm: unknown subcommand %q\n", args[0])
		return 2
	}
}

func realmCreate(args []string) int {
	fs := flag.NewFlagSet("realm create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	name := fs.Arg(0)
	if name == "" {
		fmt.Fprintln(os.Stderr, "usage: witself realm create [--account NAME] NAME")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	r, err := client.CreateRealm(ctx, ep, tok, name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Printf("%s\t%s\n", r.ID, r.Name)
	return 0
}

func realmDelete(args []string) int {
	fs := flag.NewFlagSet("realm delete", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	controlPlane := fs.String("control-plane", defaultControlPlane, "managed control-plane URL")
	yes := fs.Bool("yes", false, "confirm realm deletion")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	realmID := fs.Arg(0)
	if realmID == "" {
		fmt.Fprintln(os.Stderr, "usage: witself realm delete [--account NAME] --yes REALM")
		return 2
	}
	if !*yes {
		fmt.Fprintln(os.Stderr, "witself: refusing to delete realm without --yes")
		return 2
	}
	ctx := context.Background()
	// The normal named-account path is managed: the control plane must publish
	// a permanent canonical-route tombstone before the cell may soft-delete the
	// realm. Explicit endpoint/token material remains the portable self-hosted
	// direct-delete path.
	if *endpoint == "" && *tokenFile == "" {
		_, acct, tok, err := resolveHostedOperator(*account)
		if errors.Is(err, errLocalRoute) {
			err = errors.New("this account has a local connection route: add --endpoint with the route's address to delete the realm there")
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		result, err := client.CloseManagedRealm(
			ctx,
			*controlPlane,
			tok,
			acct.ID,
			realmID,
			"realm-delete:"+realmID,
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if result.Complete {
			fmt.Fprintf(os.Stderr, "deleted realm %s\n", realmID)
		} else {
			fmt.Fprintf(
				os.Stderr,
				"realm %s close accepted (%s); the control plane will continue it. If the realm turns out not to be empty it stays: check \"witself realm list\".\n",
				realmID,
				result.Phase,
			)
		}
		return 0
	}
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := client.DeleteRealm(ctx, ep, tok, realmID); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "deleted realm %s\n", realmID)
	return 0
}

func realmList(args []string) int {
	fs := flag.NewFlagSet("realm list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	realms, err := client.ListRealms(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if realms == nil {
		realms = []client.Realm{}
	}
	if *jsonOut {
		return printJSON(map[string]any{"realms": realms})
	}
	w, flush := tableWriter("id\tname")
	for _, r := range realms {
		_, _ = fmt.Fprintf(w, "%s\t%s\n", r.ID, r.Name)
	}
	flush()
	return 0
}

func agentCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself agent create|list|peers|delete [--account NAME] [--realm REALM]")
		return 2
	}
	switch args[0] {
	case "create":
		return agentCreate(args[1:])
	case "list":
		return agentList(args[1:])
	case "peers":
		return agentPeers(args[1:])
	case "delete":
		return agentDelete(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself agent: unknown subcommand %q\n", args[0])
		return 2
	}
}

func agentCreate(args []string) int {
	fs := flag.NewFlagSet("agent create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	realm := fs.String("realm", "", "realm id the agent belongs to")
	emailAgentSegment := fs.String(
		"email-agent-segment", "",
		"explicit lowercase email agent segment when the display name cannot be derived safely",
	)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	name := fs.Arg(0)
	if *realm == "" || name == "" {
		fmt.Fprintln(os.Stderr, "usage: witself agent create [--account NAME] --realm REALM [--email-agent-segment SEGMENT] NAME")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	var a *client.Agent
	if flagWasPassed(fs, "email-agent-segment") {
		a, err = client.CreateAgentWithEmailSegment(
			ctx, ep, tok, *realm, name, *emailAgentSegment,
		)
	} else {
		a, err = client.CreateAgent(ctx, ep, tok, *realm, name)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Printf("%s\t%s\n", a.ID, a.Name)
	return 0
}

func agentList(args []string) int {
	fs := flag.NewFlagSet("agent list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	realm := fs.String("realm", "", "realm id")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *realm == "" {
		fmt.Fprintln(os.Stderr, "usage: witself agent list [--account NAME] --realm REALM")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	agents, err := client.ListAgents(ctx, ep, tok, *realm)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if agents == nil {
		agents = []client.Agent{}
	}
	if *jsonOut {
		return printJSON(map[string]any{"agents": agents})
	}
	w, flush := tableWriter("id\tname")
	for _, a := range agents {
		_, _ = fmt.Fprintf(w, "%s\t%s\n", a.ID, a.Name)
	}
	flush()
	return 0
}

func agentDelete(args []string) int {
	fs := flag.NewFlagSet("agent delete", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	realm := fs.String("realm", "", "realm id")
	yes := fs.Bool("yes", false, "confirm agent deletion and token revocation")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	agentID := fs.Arg(0)
	if *realm == "" || agentID == "" {
		fmt.Fprintln(os.Stderr, "usage: witself agent delete [--account NAME] --realm REALM --yes AGENT")
		return 2
	}
	if !*yes {
		fmt.Fprintln(os.Stderr, "witself: refusing to delete agent without --yes")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := client.DeleteAgent(ctx, ep, tok, *realm, agentID); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "deleted agent %s\n", agentID)
	return 0
}

func operatorCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself operator list|create|delete [--account NAME]")
		return 2
	}
	switch args[0] {
	case "list":
		return operatorList(args[1:])
	case "create":
		return operatorCreate(args[1:])
	case "delete":
		return operatorDelete(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself operator: unknown subcommand %q\n", args[0])
		return 2
	}
}

func operatorList(args []string) int {
	fs := flag.NewFlagSet("operator list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	operators, err := client.ListOperators(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if operators == nil {
		operators = []client.Operator{}
	}
	if *jsonOut {
		for i := range operators {
			if operators[i].Tokens == nil {
				operators[i].Tokens = []client.OperatorToken{}
			}
		}
		return printJSON(map[string]any{"operators": operators})
	}
	w, flush := tableWriter("id\tname\trole\troot\tcreated\tupdated\ttokens")
	for _, op := range operators {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%s\t%s\t%s\n",
			op.ID,
			tabSafe(op.DisplayName),
			op.Role,
			op.IsRoot,
			formatTime(op.CreatedAt),
			formatTime(op.UpdatedAt),
			operatorTokenSummary(op.Tokens),
		)
	}
	flush()
	return 0
}

func operatorCreate(args []string) int {
	fs := flag.NewFlagSet("operator create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	name := fs.String("name", "", "operator display name")
	tokenName := fs.String("token-name", "", "initial operator token display name")
	ttl := fs.String("ttl", "", "initial operator token lifetime, such as 24h or 30m")
	out := fs.String("out", "", "write the new operator token to this file (0600) instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *name == "" {
		fmt.Fprintln(os.Stderr, "usage: witself operator create [--account NAME] --name NAME [--token-name NAME] [--ttl DURATION] [--out FILE]")
		return 2
	}
	if err := checkNewTokenOutput("operator create", *out); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	res, err := client.CreateOperator(ctx, ep, tok, *name, *tokenName, *ttl)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	tokenID := "-"
	if len(res.Operator.Tokens) > 0 {
		tokenID = res.Operator.Tokens[0].ID
	}
	fmt.Fprintf(os.Stderr, "created operator %s (%s), token %s\n", res.Operator.ID, res.Operator.DisplayName, tokenID)
	if *out != "" {
		if err := writeNewTokenOutput(*out, res.OperatorToken); err != nil {
			return printUnwrittenToken(*out, res.OperatorToken, err)
		}
		fmt.Fprintf(os.Stderr, "wrote operator token to %s\n", *out)
		return 0
	}
	fmt.Println(res.OperatorToken)
	return 0
}

func operatorDelete(args []string) int {
	fs := flag.NewFlagSet("operator delete", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	yes := fs.Bool("yes", false, "confirm operator deletion and token revocation")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	operatorID := fs.Arg(0)
	if operatorID == "" {
		fmt.Fprintln(os.Stderr, "usage: witself operator delete [--account NAME] --yes OPERATOR")
		return 2
	}
	if !*yes {
		fmt.Fprintln(os.Stderr, "witself: refusing to delete operator without --yes")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := client.DeleteOperator(ctx, ep, tok, operatorID); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "deleted operator %s\n", operatorID)
	return 0
}

func tokenCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself token create|revoke [--account NAME]")
		return 2
	}
	switch args[0] {
	case "create":
		return tokenCreate(args[1:])
	case "revoke":
		return tokenRevoke(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself token: unknown subcommand %q\n", args[0])
		return 2
	}
}

func tokenOutputError(command, owner string) error {
	return fmt.Errorf("--out belongs to --account %s. Rerun witself %s with --out FILE outside saved accounts", owner, command)
}

func tokenOutputRefused(err error) error {
	return fmt.Errorf("--out cannot be written, so nothing was created in this run: %w", err)
}

// Reject cross-account output before reading the credential or consulting
// the directory. Keep the effective selection for both resolution and saving.
func (c *connectionSelection) checkTokenCreate(out string) (string, error) {
	var owner string
	if out != "-" {
		var err error
		owner, err = tokenOutputOwner(out)
		if err != nil {
			return "", tokenOutputRefused(err)
		}
	}
	routeErr := c.checkRoute()
	if owner != "" && (owner != c.name || c.lookupErr != nil || c.foreignEndpoint()) {
		return "", tokenOutputError("token create", owner)
	}
	if c.foreignEndpoint() && !c.managedFile && (c.file == "" || out == "") {
		return "", fmt.Errorf("this account is routed to %s; to create a token on another server, use --token-file and --out%s", c.acct.Route.Endpoint, c.sources())
	}
	return owner, routeErr
}

// A link or an account binding can change while the issuer answers.
// Fail through the same one-time stdout fallback as other write errors.
func (c connectionSelection) checkTokenWrite(out, owner string) error {
	if out != "" {
		current, err := tokenOutputOwner(out)
		if err != nil {
			return err
		}
		if current != owner {
			return errTokenOutputChanged
		}
		if owner == "" {
			return nil
		}
	}
	return checkConnectionBinding(c.name, c.acct, errConnectionChanged)
}

func reportSkippedTokenSave(account, reason string) {
	fmt.Fprintf(os.Stderr, "witself: token was not saved in --account %s because %s. Use --out FILE outside saved accounts to keep it.\n", account, reason)
}

func tokenCreate(args []string) int {
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	agent := fs.String("agent", "", "agent id to mint a token for")
	operator := fs.Bool("operator", false, "mint another token for the authenticated operator")
	profile := fs.String("profile", "full", "agent token profile: full, curator-preview, or curator-apply")
	name := fs.String("name", "", "display name for an operator or curator token")
	ttl := fs.String("ttl", "", "operator or curator token lifetime, such as 24h or 30m")
	out := fs.String("out", "", "write the new token to this file (0600) instead of stdout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if (*agent == "" && !*operator) || (*agent != "" && *operator) {
		fmt.Fprintln(os.Stderr, "usage: witself token create [--account NAME] (--agent AGENT [--profile full|curator-preview|curator-apply] | --operator) [--name NAME] [--ttl DURATION] [--out FILE]")
		return 2
	}
	*profile = strings.TrimSpace(*profile)
	if *operator && *profile != "full" {
		fmt.Fprintln(os.Stderr, "witself: --profile is supported only with --agent")
		return 2
	}
	curator := *profile == "curator-preview" || *profile == "curator-apply"
	if *agent != "" && *profile != "full" && !curator {
		fmt.Fprintln(os.Stderr, "witself: --profile must be full, curator-preview, or curator-apply")
		return 2
	}
	if *agent != "" && curator && (strings.TrimSpace(*name) == "" || strings.TrimSpace(*ttl) == "") {
		fmt.Fprintln(os.Stderr, "witself: curator tokens require --name and --ttl")
		return 2
	}
	if *agent != "" && !curator && *ttl != "" {
		fmt.Fprintln(os.Stderr, "witself: --ttl requires a curator profile when used with --agent")
		return 2
	}
	if *agent != "" && !curator && *name != "" {
		fmt.Fprintln(os.Stderr, "witself: --name requires a curator profile when used with --agent")
		return 2
	}
	ctx := context.Background()
	c := selectConnection(*account, *endpoint, *tokenFile)
	outputOwner, err := c.checkTokenCreate(*out)
	// The write makes a missing folder itself.
	if _, dirErr := os.Stat(filepath.Dir(*out)); err == nil && *out != "-" && !errors.Is(dirErr, os.ErrNotExist) {
		err = tryTokenOutput(*out)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	// For a saved input and output, resolve the file at its own server.
	// Compare the supplied address below so a mismatch names --out.
	if c.managedFile && outputOwner != "" {
		c.endpoint = ""
	}
	ep, op, err := c.resolveChecked(ctx, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	manage := c.file == "" && c.inline == "" && *out == "" && !curator && (!*operator || *name != "")
	var skipReason string
	if *endpoint != "" && c.acct.Route == nil && (manage || outputOwner != "") {
		// A saved input already used the directory. For other inputs ep
		// came from --endpoint and cannot establish where a token belongs.
		address := ep
		if manage {
			// The explicit issuer works independently of the directory. Only
			// the automatic save needs confirmation of its hosted address.
			_, address, err = connectionLocate(ctx, defaultControlPlane, c.acct.ID)
			if err != nil {
				skipReason = "the directory lookup failed and Witself could not confirm --endpoint"
			}
			if err := checkConnectionBinding(c.name, c.acct, errConnectionChanged); err != nil {
				fmt.Fprintf(os.Stderr, "witself: %v\n", err)
				return 1
			}
		} else if !c.managedFile {
			address, err = accountDestination(ctx, c.name, c.acct, connectionLocate)
			if err != nil {
				fmt.Fprintf(os.Stderr, "witself: %v\n", err)
				return 1
			}
		}
		if skipReason == "" && !sameEndpoint(*endpoint, address) {
			if outputOwner != "" {
				fmt.Fprintf(os.Stderr, "witself: %v\n", tokenOutputError("token create", outputOwner))
				return 1
			}
			skipReason = "--endpoint is not that account's server"
		}
		manage = manage && skipReason == ""
	}
	if *operator {
		dest := *out
		if manage {
			dest = managedOperatorTokenPath(c.name, *name)
			if dest == "" {
				fmt.Fprintf(os.Stderr, "witself: invalid token name %q for a file (use --out, or letters/digits/hyphens)\n", *name)
				return 2
			}
			if _, err := os.Stat(dest); err == nil {
				fmt.Fprintf(os.Stderr, "witself: %s already exists — revoke and remove it first, or pass --out\n", dest)
				return 1
			}
		}
		res, err := client.CreateOperatorToken(ctx, ep, op, *name, *ttl)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if res.TokenID != "" {
			fmt.Fprintf(os.Stderr, "created operator token %s\n", res.TokenID)
		}
		if skipReason != "" {
			reportSkippedTokenSave(c.name, skipReason)
		}
		if dest != "" && dest != "-" {
			werr := c.checkTokenWrite(*out, outputOwner)
			if werr == nil {
				werr = os.MkdirAll(filepath.Dir(dest), 0o700)
			}
			if werr == nil {
				werr = writeTokenOutput(dest, res.OperatorToken)
			}
			if werr != nil {
				return printUnwrittenToken(dest, res.OperatorToken, werr)
			}
			fmt.Fprintf(os.Stderr, "wrote operator token for %s to %s\n", res.OperatorID, dest)
			if manage {
				fmt.Fprintf(os.Stderr, "revoke it later by name: witself token revoke --account %s --operator --name %s --yes\n", c.name, *name)
			}
			return 0
		}
		fmt.Println(res.OperatorToken)
		return 0
	}

	var agentTok, tokenID, agentName string
	if curator {
		result, createErr := client.CreateCuratorToken(ctx, ep, op, *agent, *profile, *name, *ttl)
		if createErr != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", createErr)
			return 1
		}
		agentTok, tokenID, agentName = result.AgentToken, result.TokenID, result.AgentName
		fmt.Fprintf(os.Stderr, "created %s token %s for %s; expires %s\n",
			result.AccessProfile, result.TokenID, result.AgentID, result.ExpiresAt.Format(time.RFC3339))
	} else {
		var createErr error
		agentTok, tokenID, agentName, createErr = client.CreateAgentToken(ctx, ep, op, *agent)
		if createErr != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", createErr)
			return 1
		}
	}
	if tokenID != "" && !curator {
		fmt.Fprintf(os.Stderr, "created agent token %s\n", tokenID)
	}
	if skipReason != "" {
		reportSkippedTokenSave(c.name, skipReason)
	}
	dest := *out
	if manage {
		var pathErr error
		dest, pathErr = managedAgentTokenDestination(
			ctx, ep, agentTok, c.name, c.acct.ID, *agent,
		)
		if pathErr == nil {
			// The name may belong to another server by now.
			pathErr = checkConnectionBinding(c.name, c.acct, errConnectionChanged)
		}
		if pathErr != nil {
			// The server returns this credential only once. A failed identity
			// lookup must not consume the only copy without giving it back.
			fmt.Fprintf(os.Stderr, "witself: determining managed path for the new agent token: %v — printing the token once instead:\n", pathErr)
			fmt.Println(agentTok)
			return 1
		}
	}
	if dest != "" && dest != "-" {
		var werr error
		if *out != "" {
			werr = c.checkTokenWrite(*out, outputOwner)
		}
		if werr == nil {
			werr = os.MkdirAll(filepath.Dir(dest), 0o700)
		}
		if werr == nil {
			if _, err := os.Stat(dest); err == nil && *out == "" {
				werr = fmt.Errorf("%s already exists", dest)
			} else {
				werr = writeTokenOutput(dest, agentTok)
			}
		}
		if werr != nil {
			return printUnwrittenToken(dest, agentTok, werr)
		}
		fmt.Fprintf(os.Stderr, "wrote agent token for %s to %s\n", agentName, dest)
		return 0
	}
	fmt.Println(agentTok)
	return 0
}

// managedAgentTokenDestination resolves the canonical realm-scoped home for a
// freshly minted full agent token. The token-derived self identity is the
// authoritative source: it cannot accidentally select a same-named agent in a
// different realm.
func managedAgentTokenDestination(
	ctx context.Context,
	endpoint, agentToken, accountName, accountID, requestedAgentID string,
) (string, error) {
	digest, err := client.GetSelf(ctx, endpoint, agentToken, client.SelfOptions{})
	if err != nil {
		return "", fmt.Errorf("authenticate new token: %w", err)
	}
	identity := digest.Identity
	if strings.TrimSpace(identity.AccountID) == "" {
		return "", errors.New("new token identity did not include an account id")
	}
	if accountID != "" && identity.AccountID != accountID {
		return "", fmt.Errorf("new token belongs to account %s, not local account %s (%s)", identity.AccountID, accountName, accountID)
	}
	if strings.TrimSpace(identity.AgentID) == "" {
		return "", errors.New("new token identity did not include an agent id")
	}
	if identity.AgentID != requestedAgentID {
		return "", fmt.Errorf("new token belongs to agent %s, not requested agent %s", identity.AgentID, requestedAgentID)
	}
	if strings.TrimSpace(identity.RealmID) == "" {
		return "", errors.New("new token identity did not include a realm id")
	}
	if strings.TrimSpace(identity.RealmName) == "" {
		return "", errors.New("new token identity did not include a realm name")
	}
	if strings.TrimSpace(identity.AgentName) == "" {
		return "", errors.New("new token identity did not include an agent name")
	}
	path, err := local.AgentTokenPath(accountName, identity.RealmName, identity.AgentName)
	if err != nil {
		return "", fmt.Errorf("new token identity has unusable local selectors: %w", err)
	}
	return path, nil
}

func tokenRevoke(args []string) int {
	fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	tokenID := fs.String("token", "", "token id to revoke")
	operator := fs.Bool("operator", false, "select one of your own tokens by --name instead of --token")
	name := fs.String("name", "", "display name of your token to revoke (with --operator)")
	yes := fs.Bool("yes", false, "confirm token revocation")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	byName := *operator && *name != ""
	if (*tokenID == "") == !byName { // exactly one selector
		fmt.Fprintln(os.Stderr, "usage: witself token revoke [--account NAME] (--token TOKEN_ID | --operator --name NAME) --yes")
		return 2
	}
	if !*yes {
		fmt.Fprintln(os.Stderr, "witself: refusing to revoke token without --yes")
		return 2
	}
	ctx := context.Background()
	managedAccount := ""
	if *tokenFile == "" {
		if n, _, _, err := local.Resolve(*account); err == nil {
			managedAccount = n
		}
	}
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	target := *tokenID
	if byName {
		// Resolve the display name among the CALLER's own live tokens only —
		// names aren't unique, and revoking someone else's token by name
		// would be a surprise.
		opID, _, err := client.Whoami(ctx, ep, tok)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		ops, err := client.ListOperators(ctx, ep, tok)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		var matches []string
		for _, op := range ops {
			if op.ID != opID {
				continue
			}
			for _, t := range op.Tokens {
				if t.DisplayName == *name {
					matches = append(matches, t.ID)
				}
			}
		}
		switch len(matches) {
		case 0:
			fmt.Fprintf(os.Stderr, "witself: no live token named %q on your operator\n", *name)
			return 1
		case 1:
			target = matches[0]
		default:
			fmt.Fprintf(os.Stderr, "witself: %d live tokens named %q — disambiguate with --token (%s)\n", len(matches), *name, strings.Join(matches, ", "))
			return 1
		}
	}
	if err := client.RevokeToken(ctx, ep, tok, target); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "revoked token %s\n", target)
	if byName && managedAccount != "" {
		if p := managedOperatorTokenPath(managedAccount, *name); p != "" {
			if err := os.Remove(p); err == nil {
				fmt.Fprintf(os.Stderr, "removed %s\n", p)
			}
		}
	}
	return 0
}

// managedOperatorTokenPath is the home for a named resident operator token:
// accounts/<account>/operators/<token-name>.token. Empty when the name can't
// be a safe filename.
func managedOperatorTokenPath(accountName, tokenName string) string {
	if !cellNamePattern.MatchString(tokenName) {
		return ""
	}
	tp, err := local.TokenPath(accountName)
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(tp), "operators", tokenName+".token")
}

func readToken(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// connectDomain permits an operator or agent token. An independent token can
// use the hosted directory, but never acquires a local route implicitly.
func connectDomain(ctx context.Context, accountName, endpoint, tokenFile string) (string, string, error) {
	c := selectConnection(accountName, endpoint, tokenFile)
	c.environmentDefaults()
	return c.resolve(ctx, true)
}

func operatorTokenSummary(tokens []client.OperatorToken) string {
	if len(tokens) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		label := tok.ID
		if tok.DisplayName != "" {
			label += ":" + tabSafe(tok.DisplayName)
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ",")
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

// tabSafe renders one terminal-safe table line: line separators become spaces,
// while terminal and bidirectional display controls are removed.
func tabSafe(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\r', '\u2028', '\u2029':
			return ' '
		}
		if r < 0x20 || (r >= 0x7F && r <= 0x9F) || textsafe.IsBidiControl(r) {
			return -1
		}
		return r
	}, s)
}

// safeText strips C0 control characters, DEL, and the C1 range
// (U+0080–U+009F) from operator- or admin-supplied strings before we
// print them, so a malicious ticket body or subject can't smuggle
// ANSI/OSC escapes into a reader's terminal (screen clear, window-title
// spoof, cursor jumps). C1 matters: U+009B is a single-rune CSI that
// C1-honoring terminals execute exactly like ESC-[. Keeps \t and \n so
// plain multi-line text and tab-indented content survive; use tabSafe
// on top for single-line contexts.
func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if r < 0x20 || (r >= 0x7F && r <= 0x9F) {
			return -1
		}
		return r
	}, s)
}

// defaultControlPlane is the Witself Cloud front door: the one address a Cloud
// user ever needs. Self-hosted deployments never contact it.
const defaultControlPlane = "https://self.witwave.ai"

// accountCmd handles `witself account ...`.
func accountCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself account create|adopt|list|status|placement|route|resend-verification|change-email|change-display-name|recover|close|events|support|forget ...")
		return 2
	}
	switch args[0] {
	case "create":
		return accountCreate(args[1:])
	case "adopt":
		return accountAdopt(args[1:])
	case "list":
		return accountList(args[1:])
	case "status":
		return accountStatus(args[1:])
	case "placement":
		return accountPlacementCmd(args[1:])
	case "route":
		return accountRouteCmd(args[1:])
	case "resend-verification":
		return accountResendVerification(args[1:])
	case "change-email":
		return accountChangeEmail(args[1:])
	case "change-display-name":
		return accountChangeDisplayName(args[1:])
	case "suspend":
		return accountSuspend(args[1:])
	case "resume":
		return accountResume(args[1:])
	case "recover":
		return accountRecover(args[1:])
	case "close":
		return accountClose(args[1:])
	case "events":
		return accountEvents(args[1:])
	case "support":
		return accountSupportCmd(args[1:])
	case "forget":
		return accountForget(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself account: unknown subcommand %q\n", args[0])
		return 2
	}
}

func accountPlacementCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself account placement show|set|reset [--account NAME]")
		return 2
	}
	switch args[0] {
	case "show":
		return accountPlacementShow(args[1:])
	case "set":
		return accountPlacementSet(args[1:])
	case "reset":
		return accountPlacementReset(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself account placement: unknown subcommand %q\n", args[0])
		return 2
	}
}

func accountPlacementShow(args []string) int {
	fs := flag.NewFlagSet("account placement show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	policy, err := client.GetPlacementPolicy(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"placement_policy": policy})
	}
	printPlacementPolicy(policy)
	return 0
}

func accountPlacementSet(args []string) int {
	fs := flag.NewFlagSet("account placement set", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	preferClouds := fs.String("prefer-clouds", "", "ranked cloud preference list (aws,gcp,azure,civo); empty clears it")
	preferRegions := fs.String("prefer-regions", "", "ranked canonical region list (for example usw2,use1); empty clears it")
	preferChannels := fs.String("prefer-channels", "", "ranked channel list (stable,edge,experimental); empty clears it")
	onlyClouds := fs.String("only-clouds", "", "hard cloud pin list; empty allows every cloud")
	onlyRegions := fs.String("only-regions", "", "hard canonical region pin list; empty allows every region")
	onlyChannels := fs.String("only-channels", "", "hard channel pin list; empty allows every channel")
	rebalanceOn := fs.String("rebalance-on", "", "movement triggers (cloud,region,channel); empty disables live rebalance")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself account placement set [--account NAME] [--prefer-clouds CSV] [--prefer-regions CSV] [--prefer-channels CSV] [--only-clouds CSV] [--only-regions CSV] [--only-channels CSV] [--rebalance-on CSV]")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	policy, err := client.GetPlacementPolicy(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	changed := false
	if flagWasPassed(fs, "prefer-clouds") {
		policy.PreferredClouds = parseCSVList(*preferClouds)
		changed = true
	}
	if flagWasPassed(fs, "prefer-regions") {
		policy.PreferredRegions = parseCSVList(*preferRegions)
		changed = true
	}
	if flagWasPassed(fs, "prefer-channels") {
		policy.PreferredChannels = parseCSVList(*preferChannels)
		changed = true
	}
	if flagWasPassed(fs, "only-clouds") {
		policy.AllowedClouds = parseCSVList(*onlyClouds)
		changed = true
	}
	if flagWasPassed(fs, "only-regions") {
		policy.AllowedRegions = parseCSVList(*onlyRegions)
		changed = true
	}
	if flagWasPassed(fs, "only-channels") {
		policy.AllowedChannels = parseCSVList(*onlyChannels)
		changed = true
	}
	if flagWasPassed(fs, "rebalance-on") {
		policy.RebalanceOn = parseCSVList(*rebalanceOn)
		changed = true
	}
	if !changed {
		fmt.Fprintln(os.Stderr, "usage: witself account placement set needs at least one policy flag")
		return 2
	}
	policy, err = placement.Normalize(policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	policy, err = client.SetPlacementPolicy(ctx, ep, tok, policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"placement_policy": policy})
	}
	fmt.Fprintln(os.Stderr, "placement policy updated")
	printPlacementPolicy(policy)
	return 0
}

func accountPlacementReset(args []string) int {
	fs := flag.NewFlagSet("account placement reset", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself account placement reset [--account NAME]")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	policy, err := client.SetPlacementPolicy(ctx, ep, tok, placement.DefaultPolicy())
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"placement_policy": policy})
	}
	fmt.Fprintln(os.Stderr, "placement policy reset")
	printPlacementPolicy(policy)
	return 0
}

// accountSupportCmd is the ws-side support-ticket entry point. Slice 1a
// covers the tenant half — an operator can open, list, show, reply,
// and close their own tickets. The admin side (list-across-accounts,
// answer-as-admin) is slice 1b.
func accountSupportCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself account support open|list|show|reply|close ...")
		return 2
	}
	switch args[0] {
	case "open":
		return accountSupportOpen(args[1:])
	case "list":
		return accountSupportList(args[1:])
	case "show":
		return accountSupportShow(args[1:])
	case "reply":
		return accountSupportReply(args[1:])
	case "close":
		return accountSupportClose(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself account support: unknown subcommand %q\n", args[0])
		return 2
	}
}

func accountSupportOpen(args []string) int {
	fs := flag.NewFlagSet("account support open", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	subject := fs.String("subject", "", "one-line ticket title (required)")
	category := fs.String("category", "", "technical|billing|security|other (default: other)")
	priority := fs.String("priority", "", "low|normal|high|urgent (default: normal)")
	// Body sources: --body inline, --body-file @path, or stdin when --stdin.
	body := fs.String("body", "", "ticket description (required unless --body-file or --stdin)")
	bodyFile := fs.String("body-file", "", "read description from FILE ('-' means stdin)")
	stdin := fs.Bool("stdin", false, "read description from stdin")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*subject) == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account support open --subject TEXT (--body TEXT|--body-file FILE|--stdin)")
		return 2
	}
	text, err := readBodyFromFlags(*body, *bodyFile, *stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(os.Stderr, "witself: description body is required (use --body, --body-file, or --stdin)")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	res, err := client.OpenSupportTicket(ctx, ep, tok, client.OpenTicketInput{
		Subject:  *subject,
		Category: *category,
		Priority: *priority,
		Body:     text,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Printf("opened ticket %s (%s / %s)\n  subject: %s\n",
		res.Ticket.ID, res.Ticket.Category, res.Ticket.State, tabSafe(safeText(res.Ticket.Subject)))
	return 0
}

func accountSupportList(args []string) int {
	fs := flag.NewFlagSet("account support list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	tickets, err := client.ListSupportTickets(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"tickets": tickets})
	}
	if len(tickets) == 0 {
		fmt.Fprintln(os.Stderr, "no support tickets on this account")
		return 0
	}
	w, flush := tableWriter("last_activity\tstate\tpriority\tid\tsubject")
	for _, t := range tickets {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			t.LastActivityAt.UTC().Format(time.RFC3339),
			t.State, t.Priority, t.ID, tabSafe(safeText(t.Subject)))
	}
	flush()
	return 0
}

func accountSupportShow(args []string) int {
	fs := flag.NewFlagSet("account support show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	ticketID := fs.String("ticket", "", "ticket id (required)")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*ticketID) == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account support show --ticket TKT_ID")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	res, err := client.GetSupportTicket(ctx, ep, tok, *ticketID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Printf("ticket %s (%s / %s / %s)\n  subject: %s\n  opened:  %s by %s:%s\n",
		res.Ticket.ID, res.Ticket.Category, res.Ticket.State, res.Ticket.Priority,
		tabSafe(safeText(res.Ticket.Subject)),
		res.Ticket.OpenedAt.UTC().Format(time.RFC3339),
		res.Ticket.OpenedByKind, safeText(res.Ticket.OpenedByID))
	fmt.Println()
	for _, m := range res.Messages {
		who := m.AuthorKind
		if m.AuthorID != "" {
			who = m.AuthorKind + ":" + safeText(m.AuthorID)
		}
		fmt.Printf("--- %s  %s ---\n%s\n\n",
			m.PostedAt.UTC().Format(time.RFC3339), who, safeText(m.Body))
	}
	return 0
}

func accountSupportReply(args []string) int {
	fs := flag.NewFlagSet("account support reply", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	ticketID := fs.String("ticket", "", "ticket id (required)")
	body := fs.String("body", "", "reply body (required unless --body-file or --stdin)")
	bodyFile := fs.String("body-file", "", "read reply from FILE ('-' means stdin)")
	stdin := fs.Bool("stdin", false, "read reply from stdin")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*ticketID) == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account support reply --ticket TKT_ID (--body TEXT|--body-file FILE|--stdin)")
		return 2
	}
	text, err := readBodyFromFlags(*body, *bodyFile, *stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	if strings.TrimSpace(text) == "" {
		fmt.Fprintln(os.Stderr, "witself: reply body is required (use --body, --body-file, or --stdin)")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	msg, err := client.ReplyToSupportTicket(ctx, ep, tok, *ticketID, text)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"message": msg})
	}
	fmt.Printf("posted reply on %s (message %s)\n", *ticketID, msg.ID)
	return 0
}

func accountSupportClose(args []string) int {
	fs := flag.NewFlagSet("account support close", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	ticketID := fs.String("ticket", "", "ticket id (required)")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*ticketID) == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account support close --ticket TKT_ID")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	// Only 'resolved' → 'closed' is a legal customer-facing final step.
	// The store rejects other transitions with 409, so we surface the
	// server's message verbatim.
	ticket, err := client.ChangeSupportTicketState(ctx, ep, tok, *ticketID, "closed")
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"ticket": ticket})
	}
	fmt.Printf("closed ticket %s\n", ticket.ID)
	return 0
}

// readBodyFromFlags resolves the description text from the three
// mutually-exclusive body sources shared by open + reply. Only one
// source may be set.
func readBodyFromFlags(inline, file string, stdin bool) (string, error) {
	sources := 0
	if strings.TrimSpace(inline) != "" {
		sources++
	}
	if strings.TrimSpace(file) != "" {
		sources++
	}
	if stdin {
		sources++
	}
	if sources > 1 {
		return "", fmt.Errorf("only one of --body, --body-file, or --stdin may be set")
	}
	switch {
	case stdin, file == "-":
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		return string(buf), nil
	case file != "":
		buf, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read --body-file: %w", err)
		}
		return string(buf), nil
	default:
		return inline, nil
	}
}

// accountList prints this machine's local account bindings — purely local,
// zero network, works when every token is dead. Its main job is finding an
// account id for recovery.
func accountList(args []string) int {
	fs := flag.NewFlagSet("account list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := local.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	names := make([]string, 0, len(cfg.Accounts))
	for name := range cfg.Accounts {
		names = append(names, name)
	}
	sort.Strings(names)
	if *jsonOut {
		type row struct {
			Name  string `json:"name"`
			ID    string `json:"id"`
			Email string `json:"email,omitempty"`
		}
		rows := make([]row, 0, len(names))
		for _, name := range names {
			a := cfg.Accounts[name]
			rows = append(rows, row{Name: name, ID: a.ID, Email: a.Email})
		}
		return printJSON(map[string]any{"accounts": rows})
	}
	w, flush := tableWriter("name\tid\temail")
	for _, name := range names {
		a := cfg.Accounts[name]
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", name, a.ID, tabSafe(a.Email))
	}
	flush()
	return 0
}

// accountChangeEmail moves the account's contact email: a confirmation code
// proves the NEW inbox can receive, a notice warns the old one, and only the
// owner may commit. Routine and authenticated — unlike recovery, nothing is
// rotated.
func accountChangeEmail(args []string) int {
	fs := flag.NewFlagSet("account change-email", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	newEmail := fs.String("new-email", "", "the address to move the account to")
	code := fs.String("code", "", "confirmation code from the new address (second step)")
	endpoint := fs.String("endpoint", defaultControlPlane, "control plane URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *newEmail == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account change-email --new-email EMAIL [--code CODE] [--account NAME]")
		return 2
	}
	name, acct, tok, err := resolveHostedOperator(*account)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	ctx := context.Background()
	if *code == "" {
		if err := client.RequestEmailChange(ctx, *endpoint, acct.ID, tok, *newEmail); err != nil {
			// The request refuses if the alarm can't be delivered — the
			// old-address notice is the counter-move channel, so a mail
			// outage there fails the request rather than proceeding
			// silently.
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "a confirmation code was emailed to %s (valid ~15 minutes); a warning notice went to the current address so you'd see it if this wasn't you.\nnext: witself account change-email --new-email %s --code CODE\n", *newEmail, *newEmail)
		return 0
	}
	committed, err := client.RedeemEmailChange(ctx, *endpoint, acct.ID, tok, *newEmail, *code)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := local.SetEmail(name, committed); err != nil {
		fmt.Fprintf(os.Stderr, "witself: email changed to %s, but updating the local binding failed: %v\n", committed, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "email changed to %s for account %q (%s)\n", committed, name, acct.ID)
	return 0
}

// accountChangeDisplayName changes the account's server-side display name —
// cosmetic, owner-only, no email ceremony (unlike change-email, it isn't a
// security anchor). Local names are a different thing and live per-machine.
func accountChangeDisplayName(args []string) int {
	fs := flag.NewFlagSet("account change-display-name", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	displayName := strings.TrimSpace(fs.Arg(0))
	if displayName == "" {
		fmt.Fprintln(os.Stderr, `usage: witself account change-display-name [--account NAME] "New Display Name"`)
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := client.RenameAccount(ctx, ep, tok, displayName); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "display name changed to %q\n", displayName)
	return 0
}

// accountSuspend freezes an active account at the owner's request. Every
// domain endpoint refuses with 403 until resume; reads and status still
// work.
func accountSuspend(args []string) int {
	fs := flag.NewFlagSet("account suspend", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	reason := fs.String("reason", "", "optional free-text note for your own bookkeeping")
	yes := fs.Bool("yes", false, "confirm suspension")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*yes {
		fmt.Fprintln(os.Stderr, "witself: suspend freezes every write on the account until you resume. Re-run with --yes to confirm.")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := client.SuspendAccount(ctx, ep, tok, *reason); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "account suspended. Resume with `witself account resume`.")
	return 0
}

// accountResume un-suspends an owner-initiated suspension. The store refuses
// to resume anything the owner did not suspend themselves.
func accountResume(args []string) int {
	fs := flag.NewFlagSet("account resume", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if err := client.ResumeAccount(ctx, ep, tok); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "account resumed.")
	return 0
}

// accountRecover is lost-token recovery: request a code to the account's
// email, then redeem it for a fresh owner credential. Requesting changes
// nothing; redeeming rotates every live root token. The hosted service recovers
// only its own credentials, so a binding with a local route keeps its token.
func accountRecover(args []string) int {
	fs := flag.NewFlagSet("account recover", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := fs.String("account", "", `local account name (default: WITSELF_ACCOUNT or "default"; its binding supplies the id)`)
	id := fs.String("id", "", "raw account id (acc_...) when no local binding exists")
	code := fs.String("code", "", "recovery code from the email (second step)")
	name := fs.String("name", "", "local name to save the recovered credential under (only with --id and no existing binding)")
	endpoint := fs.String("endpoint", defaultControlPlane, "control plane URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *account != "" && *id != "" {
		fmt.Fprintln(os.Stderr, "usage: witself account recover [--account NAME | --id acc_ID] [--code CODE] [--name NEWNAME]")
		return 2
	}

	cfg, err := local.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	var accountID, targetName string
	if *id == "" {
		// Standard reference resolution: flag, then env, then "default".
		lookup := *account
		if lookup == "" {
			lookup = strings.TrimSpace(os.Getenv("WITSELF_ACCOUNT"))
		}
		if lookup == "" {
			lookup = "default"
		}
		a, ok := cfg.Accounts[lookup]
		if !ok {
			fmt.Fprintf(os.Stderr, "witself: no local account named %q (try `witself account list`, or --id acc_ID)\n", lookup)
			return 1
		}
		if a.Route != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", errLocalRoute)
			return 1
		}
		accountID, targetName = a.ID, lookup
	} else {
		if !strings.HasPrefix(*id, "acc_") {
			fmt.Fprintln(os.Stderr, "witself: --id takes a raw account id (acc_...)")
			return 2
		}
		accountID = *id
		routed := false
		for n, a := range cfg.Accounts {
			if a.ID != accountID {
				continue
			}
			if a.Route == nil {
				targetName = n // an existing hosted binding refreshes in place
				break
			}
			routed = true
		}
		// Say so before a code is spent and the old owner tokens are revoked.
		if targetName == "" && *name == "" && routed {
			fmt.Fprintf(os.Stderr, "witself: %s is bound only by a local connection route; add --name NEW to save the recovered token under another name\n", accountID)
			return 1
		}
		if targetName == "" && *name != "" {
			// New local name for this id — refuse a name that already binds
			// a DIFFERENT account, exactly like `witself account create --name`.
			a, taken := cfg.Accounts[*name]
			if taken && a.ID != accountID {
				fmt.Fprintf(os.Stderr, "witself: local name %q already binds %s — pick another --name\n", *name, a.ID)
				return 1
			}
			if a.Route != nil {
				fmt.Fprintf(os.Stderr, "witself: %v\n", errLocalRoute)
				return 1
			}
			targetName = *name
		}
	}

	ctx := context.Background()
	if *code == "" {
		if err := client.RequestRecovery(ctx, *endpoint, accountID); err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "if %s exists and is active, a recovery code was emailed to its address (valid ~15 minutes).\nnext: re-run with --code CODE\n", accountID)
		return 0
	}

	acct, err := client.RedeemRecovery(ctx, *endpoint, accountID, *code)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	res, err := client.BootstrapLogin(ctx, acct.Cell.Endpoint, acct.BootstrapToken)
	if err != nil {
		// The recovery code is spent server-side, so we can't try again
		// with it. Surface the bootstrap token so the user can finish the
		// exchange by hand instead of burning another quota slot.
		fmt.Fprintf(os.Stderr, "witself: recovered but login failed: %v\n"+
			"    finish by hand with `witself auth login --endpoint %s --bootstrap-token-file FILE`\n"+
			"    bootstrap token (expires soon, shown once):\n", err, acct.Cell.Endpoint)
		fmt.Println(acct.BootstrapToken)
		return 1
	}
	_, hasBinding := cfg.Accounts[targetName]
	switch {
	case targetName != "" && hasBinding:
		if err := local.RefreshHostedToken(targetName, accountID, res.OperatorToken); err != nil {
			return printUnsavedRecovery(err, accountID, *endpoint, res.OperatorToken)
		}
	case targetName != "":
		if err := local.Save(targetName, local.Account{ID: acct.AccountID, Email: acct.Email}, res.OperatorToken); err != nil {
			return printUnsavedRecovery(err, accountID, *endpoint, res.OperatorToken)
		}
	default:
		printUnsavedRecovery(errors.New("no local account binds this id"), accountID, *endpoint, res.OperatorToken)
		return 0
	}
	fmt.Fprintf(os.Stderr, "recovered — new owner token saved as %q; the old owner tokens are revoked\n", targetName)
	return 0
}

// printUnsavedRecovery never strands the only credential: the code is spent and
// the old owner tokens are revoked, so it prints the new token and how to keep it.
func printUnsavedRecovery(err error, accountID, endpoint, token string) int {
	if errors.Is(err, local.ErrTokenNotFlushed) {
		fmt.Fprintf(os.Stderr, "witself: saving recovered token: %v\n", err)
		return 1
	}
	return printAdoptableToken("saving recovered token", err, "the old owner tokens are revoked; put this new one", accountID, endpoint, token)
}

func printAdoptableToken(action string, err error, advice, accountID, endpoint, token string) int {
	fmt.Fprintf(os.Stderr, "witself: %s: %v\n"+
		"    %s in a file and save it with\n"+
		"    `witself account adopt --id %s --token-file FILE --name NEW%s`:\n", action, err, advice, accountID, endpointFlag(endpoint))
	fmt.Println(token)
	return 1
}

// endpointFlag completes a command for another control plane than the one that
// the account commands use by themselves.
func endpointFlag(endpoint string) string {
	if sameEndpoint(endpoint, defaultControlPlane) {
		return ""
	}
	return " --endpoint " + shellWord(endpoint, runtime.GOOS)
}

// accountResendVerification emails a fresh verification link for a
// still-pending account. Proof of ownership is the operator token the CLI
// already holds from signup; the control plane checks with the cell and only
// a still-pending answer sends.
func accountResendVerification(args []string) int {
	fs := flag.NewFlagSet("account resend-verification", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", defaultControlPlane, "control plane URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	name, acct, tok, err := resolveHostedOperator(*account)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	email, err := client.ResendVerification(context.Background(), *endpoint, acct.ID, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		if strings.Contains(err.Error(), "unknown account") {
			fmt.Fprintf(os.Stderr, "    (it may have been closed for missing the verification window — `witself account forget --account %s --yes` removes the local name)\n", name)
		}
		return 1
	}
	fmt.Fprintf(os.Stderr, "verification email re-sent to %s for account %q (%s)\n", email, name, acct.ID)
	return 0
}

// accountStatus reads the account's lifecycle record from its cell. It works
// at any status — its main job is watching a pending account for activation.
func accountStatus(args []string) int {
	fs := flag.NewFlagSet("account status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	jsonOut := jsonFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		var arch *client.ErrAccountArchived
		if errors.As(err, &arch) {
			// The account exists in the fleet's memory but is not placed on
			// a live cell — no round trip possible. Report from the
			// directory's own answer.
			_, acct, _, rerr := local.Resolve(*account)
			id := ""
			if rerr == nil {
				id = acct.ID
			}
			if *jsonOut {
				return printJSON(map[string]any{"account": map[string]any{
					"id":              id,
					"status":          "archived",
					"archived_from":   arch.Cell,
					"archived_region": arch.Region,
					"archived_object": arch.Object,
					"exported_at":     arch.ExportedAt,
				}})
			}
			printStatusPairs([][2]string{
				{"account", id},
				{"status", "archived"},
				{"archived from", tabSafe(safeText(arch.Cell))},
				{"exported at", arch.ExportedAt.UTC().Format(time.RFC3339)},
			})
			fmt.Fprintln(os.Stderr, "\narchived — awaiting placement on a new cell")
			return 0
		}
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	rec, err := client.GetAccount(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	// Support summary is a second call, only made when the account's
	// support_policy actually enables it. Free-tier / enterprise-off
	// accounts skip the roundtrip entirely.
	var supportLine string
	if rec.SupportPolicy == "enabled" && rec.Status == "active" {
		tickets, terr := client.ListSupportTickets(ctx, ep, tok)
		if terr == nil {
			supportLine = summarizeSupport(tickets)
		}
		// Silent failure is deliberate here — a broken support listing
		// must not hide the account status the operator asked for.
	}
	if *jsonOut {
		out := map[string]any{"account": rec}
		if supportLine != "" {
			out["support_summary"] = supportLine
		}
		return printJSON(out)
	}
	pairs := [][2]string{
		{"account", rec.ID},
		{"status", rec.Status},
	}
	if rec.DisplayName != "" {
		pairs = append(pairs, [2]string{"name", tabSafe(safeText(rec.DisplayName))})
	}
	if rec.Email != "" {
		pairs = append(pairs, [2]string{"email", tabSafe(safeText(rec.Email))})
	}
	if supportLine != "" {
		pairs = append(pairs, [2]string{"support", supportLine})
	}
	printStatusPairs(pairs)
	if rec.Status == "pending" {
		fmt.Fprintln(os.Stderr, "\npending: activation required before the account can be used")
	}
	if rec.Status == "suspended" && rec.SuspendedAt != nil {
		fmt.Fprintf(os.Stderr, "\nsuspended %s (%s)%s\n",
			rec.SuspendedAt.UTC().Format(time.RFC3339),
			suspendedForLabel(rec.SuspendedFor),
			closedReasonSuffix(rec.SuspendedReason))
		if rec.SuspendedFor == "owner_request" {
			fmt.Fprintln(os.Stderr, "resume with: witself account resume")
		}
	}
	if rec.ClosedAt != nil {
		fmt.Fprintf(os.Stderr, "\nclosed %s%s\n", rec.ClosedAt.UTC().Format(time.RFC3339), closedReasonSuffix(rec.ClosedReason))
	}
	return 0
}

// printStatusPairs renders a describe-style key/value list to stdout.
// Column-aligned with two spaces after the colon; keeps single-record
// output readable without pretending to be a table (a single row
// through tableWriter looks like an accident).
func printStatusPairs(pairs [][2]string) {
	width := 0
	for _, p := range pairs {
		if n := len(p[0]); n > width {
			width = n
		}
	}
	for _, p := range pairs {
		fmt.Printf("%-*s  %s\n", width+1, p[0]+":", p[1])
	}
}

// summarizeSupport returns the "N open (K awaiting your reply)" line
// the status command shows when the account's support_policy is
// enabled. K counts tickets awaiting_customer — that's the "ball is
// in your court" bucket — so the operator knows at a glance whether
// support is actually waiting on them.
func summarizeSupport(tickets []client.SupportTicket) string {
	open, awaitingCustomer := 0, 0
	for _, t := range tickets {
		if t.State == "closed" {
			continue
		}
		open++
		if t.State == "awaiting_customer" {
			awaitingCustomer++
		}
	}
	if open == 0 {
		return "no open tickets"
	}
	if awaitingCustomer == 0 {
		if open == 1 {
			return "1 open ticket"
		}
		return fmt.Sprintf("%d open tickets", open)
	}
	if open == 1 {
		return "1 open ticket (awaiting your reply)"
	}
	return fmt.Sprintf("%d open tickets (%d awaiting your reply)", open, awaitingCustomer)
}

func suspendedForLabel(s string) string {
	if s == "" {
		return "unknown"
	}
	return strings.ReplaceAll(s, "_", " ")
}

func closedReasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + reason
}

// accountClose permanently closes an account. The account's data remains as a
// tombstone forever; routing and every credential die now. Owner-only, and it
// demands --yes because there is no undo. On success the local name (if one
// was used) is retired too.
func accountClose(args []string) int {
	return accountCloseWithDelete(args, local.DeleteIf)
}

func accountCloseWithDelete(args []string, deleteIf func(string, func(local.Account) bool) error) int {
	fs := flag.NewFlagSet("account close", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := fs.String("account", "", "local account name (default \"default\"), or a raw acc_ id with --token-file")
	tokenFile := fs.String("token-file", "", "file containing the account owner's operator token (with a raw acc_ id)")
	endpoint := fs.String("endpoint", defaultControlPlane, "control plane URL")
	reason := fs.String("reason", "", "optional close reason, recorded on the account")
	yes := fs.Bool("yes", false, "confirm: closing is permanent")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var accountID, tok, localName string
	var observed local.Account
	if *tokenFile != "" {
		if err := checkControlPlaneTokenFile(*tokenFile, "--account acc_ID"); err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if !strings.HasPrefix(*account, "acc_") {
			fmt.Fprintln(os.Stderr, "usage: witself account close --account acc_ID --token-file FILE [--reason TEXT] --yes")
			return 2
		}
		t, err := readToken(*tokenFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		accountID, tok = *account, t
	} else {
		if strings.HasPrefix(*account, "acc_") {
			fmt.Fprintln(os.Stderr, "witself: a raw account id needs --token-file; local names never start with acc_")
			return 2
		}
		name, acct, t, err := resolveHostedOperator(*account)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		accountID, tok, localName = acct.ID, t, name
		observed = acct
	}

	if !*yes {
		fmt.Fprintf(os.Stderr, "witself: closing %s is permanent — its credentials will be revoked and the account will be retired.\n    Nothing has changed yet; re-run with --yes to confirm.\n", accountID)
		return 2
	}
	if localName != "" {
		if _, err := local.PendingAccountSignup(localName); err != nil {
			fmt.Fprintf(os.Stderr, "witself: the account was not closed: %v\n", err)
			return 1
		}
		if err := local.CheckDelete(localName); err != nil {
			fmt.Fprintf(os.Stderr, "witself: the account was not closed: %v\n", err)
			return 1
		}
	}
	if err := client.CloseAccount(context.Background(), *endpoint, accountID, tok, *reason); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	var err error
	if localName != "" {
		// The server has revoked this credential. Retire its handoff before
		// touching the binding, even if the name changed during the request.
		err = local.RemoveClosedAccountJournal(localName, accountID)
	}
	fmt.Fprintf(os.Stderr, "account %s closed. Its operator token is now dead.\n", accountID)
	if localName == "" {
		return 0
	}
	if err == nil {
		err = deleteIf(localName, func(acct local.Account) bool {
			return acct == observed
		})
	}
	switch {
	case errors.Is(err, local.ErrBindingChanged):
		fmt.Fprintf(os.Stderr, "local account %q changed meanwhile and was kept.\n", localName)
	case err != nil:
		if errors.Is(err, local.ErrSettingsLock) {
			fmt.Fprintln(os.Stderr, "witself: the account is closed, but the settings lock prevented local cleanup.")
		} else {
			fmt.Fprintf(os.Stderr, "witself: the account is closed, but local cleanup failed: %v\n", err)
		}
		fmt.Fprintf(os.Stderr, "Run `witself account forget --account %s --yes` later to remove the local files.\n", localName)
		return 1
	default:
		fmt.Fprintf(os.Stderr, "local account %q removed.\n", localName)
	}
	return 0
}

// A preview must not read the credential or create a journal lock.
func checkPendingSignup(name string) {
	path, err := local.PendingAccountSignup(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
	}
	if path != "" {
		reportPendingSignup(path)
	}
}

func reportPendingSignup(path string) {
	fmt.Fprintf(os.Stderr, "A sign-up record remains at %s. Run the same `witself account create` again to finish it.\n", path)
}

// accountForget removes a LOCAL account binding — the config.json entry and
// accountEvents prints the owner's audit trail — every security-relevant
// mutation on the account, filterable and paginated. Owner-only: a
// non-owner operator token is refused with 403.
func accountEvents(args []string) int {
	fs := flag.NewFlagSet("account events", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing the operator token")
	since := fs.String("since", "", "only events at or after this RFC3339 timestamp (e.g. 2026-01-02T00:00:00Z)")
	until := fs.String("until", "", "only events at or before this RFC3339 timestamp")
	verb := fs.String("verb", "", "filter by exact verb (e.g. account.email.changed)")
	limit := fs.Int("limit", 50, "max events per page (1-500)")
	after := fs.String("after", "", "opaque cursor from a previous page's next_cursor")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	q := client.EventsQuery{Verb: *verb, Limit: *limit, Cursor: *after}
	if *since != "" {
		t, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: --since must be RFC3339: %v\n", err)
			return 2
		}
		q.Since = &t
	}
	if *until != "" {
		t, err := time.Parse(time.RFC3339, *until)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: --until must be RFC3339: %v\n", err)
			return 2
		}
		q.Until = &t
	}
	ctx := context.Background()
	ep, tok, err := connect(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	page, err := client.ListAccountEvents(ctx, ep, tok, q)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(page)
	}
	if len(page.Events) == 0 {
		fmt.Fprintln(os.Stderr, "no events matching your filter")
		return 0
	}
	// Human-readable table: time / verb / actor / metadata as one line.
	// Sorted newest-first (server returns in that order).
	fmt.Println("occurred_at\tverb\tactor\tmetadata")
	for _, e := range page.Events {
		actor := e.ActorKind
		if e.ActorID != "" {
			actor = e.ActorKind + ":" + e.ActorID
		}
		fmt.Printf("%s\t%s\t%s\t%s\n",
			e.OccurredAt.UTC().Format(time.RFC3339),
			e.Verb, actor, string(e.Metadata))
	}
	if page.NextCursor != "" {
		fmt.Fprintf(os.Stderr, "\n%d events shown; more available. Continue with:\n  witself account events --after %s\n",
			len(page.Events), page.NextCursor)
	}
	return 0
}

// accountForget removes the local binding and its tokens without contacting a server.
// A reaped account or torn-down cell leaves credentials that can no longer
// authenticate. For a live account, account close retires the name itself.
func accountForget(args []string) int {
	fs := flag.NewFlagSet("account forget", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := fs.String("account", "", "local account name to forget (required)")
	yes := fs.Bool("yes", false, "confirm forgetting the local binding")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// No WITSELF_ACCOUNT or "default" fallback: forgetting always names its
	// target explicitly, so a stray invocation can't drop a live credential.
	if *account == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account forget --account NAME --yes")
		return 2
	}
	cfg, err := local.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	before, bound := cfg.Accounts[*account]
	// Available answering "taken" is exactly what forget needs: the name is
	// bound locally (config entry or token file), even if only half survives.
	switch err := local.Available(*account); {
	case err == nil && (local.AgentTokensLeft(*account) || errors.Is(local.LocalSignInFree(*account), local.ErrNameTaken)):
		// A stranded credential or a dangling link can block a new sign-in.
	case err == nil:
		fmt.Fprintf(os.Stderr, "witself: no local account named %q\n", *account)
		checkPendingSignup(*account)
		return 1
	case !errors.Is(err, local.ErrNameTaken):
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if !*yes {
		if !bound {
			checkPendingSignup(*account)
		}
		fmt.Fprintf(os.Stderr, "witself: forgetting %q removes this machine's binding, operator token and agent tokens only — it does NOT close the account server-side (that is `witself account close`).\n    Named operator tokens stay on this machine. For a live account, revoke them first with `witself token revoke --account %s --operator --name NAME --yes`.\n    Nothing has changed yet; re-run with --yes to confirm.\n", *account, *account)
		return 2
	}
	var expected *local.Account
	if bound {
		expected = &before
	}
	pending, err := local.ForgetAccount(*account, expected)
	if pending != "" {
		reportPendingSignup(pending)
	}
	if errors.Is(err, local.ErrBindingChanged) {
		fmt.Fprintf(os.Stderr, "witself: the binding for %q changed meanwhile and was kept.\n", *account)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	return finishAccountForget(*account)
}

func finishAccountForget(name string) int {
	taken := errors.Is(local.LocalSignInFree(name), local.ErrNameTaken)
	cfg, err := local.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if _, bound := cfg.Accounts[name]; bound {
		fmt.Fprintf(os.Stderr, "witself: %q was bound again by another command and was kept.\n", name)
		return 1
	}
	if taken {
		path, _ := local.TokenPath(name)
		fmt.Fprintf(os.Stderr, "witself: something under this name could not be removed: %q. Check %s.\n", name, filepath.Dir(path))
		return 1
	}
	fmt.Fprintf(os.Stderr, "local account %q forgotten. The account itself, if it still exists, is untouched server-side.\n", name)
	return 0
}

// accountCreate is Witself Cloud signup: one command from nothing to a working
// operator token. The control plane places the account on a cell; the CLI then
// claims it with the ordinary bootstrap exchange — the same path a self-hosted
// bootstrap uses — and remembers it under a local name so later commands are
// just `witself realm create --account NAME ...`.
func accountCreate(args []string) int {
	return accountCreateWithContext(context.Background(), args)
}

func accountCreateWithContext(ctx context.Context, args []string) int {
	return accountCreateWithSave(ctx, args, local.SaveProvisionedAccountDurable)
}

func accountCreateWithSave(ctx context.Context, args []string, save func(string, local.Account, string) error) int {
	fs := flag.NewFlagSet("account create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	email := fs.String("email", "", "account owner email")
	invite := fs.String("invite", "", "optional invite code (server decides whether required)")
	name := fs.String("name", "", `local name for the new account (default "default")`)
	displayName := fs.String("display-name", "", "account display name (default: the email)")
	challenge := fs.String("challenge", "", "Turnstile challenge token")
	acceptTerms := fs.Bool("accept-terms", false, "record acceptance of the current Terms of Service and Privacy Policy versions with the signup (required without --invite)")
	endpoint := fs.String("endpoint", defaultControlPlane, "control plane URL")
	out := fs.String("out", "", "also write the operator token to this file (0600)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		// Parsing ended here, so a later --invite or --accept-terms was not
		// read. Later arguments may be private: show only the first one.
		fmt.Fprintf(os.Stderr, "witself: unexpected argument %q. Put a value that contains spaces in quotes, for example --display-name \"Your Name\".\n"+
			"    Nothing was sent or changed.\n", fs.Arg(0))
		return 2
	}
	if *email == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account create --email EMAIL [--invite CODE] [--name LOCALNAME] [--display-name NAME] [--accept-terms] [--challenge TOKEN] [--endpoint URL] [--out FILE]")
		return 2
	}
	localName := *name
	if localName == "" {
		localName = "default"
	}
	if err := checkNewTokenOutput("account create", *out); err != nil && (!errors.Is(err, os.ErrNotExist) || !signupMakesFolder(*out)) {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}

	// A prior successful local save can be followed by a crash before journal
	// cleanup. Inspect the journal before rejecting a taken name so that exact
	// state can be reconciled and cleaned up on the next invocation. Consentful
	// journals also carry the accepted legal versions needed to reproduce their
	// original request after a CLI upgrade.
	existingJournal, journalErr := local.ReadAccountProvisionJournal(localName)
	if journalErr != nil && !errors.Is(journalErr, local.ErrAccountProvisionJournalUnavailable) {
		fmt.Fprintf(os.Stderr, "witself: resume pending account creation: %v\n", journalErr)
		return 1
	}
	resuming := journalErr == nil

	// The server refuses every open sign-up (no invite) without consent, but
	// only after it has spent the single-use challenge token. Ask for the
	// consent here, before anything is saved or sent. Older versions saved
	// such a sign-up; it never created an account, so it may start over. Only
	// the saved fingerprint proves that: an invite sign-up needs no consent
	// and may exist on the server, so a journal of any other request stays.
	openSignup, startOver := strings.TrimSpace(*invite) == "", false
	if openSignup && existingJournal.AcceptedTermsVersion == "" && existingJournal.AccountID == "" {
		withoutConsent, err := client.AccountCreateRequestFingerprint(
			*endpoint, localName, *email, *invite, *displayName, "", "",
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 2
		}
		startOver = resuming && existingJournal.RequestFingerprint == withoutConsent
		resuming = resuming && !startOver
	}
	if !resuming {
		// Claim the local name BEFORE creating anything remote: a taken name
		// must not strand a freshly provisioned account's only credential.
		if err := local.AvailableAccountProvisionName(localName); err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if openSignup && !*acceptTerms {
			return askForSignupConsent(*endpoint, startOver, [][2]string{
				{"--name", *name}, {"--email", *email}, {"--display-name", *displayName},
				{"--challenge", *challenge}, {"--endpoint", *endpoint}, {"--out", *out},
			})
		}
	}

	// A new consentful signup selects the versions served by its own control
	// plane. A resumed journal always replays its exact accepted versions;
	// neither a later --accept-terms nor changed legal pages may rewrite an
	// ambiguous request. Consentless invite requests keep their fingerprint.
	consentTermsVersion, consentPrivacyVersion := "", ""
	legalBase := ""
	if resuming {
		consentTermsVersion = existingJournal.AcceptedTermsVersion
		consentPrivacyVersion = existingJournal.AcceptedPrivacyVersion
	} else if *acceptTerms {
		var err error
		legalBase, err = signupLegalBase(*endpoint)
		if err == nil {
			consentTermsVersion, consentPrivacyVersion, err = signupLegalVersions(ctx, legalBase)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: fetch current legal versions: %v\n", err)
			return 1
		}
	}
	if consentTermsVersion != "" {
		if resuming {
			fmt.Printf("resuming recorded consent to Terms of Service v%s and Privacy Policy v%s\n",
				consentTermsVersion, consentPrivacyVersion)
		} else {
			fmt.Printf("recording consent to Terms of Service v%s and Privacy Policy v%s\n",
				consentTermsVersion, consentPrivacyVersion)
			fmt.Printf("  %s/terms · %s/privacy\n", legalBase, legalBase)
		}
	}
	requestFingerprint, err := client.AccountCreateRequestFingerprint(
		*endpoint, localName, *email, *invite, *displayName,
		consentTermsVersion, consentPrivacyVersion,
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}

	var journal local.AccountProvisionJournal
	if startOver {
		journal, err = local.RestartAccountProvisionJournalWithConsent(
			localName, existingJournal, requestFingerprint,
			consentTermsVersion, consentPrivacyVersion,
		)
	} else {
		journal, _, err = local.BeginAccountProvisionJournalWithConsent(
			localName, requestFingerprint,
			consentTermsVersion, consentPrivacyVersion,
		)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: resume pending account creation: %v\n", err)
		if errors.Is(err, local.ErrAccountProvisionJournalConflict) {
			explainSignupConflict(localName)
		}
		return 1
	}

	normalizedEmail := strings.ToLower(strings.TrimSpace(*email))
	if journal.AccountID != "" || journal.OperatorToken != "" {
		if journal.AccountID == "" || journal.OperatorToken == "" {
			fmt.Fprintln(os.Stderr, "witself: pending account creation journal is incomplete")
			return 1
		}
		if err := save(
			localName,
			local.Account{ID: journal.AccountID, Email: normalizedEmail},
			journal.OperatorToken,
		); err != nil {
			return reportUnsavedSignup("resume saving local account", err, localName, journal.OperatorToken)
		}
		if !finishAccountCreate(localName, *out, journal, true) {
			return 1
		}
		accountRef := ""
		if localName != "default" {
			accountRef = " --account " + localName
		}
		fmt.Fprintf(os.Stderr, "next: witself account status%s\n", accountRef)
		return 0
	}
	// Recheck after journal publication. Another process can have created a
	// local binding between the initial availability check and the stable
	// provision-id election; no remote mutation occurs on that conflict.
	if err := local.AvailableAccountProvisionName(localName); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}

	if journal.LegalRefusal != nil {
		journal, err = resumeAccountLegalReconsent(ctx, localName, *endpoint, *email, *invite, *displayName, *acceptTerms, journal)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: resume legal acceptance: %v\n", err)
			return 1
		}
		requestFingerprint = journal.RequestFingerprint
		consentTermsVersion = journal.AcceptedTermsVersion
		consentPrivacyVersion = journal.AcceptedPrivacyVersion
	}

	acct, err := client.CreateAccountExact(
		ctx, *endpoint, *email, *invite, *displayName, journal.ProvisionID,
		*challenge, consentTermsVersion, consentPrivacyVersion,
	)
	if err != nil {
		var legalErr *client.SignupLegalRefusalError
		if errors.As(err, &legalErr) {
			if _, saveErr := local.RecordAccountProvisionLegalRefusal(localName, journal, legalErr.Refusal); saveErr != nil {
				fmt.Fprintf(os.Stderr, "witself: save legal refusal for safe recovery: %v\n", saveErr)
				return 1
			}
			fmt.Fprintln(os.Stderr, "witself: legal acceptance changed; the refused signup is saved. Review the current documents and rerun the same account create command with --accept-terms")
			return 1
		}
		var challengeErr *client.SignupChallengeError
		if errors.As(err, &challengeErr) {
			fmt.Fprintf(
				os.Stderr,
				"witself: %v\n    open %s, complete the check, re-run with --challenge <token>\n",
				err, challengeErr.ChallengeURL,
			)
			return 1
		}
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "account %s created on cell %s (%s)\n", acct.AccountID, acct.Cell.Name, acct.Cell.Endpoint)

	// Claim it: the same exchange a self-hosted bootstrap uses.
	res, err := client.BootstrapLogin(ctx, acct.Cell.Endpoint, acct.BootstrapToken)
	if err != nil {
		// The durable provision id remains pending. Re-running the same command
		// asks the cell to revoke this unclaimed bootstrap and issue a fresh one.
		// The cell refuses that if it has used the bootstrap before the failure.
		fmt.Fprintf(os.Stderr, "witself: account created but login failed: %v\n"+
			"    the signup is saved for retry; rerun the same account create command\n"+
			"    if that answers \"conflict\" or \"no longer safely replayable\", confirm the e-mail address and use\n"+
			"    `witself account recover --id %s --name %s%s`\n", err, acct.AccountID, localName, endpointFlag(*endpoint))
		return 1
	}

	if err := local.SaveAccountProvisionCredential(
		localName, requestFingerprint, journal.ProvisionID,
		acct.AccountID, res.OperatorToken,
	); err != nil {
		// The one-shot bootstrap is already consumed. If the private journal
		// cannot accept the credential, show it once as the last-resort recovery
		// path instead of silently stranding the account.
		return printAdoptableToken("saving resumable account credential", err,
			"the server gives this token only once; put this token", acct.AccountID, *endpoint, res.OperatorToken)
	}
	fmt.Fprintf(os.Stderr, "logged in as operator %s\n", res.OperatorID)
	if err := save(
		localName,
		local.Account{ID: acct.AccountID, Email: acct.Email},
		res.OperatorToken,
	); err != nil {
		return reportUnsavedSignup("saving local account", err, localName, res.OperatorToken)
	}
	journal.AccountID, journal.OperatorToken = acct.AccountID, res.OperatorToken
	if !finishAccountCreate(localName, *out, journal, false) {
		return 1
	}
	accountRef := ""
	if localName != "default" {
		accountRef = " --account " + localName
	}
	switch {
	case acct.Status == "active":
		fmt.Fprintf(os.Stderr, "next: witself realm create%s NAME\n", accountRef)
	case acct.EmailSent:
		fmt.Fprintf(os.Stderr, "account is %s — a verification link was emailed to %s\nafter clicking it: witself account status%s\n", acct.Status, acct.Email, accountRef)
	default:
		fmt.Fprintf(os.Stderr, "account is %s — activation required before use\nnext: witself account status%s\n", acct.Status, accountRef)
	}
	return 0
}

// The signup record holds the token, unless another command has finished or
// forgotten the signup meanwhile. A failed settings lock already says to run
// the same command again, and a taken name would refuse that command as well.
func reportUnsavedSignup(action string, err error, name, token string) int {
	fmt.Fprintf(os.Stderr, "witself: %s: %v\n", action, err)
	if errors.Is(err, local.ErrSettingsLock) || errors.Is(err, local.ErrNameTaken) {
		return 1
	}
	record, readErr := local.ReadAccountProvisionJournal(name)
	home, _ := local.Home()
	switch {
	case readErr != nil || record.OperatorToken != token:
	case !errors.Is(err, local.ErrAccountProvisionJournalUnsafe):
		fmt.Fprintln(os.Stderr, "    the signup is saved for retry; rerun the same account create command")
	case runtime.GOOS == "windows":
		fmt.Fprintf(os.Stderr, "    only you may have access to the folder %s and to what is in it\n"+
			"    change that, and the same account create command finishes the signup\n", home)
	default:
		fmt.Fprintf(os.Stderr, "    in the folder %s, config.json needs mode 0600, and the folders tokens, tokens/accounts and tokens/accounts/%s mode 0700\n"+
			"    change that, and the same account create command finishes the signup\n", home, name)
	}
	return 1
}

// Once the save has succeeded, a concurrent create or forget can finish
// cleanup first. Honor --out even if the local binding has since disappeared.
func finishAccountCreate(name, out string, journal local.AccountProvisionJournal, resumed bool) bool {
	err := local.DeleteAccountProvisionJournal(
		name, journal.RequestFingerprint, journal.ProvisionID,
		journal.AccountID, journal.OperatorToken,
	)
	saved := true
	switch {
	case errors.Is(err, local.ErrAccountProvisionJournalUnavailable):
		cfg, loadErr := local.Load()
		if loadErr != nil {
			fmt.Fprintf(os.Stderr, "witself: account %s was created, but checking the local binding failed: %v\n", journal.AccountID, loadErr)
			saved = false
		} else if acct := cfg.Accounts[name]; acct.ID != journal.AccountID || acct.Route != nil {
			fmt.Fprintf(os.Stderr, "witself: account %s was created and forgotten meanwhile\n", journal.AccountID)
			saved = false
		}
	case err != nil:
		fmt.Fprintf(os.Stderr, "witself: account is saved locally, but pending signup cleanup failed: %v\n", err)
		return false
	}
	if saved {
		if resumed {
			fmt.Fprintf(os.Stderr, "resumed account %s and saved it locally as %q\n", journal.AccountID, name)
		} else {
			fmt.Fprintf(os.Stderr, "saved locally as %q\n", name)
		}
	}
	if out != "" {
		if err := writeNewTokenOutput(out, journal.OperatorToken); err != nil {
			// Another command can have forgotten or replaced the account since.
			_, acct, token, readErr := local.Resolve(name)
			if readErr != nil || acct.ID != journal.AccountID || token != journal.OperatorToken {
				printUnwrittenToken(out, journal.OperatorToken, err)
				return false
			}
			path, _ := local.TokenPath(name)
			fmt.Fprintf(os.Stderr, "witself: writing %s: %v\n"+
				"    the account is saved as %q and its token is in %s\n", out, err, name, path)
			return false
		}
		fmt.Fprintf(os.Stderr, "wrote operator token to %s\n", out)
	}
	return saved
}

// accountAdopt binds an EXISTING account — an id plus an operator token the
// user already holds — under a local name. This is how a credential that
// arrived from elsewhere (a teammate-minted operator token, a pre-local-names
// --out file, a second machine for the same account) escapes permanent
// --endpoint/--token-file ceremony. The token is verified against the
// account's cell — it must authenticate AND belong to the given account —
// before anything is written.
func accountAdopt(args []string) int {
	fs := flag.NewFlagSet("account adopt", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	id := fs.String("id", "", "account id (acc_...)")
	tokenFile := fs.String("token-file", "", "file containing the account's operator token")
	name := fs.String("name", "", "local name for the account (required)")
	endpoint := fs.String("endpoint", defaultControlPlane, "control plane URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// No WITSELF_ACCOUNT or "default" fallback: adopting always names its
	// target explicitly.
	if !strings.HasPrefix(*id, "acc_") || *tokenFile == "" || *name == "" {
		fmt.Fprintln(os.Stderr, "usage: witself account adopt --id acc_ID --token-file FILE --name NAME")
		return 2
	}
	owner, err := savedTokenOwner(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if owner != "" {
		fmt.Fprintf(os.Stderr, "witself: the account for this token file is already saved as %s. Run witself account status --account %s\n", owner, owner)
		return 1
	}
	// Claim the local name before any round trip, so a taken name fails fast.
	if err := local.Available(*name); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	tok, err := readToken(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if tok == "" {
		fmt.Fprintf(os.Stderr, "witself: token file %s is empty\n", *tokenFile)
		return 1
	}

	// Verify before binding: the directory says which cell hosts the account,
	// the cell says whether the token authenticates — and to which account.
	ctx := context.Background()
	_, cellEndpoint, err := client.LookupAccount(ctx, *endpoint, *id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: locate account %s: %v\n", *id, err)
		return 1
	}
	rec, err := client.GetAccount(ctx, cellEndpoint, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: verify token against %s: %v\n", cellEndpoint, err)
		return 1
	}
	if rec.ID != *id {
		fmt.Fprintf(os.Stderr, "witself: token belongs to account %s, not %s\n", rec.ID, *id)
		return 1
	}

	// Bind what the cell reported. Email may be empty (the seeded default
	// account has none) — the binding stores it only when present.
	if err := local.Save(*name, local.Account{ID: rec.ID, Email: rec.Email}, tok); err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "adopted account %s (%s) as %q\n", rec.ID, rec.Status, *name)
	return 0
}

func selfCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself self show|card ...")
		return 2
	}
	switch args[0] {
	case "show":
		return selfShow(args[1:])
	case "card":
		return selfCard(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself self: unknown subcommand %q\n", args[0])
		return 2
	}
}

func selfShow(args []string) int {
	fs := flag.NewFlagSet("self show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	realm := fs.String("realm", "", `local realm name (default: WITSELF_REALM or "default")`)
	agent := fs.String("agent", "", "local agent name (default: WITSELF_AGENT)")
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent token")
	noFacts := fs.Bool("no-facts", false, "omit primary facts")
	noSalient := fs.Bool("no-salient", false, "omit salient memories")
	salientLimit := fs.Int("salient-limit", 10, "maximum salient memories")
	maxBytes := fs.Int("max-bytes", 8192, "maximum digest size")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself self show [--account NAME] [--realm NAME] (--agent NAME | --endpoint URL --token-file FILE)")
		return 2
	}
	if *salientLimit < 1 || *salientLimit > 100 {
		fmt.Fprintln(os.Stderr, "witself: --salient-limit must be between 1 and 100")
		return 2
	}
	if *maxBytes < 1024 || *maxBytes > 65536 {
		fmt.Fprintln(os.Stderr, "witself: --max-bytes must be between 1024 and 65536")
		return 2
	}

	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	digest, err := client.GetSelf(ctx, conn.Endpoint, conn.Token, client.SelfOptions{
		IncludeFacts:             !*noFacts,
		IncludeSalient:           !*noSalient,
		IncludeCounts:            true,
		IncludeCheckpoint:        true,
		IncludeMessageCheckpoint: true,
		IncludeEmailCheckpoint:   true,
		IncludeAvatarCheckpoint:  true,
		SalientLimit:             *salientLimit,
		MaximumByteSize:          *maxBytes,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if conn.AccountID != "" && digest.Identity.AccountID != conn.AccountID {
		fmt.Fprintf(os.Stderr, "witself: agent token belongs to account %s, not local account %s (%s)\n",
			digest.Identity.AccountID, conn.AccountName, conn.AccountID)
		return 1
	}
	if conn.RealmName != "" && digest.Identity.RealmName != conn.RealmName {
		fmt.Fprintf(os.Stderr, "witself: agent token belongs to realm %q, not %q\n", digest.Identity.RealmName, conn.RealmName)
		return 1
	}
	if conn.AgentName != "" && digest.Identity.AgentName != conn.AgentName {
		fmt.Fprintf(os.Stderr, "witself: agent token belongs to agent %q, not %q\n", digest.Identity.AgentName, conn.AgentName)
		return 1
	}
	if *jsonOut {
		return printJSON(digest)
	}
	fmt.Printf("agent:\t%s (%s)\n", safeText(digest.Identity.AgentName), digest.Identity.AgentID)
	fmt.Printf("realm:\t%s (%s)\n", safeText(digest.Identity.RealmName), digest.Identity.RealmID)
	fmt.Printf("account:\t%s\n", digest.Identity.AccountID)
	fmt.Printf("facts:\t%d\n", digest.Index.Counts["facts"])
	fmt.Printf("memories:\t%d\n", digest.Index.Counts["memories"])
	for _, fact := range digest.PrimaryFacts {
		value := "<redacted>"
		if !fact.Sensitive && !fact.Redacted {
			if raw, marshalErr := json.Marshal(fact.Value); marshalErr == nil {
				value = string(raw)
			} else {
				value = "<unavailable>"
			}
		}
		fmt.Printf("fact:\t%s\t%s\n", safeText(fact.Name), safeText(value))
	}
	for _, memory := range digest.SalientMemories {
		snippet := "<redacted>"
		if !memory.Sensitive && !memory.Redacted {
			snippet = memory.Snippet
		}
		fmt.Printf("memory:\t%s\t%s\t%.3f\t%s\n",
			memory.ID, safeText(memory.Kind), memory.Salience, safeText(snippet))
	}
	if checkpoint := digest.AvatarCheckpoint; checkpoint != nil {
		state := checkpoint.Status
		if checkpoint.Unavailable {
			state = "unavailable"
		}
		fmt.Printf("avatar:\t%s\tpending=%t\trevision=%d\n",
			safeText(state), checkpoint.Pending, checkpoint.ProfileRevision)
	}
	kinds := "-"
	if len(digest.Index.Kinds) > 0 {
		kinds = strings.Join(digest.Index.Kinds, ",")
	}
	tags := "-"
	if len(digest.Index.Tags) > 0 {
		tags = strings.Join(digest.Index.Tags, ",")
	}
	fmt.Printf("kinds:\t%s\n", safeText(kinds))
	fmt.Printf("tags:\t%s\n", safeText(tags))
	if digest.MemoryCheckpoint != nil {
		if digest.MemoryCheckpoint.Unavailable {
			fmt.Println("memory-checkpoint:\tunavailable")
		} else if digest.MemoryCheckpoint.Pending {
			fmt.Printf("memory-checkpoint:\tpending request=%s generation=%d", digest.MemoryCheckpoint.RequestID, digest.MemoryCheckpoint.RequestGeneration)
			if digest.MemoryCheckpoint.RunID != "" {
				fmt.Printf(" run=%s state=%s", digest.MemoryCheckpoint.RunID, digest.MemoryCheckpoint.RunState)
			}
			fmt.Println()
		} else {
			fmt.Println("memory-checkpoint:\tidle")
		}
	}
	if digest.MessageCheckpoint != nil {
		if digest.MessageCheckpoint.Enabled != nil && !*digest.MessageCheckpoint.Enabled {
			fmt.Println("message-checkpoint:\tdisabled")
		} else if digest.MessageCheckpoint.Unavailable {
			fmt.Println("message-checkpoint:\tunavailable")
		} else if digest.MessageCheckpoint.Pending {
			lanes := make([]string, 0, 4)
			if digest.MessageCheckpoint.MailboxPending {
				lanes = append(lanes, "mailbox")
			}
			if digest.MessageCheckpoint.CandidateOfferPending {
				lanes = append(lanes, "candidate-offer")
			}
			if digest.MessageCheckpoint.CoordinatorSelectionPending {
				lanes = append(lanes, "coordinator-selection")
			}
			if digest.MessageCheckpoint.CandidateAssignmentPending {
				lanes = append(lanes, "candidate-assignment")
			}
			fmt.Printf("message-checkpoint:\tpending lanes=%s\n", safeText(strings.Join(lanes, ",")))
		} else {
			fmt.Println("message-checkpoint:\tidle")
		}
	}
	if digest.Elided {
		fmt.Println("elided:\ttrue")
	}
	return 0
}

func usageCmd(args []string) int {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	realm := fs.String("realm", "", `local realm name (default: WITSELF_REALM or "default")`)
	agent := fs.String("agent", "", "local agent name (default: WITSELF_AGENT)")
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent token")
	sinceRaw := fs.String("since", "30d", "report start (RFC3339 or duration such as 30d or 24h)")
	untilRaw := fs.String("until", "", "report end (RFC3339; default: now)")
	groupBy := fs.String("group-by", "day", "time bucket: hour or day")
	allowTruncation := fs.Bool("allow-truncation", false, "allow partial usage results when the server row cap is exceeded")
	activityReport := fs.Bool("activity", false, "show recorded operations and memory changes (hourly, nonbilling)")
	var dimensions csvListFlag
	fs.Var(&dimensions, "dimension", "usage dimension (repeatable or comma-separated)")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself usage [--account NAME] [--realm NAME] (--agent NAME | --endpoint URL --token-file FILE)")
		return 2
	}
	if *activityReport {
		if len(dimensions) != 0 || *allowTruncation || (flagWasPassed(fs, "group-by") && *groupBy != "hour") {
			fmt.Fprintln(os.Stderr, "witself: --activity uses hourly buckets and does not accept --dimension or --allow-truncation")
			return 2
		}
		*groupBy = "hour"
		if !flagWasPassed(fs, "since") {
			// Let the server anchor its shared 24-bucket window to until.
			*sinceRaw = ""
		}
	}
	now := time.Now().UTC()
	since, err := parseUsageStart(*sinceRaw, now)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --since %v\n", err)
		return 2
	}
	var until time.Time
	if strings.TrimSpace(*untilRaw) != "" {
		until, err = time.Parse(time.RFC3339, strings.TrimSpace(*untilRaw))
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: --until must be RFC3339: %v\n", err)
			return 2
		}
	}
	if *groupBy != "hour" && *groupBy != "day" {
		fmt.Fprintln(os.Stderr, "witself: --group-by must be hour or day")
		return 2
	}

	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *activityReport {
		return printAgentActivity(ctx, conn, since, until, *jsonOut)
	}
	report, err := client.GetUsage(ctx, conn.Endpoint, conn.Token, client.UsageQuery{
		Since: since, Until: until, Bucket: *groupBy, Dimensions: dimensions,
		AllowTruncation: *allowTruncation,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if conn.AccountID != "" && report.AccountID != conn.AccountID {
		fmt.Fprintf(os.Stderr, "witself: agent token belongs to account %s, not local account %s (%s)\n",
			report.AccountID, conn.AccountName, conn.AccountID)
		return 1
	}
	if conn.RealmName != "" && report.RealmName != "" && report.RealmName != conn.RealmName {
		fmt.Fprintf(os.Stderr, "witself: agent token belongs to realm %q, not %q\n", report.RealmName, conn.RealmName)
		return 1
	}
	if conn.AgentName != "" && report.AgentName != "" && report.AgentName != conn.AgentName {
		fmt.Fprintf(os.Stderr, "witself: agent token belongs to agent %q, not %q\n", report.AgentName, conn.AgentName)
		return 1
	}
	if report.Truncated {
		fmt.Fprintln(os.Stderr, "WARNING: truncated: true; usage totals cover returned points only; narrow --since/--until, use a coarser --group-by, or filter --dimension")
	}
	if *jsonOut {
		return printJSON(report)
	}
	if len(report.Points) == 0 {
		fmt.Fprintln(os.Stderr, "no usage")
		return 0
	}
	w, flush := tableWriter("start\tdimension\tquantity\tunit\tevents")
	for _, point := range report.Points {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%d\n",
			point.BucketStart.UTC().Format(time.RFC3339), point.Dimension,
			point.Quantity, point.Unit, point.EventCount)
	}
	flush()
	return 0
}

func parseUsageStart(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC(), nil
	}
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil || days < 1 {
			return time.Time{}, fmt.Errorf("must be RFC3339 or a positive duration such as 30d or 24h")
		}
		return now.Add(-time.Duration(days) * 24 * time.Hour), nil
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 {
		return time.Time{}, fmt.Errorf("must be RFC3339 or a positive duration such as 30d or 24h")
	}
	return now.Add(-duration), nil
}

func factCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself fact status|set|get|list|history|delete|propose|review|candidate|confirm|reject|upcoming|subject ...")
		return 2
	}
	switch args[0] {
	case "status":
		return factStatus(args[1:])
	case "set":
		return factSet(args[1:])
	case "get":
		return factGet(args[1:])
	case "list":
		return factList(args[1:])
	case "history":
		return factHistory(args[1:])
	case "delete":
		return factDelete(args[1:])
	case "propose":
		return factPropose(args[1:])
	case "review":
		return factReview(args[1:])
	case "candidate":
		return factCandidate(args[1:])
	case "confirm", "reject":
		return factCandidateDecision(args[0], args[1:])
	case "upcoming":
		return factUpcoming(args[1:])
	case "subject":
		return factSubjectCmd(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself: unknown fact command %q\n", args[0])
		return 2
	}
}

func factSubjectCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself fact subject set|list|alias ...")
		return 2
	}
	switch args[0] {
	case "set":
		return factSubjectSet(args[1:])
	case "list":
		return factSubjectList(args[1:])
	case "alias":
		return factSubjectAlias(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself: unknown fact subject command %q\n", args[0])
		return 2
	}
}

func factConnectionFlags(fs *flag.FlagSet) (*string, *string, *string, *string, *string) {
	account := accountFlag(fs)
	realm := fs.String("realm", "", `local realm name (default: WITSELF_REALM or "default")`)
	agent := fs.String("agent", "", "local agent name (default: WITSELF_AGENT)")
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent token")
	return account, realm, agent, endpoint, tokenFile
}

func factConfidenceFlag(value float64) (*float64, error) {
	if value == -1 {
		return nil, nil
	}
	if value < 0 || value > 1 {
		return nil, fmt.Errorf("must be between 0 and 1")
	}
	return &value, nil
}

func factTimeFlag(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, fmt.Errorf("must be RFC3339: %w", err)
	}
	parsed = parsed.UTC()
	return &parsed, nil
}

func factSubjectSet(args []string) int {
	fs := flag.NewFlagSet("fact subject set", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	displayName := fs.String("display-name", "", "human-readable subject name")
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: witself fact subject set [flags] CANONICAL_KEY")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	subject, err := client.UpsertFactSubject(ctx, conn.Endpoint, conn.Token, client.UpsertFactSubjectInput{
		CanonicalKey: fs.Arg(0), DisplayName: *displayName,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(subject)
	}
	fmt.Printf("%s\t%s\n", subject.CanonicalKey, subject.DisplayName)
	return 0
}

func factSubjectList(args []string) int {
	fs := flag.NewFlagSet("fact subject list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself fact subject list [flags]")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	subjects, err := client.ListFactSubjects(ctx, conn.Endpoint, conn.Token)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"subjects": subjects})
	}
	w, flush := tableWriter("subject\tdisplay name\taliases")
	for _, subject := range subjects {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", subject.CanonicalKey, tabSafe(subject.DisplayName), tabSafe(strings.Join(subject.Aliases, ", ")))
	}
	flush()
	return 0
}

func factSubjectAlias(args []string) int {
	fs := flag.NewFlagSet("fact subject alias", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: witself fact subject alias [flags] CANONICAL_KEY ALIAS")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	subject, err := client.AddFactSubjectAlias(ctx, conn.Endpoint, conn.Token, client.AddFactSubjectAliasInput{
		CanonicalKey: fs.Arg(0), Alias: fs.Arg(1),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(subject)
	}
	fmt.Printf("%s\t%s\n", subject.CanonicalKey, strings.Join(subject.Aliases, ", "))
	return 0
}

func factSet(args []string) int {
	fs := flag.NewFlagSet("fact set", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	subject := fs.String("subject", "self", "stable subject key")
	valueType := fs.String("type", "", "logical value type (inferred when omitted)")
	recurrence := fs.String("recurrence", "", `recurrence rule; currently "annual" for date values`)
	cardinality := fs.String("cardinality", "one", "one, many, or one_at_a_time")
	sensitive := fs.Bool("sensitive", false, "redact the value in broad listings")
	jsonValue := fs.Bool("json-value", false, "parse VALUE as JSON instead of a string")
	sourceRef := fs.String("source-ref", "", "evidence reference such as a transcript entry")
	confidenceRaw := fs.Float64("confidence", -1, "confidence from 0 to 1")
	observedAtRaw := fs.String("observed-at", "", "observation time in RFC3339")
	validFromRaw := fs.String("valid-from", "", "validity start in RFC3339")
	validUntilRaw := fs.String("valid-until", "", "validity end in RFC3339")
	idempotencyKey := fs.String("idempotency-key", "", "retry key for exactly one logical fact write")
	recreateDeleted := fs.Bool("recreate-deleted", false, "explicitly create a new fact after permanent deletion")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: witself fact set [flags] PREDICATE VALUE")
		return 2
	}
	value := json.RawMessage(nil)
	if *jsonValue {
		value = json.RawMessage(fs.Arg(1))
		if !json.Valid(value) {
			fmt.Fprintln(os.Stderr, "witself: VALUE is not valid JSON")
			return 2
		}
	} else {
		value, _ = json.Marshal(fs.Arg(1))
	}
	confidence, err := factConfidenceFlag(*confidenceRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --confidence %v\n", err)
		return 2
	}
	observedAt, err := factTimeFlag(*observedAtRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --observed-at %v\n", err)
		return 2
	}
	validFrom, err := factTimeFlag(*validFromRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --valid-from %v\n", err)
		return 2
	}
	validUntil, err := factTimeFlag(*validUntilRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --valid-until %v\n", err)
		return 2
	}
	factRetryKey := *idempotencyKey
	if *recreateDeleted && strings.TrimSpace(factRetryKey) == "" {
		factRetryKey, err = id.New("fact_recreate")
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: generate fact recreation retry key: %v\n", err)
			return 1
		}
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	factInput := client.SetFactInput{
		Subject: *subject, Predicate: fs.Arg(0), ValueType: *valueType, Value: value,
		Recurrence:  *recurrence,
		Cardinality: *cardinality, Sensitive: *sensitive, SourceRef: *sourceRef,
		Confidence: confidence, ValidFrom: validFrom, ValidUntil: validUntil,
		RecreateDeleted: *recreateDeleted, IdempotencyKey: factRetryKey,
	}
	if observedAt != nil {
		factInput.ObservedAt = *observedAt
	}
	fact, err := client.SetFact(ctx, conn.Endpoint, conn.Token, factInput)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(fact)
	}
	fmt.Printf("%s\t%s\t%s\n", fact.Subject, fact.Predicate, string(fact.Value))
	return 0
}

func factGet(args []string) int {
	fs := flag.NewFlagSet("fact get", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	subject := fs.String("subject", "self", "stable subject key")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: witself fact get [flags] PREDICATE")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	fact, err := client.GetFact(ctx, conn.Endpoint, conn.Token, *subject, fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(fact)
	}
	fmt.Println(string(fact.Value))
	return 0
}

func factList(args []string) int {
	fs := flag.NewFlagSet("fact list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	subject := fs.String("subject", "", "filter by stable subject key")
	category := fs.String("category", "", "filter by predicate namespace")
	limit := fs.Int("limit", 100, "maximum facts to return")
	includeSensitive := fs.Bool("include-sensitive", false, "include sensitive values")
	sortUsage := fs.Bool("sort-usage", false, "order by most-used facts")
	unused := fs.Bool("unused", false, "show only facts never returned")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself fact list [flags]")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	facts, err := client.ListFacts(ctx, conn.Endpoint, conn.Token, client.FactListOptions{
		Subject: *subject, PredicatePrefix: *category, Limit: *limit, IncludeSensitive: *includeSensitive, OrderByUsage: *sortUsage, UnusedOnly: *unused,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"facts": facts})
	}
	if len(facts) == 0 {
		fmt.Fprintln(os.Stderr, "no facts")
		return 0
	}
	w, flush := tableWriter("subject\tpredicate\tvalue\ttype\trecurrence\tsource\tuses\tlast used\tupdated")
	for _, fact := range facts {
		value := string(fact.Value)
		if fact.Sensitive && value == "null" {
			value = "[redacted]"
		}
		lastUsed := ""
		if fact.LastUsedAt != nil {
			lastUsed = fact.LastUsedAt.UTC().Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", fact.Subject, fact.Predicate,
			tabSafe(value), fact.ValueType, fact.Recurrence, fact.SourceKind, fact.UsageCount, lastUsed,
			fact.UpdatedAt.UTC().Format(time.RFC3339))
	}
	flush()
	return 0
}

func factHistory(args []string) int {
	fs := flag.NewFlagSet("fact history", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: witself fact history [flags] FACT_ID")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	history, err := client.GetFactHistoryPage(ctx, conn.Endpoint, conn.Token, fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(history)
	}
	if history.Truncated {
		fmt.Fprintln(os.Stderr, "History truncated: showing the newest 1,000 assertions.")
	}
	w, flush := tableWriter("created\tvalue\ttype\trecurrence\tsource\tsupersedes")
	for _, assertion := range history.Assertions {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", assertion.CreatedAt.UTC().Format(time.RFC3339),
			tabSafe(string(assertion.Value)), assertion.ValueType, assertion.Recurrence, assertion.SourceKind, assertion.SupersedesID)
	}
	flush()
	return 0
}

func factDelete(args []string) int {
	fs := flag.NewFlagSet("fact delete", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	subject := fs.String("subject", "self", "stable subject key")
	dryRun := fs.Bool("dry-run", false, "preview value-free permanent deletion impact without changing data")
	yes := fs.Bool("yes", false, "confirm permanent deletion with no undo")
	factID := fs.String("fact-id", "", "exact fact id for guarded apply or replay")
	expectedAssertionID := fs.String("expected-assertion-id", "", "exact resolved assertion id captured from preview")
	expectedCandidateRevision := fs.String("expected-candidate-revision", "", "exact candidate-set revision captured from preview")
	idempotencyKey := fs.String("idempotency-key", "", "retry key for exactly one logical permanent deletion")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	exactMode, subjectWasSet, retryKeyWasSet := false, false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "fact-id", "expected-assertion-id", "expected-candidate-revision":
			exactMode = true
		case "subject":
			subjectWasSet = true
		case "idempotency-key":
			retryKeyWasSet = true
		}
	})
	if fs.NArg() == 0 && retryKeyWasSet {
		exactMode = true
	}
	if exactMode {
		if *dryRun {
			fmt.Fprintln(os.Stderr, "witself: --dry-run cannot be combined with exact guarded fact deletion")
			return 2
		}
		if fs.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "witself: exact guarded fact deletion does not accept a positional PREDICATE")
			return 2
		}
		if subjectWasSet {
			fmt.Fprintln(os.Stderr, "witself: --subject cannot be combined with exact guarded fact deletion")
			return 2
		}
		if !*yes {
			fmt.Fprintln(os.Stderr, "witself: fact deletion is permanent and cannot be undone; exact guarded apply or replay requires --yes")
			return 2
		}
		exactFactID := strings.TrimSpace(*factID)
		exactAssertionID := strings.TrimSpace(*expectedAssertionID)
		exactCandidateRevision := strings.TrimSpace(*expectedCandidateRevision)
		exactRetryKey := strings.TrimSpace(*idempotencyKey)
		if exactFactID == "" || exactAssertionID == "" || exactCandidateRevision == "" || exactRetryKey == "" {
			fmt.Fprintln(os.Stderr, "witself: exact guarded apply or replay requires --fact-id, --expected-assertion-id, --expected-candidate-revision, and --idempotency-key")
			return 2
		}
		if !factCandidateRevisionPattern.MatchString(exactCandidateRevision) {
			fmt.Fprintln(os.Stderr, "witself: --expected-candidate-revision must be exactly 64 lowercase hexadecimal characters")
			return 2
		}
		ctx := context.Background()
		conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		receipt, err := client.DeleteFact(ctx, conn.Endpoint, conn.Token, client.DeleteFactInput{
			FactID:                      exactFactID,
			ExpectedResolvedAssertionID: exactAssertionID,
			ExpectedCandidateRevision:   exactCandidateRevision,
			IdempotencyKey:              exactRetryKey,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: apply or replay permanent fact deletion: %v\n", err)
			return 1
		}
		if err := validateAppliedFactDeletionReceipt(*receipt, exactFactID, exactAssertionID, exactCandidateRevision); err != nil {
			fmt.Fprintf(os.Stderr, "witself: apply or replay permanent fact deletion: %v\n", err)
			return 1
		}
		return printFactDeletionReceipt(*receipt, false, *jsonOut)
	}
	if fs.NArg() != 1 {
		factDeleteUsage()
		return 2
	}
	factSubject := strings.TrimSpace(*subject)
	predicate := strings.TrimSpace(fs.Arg(0))
	if factSubject == "" || predicate == "" {
		fmt.Fprintln(os.Stderr, "witself: --subject and PREDICATE must not be empty")
		return 2
	}
	if !*dryRun && !*yes {
		fmt.Fprintln(os.Stderr, "witself: fact deletion is permanent and cannot be undone; re-run with --yes, or use --dry-run for a value-free preview")
		return 2
	}

	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	preview, err := client.PreviewDeleteFactByAddress(ctx, conn.Endpoint, conn.Token, factSubject, predicate)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: preview permanent fact deletion: %v\n", err)
		return 1
	}
	if err := validateFactDeletionPreview(*preview, factSubject, predicate); err != nil {
		fmt.Fprintf(os.Stderr, "witself: preview permanent fact deletion: %v\n", err)
		return 1
	}
	if *dryRun {
		return printFactDeletionReceipt(*preview, true, *jsonOut)
	}

	retryKey := strings.TrimSpace(*idempotencyKey)
	if retryKey == "" {
		retryKey, err = id.New("fact_delete")
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: generate deletion retry key: %v\n", err)
			return 1
		}
	}
	receipt, err := client.DeleteFact(ctx, conn.Endpoint, conn.Token, client.DeleteFactInput{
		FactID:                      preview.FactID,
		ExpectedResolvedAssertionID: preview.ResolvedAssertionID,
		ExpectedCandidateRevision:   preview.CandidateRevision,
		IdempotencyKey:              retryKey,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: permanently delete fact: %v\n", err)
		printFactDeletionReplayCommand(*account, *realm, *agent, *endpoint, *tokenFile, preview, retryKey)
		return 1
	}
	if err := validateAppliedFactDeletionReceipt(*receipt, preview.FactID, preview.ResolvedAssertionID, preview.CandidateRevision); err != nil ||
		receipt.Subject != preview.Subject || receipt.Predicate != preview.Predicate {
		fmt.Fprintln(os.Stderr, "witself: permanent fact deletion returned an inconsistent receipt")
		printFactDeletionReplayCommand(*account, *realm, *agent, *endpoint, *tokenFile, preview, retryKey)
		return 1
	}
	return printFactDeletionReceipt(*receipt, false, *jsonOut)
}

func validateAppliedFactDeletionReceipt(receipt client.FactDeletionReceipt, factID, expectedAssertionID, expectedCandidateRevision string) error {
	if !receipt.Applied || receipt.ReceiptID == "" || receipt.DeletionState != "deleted" ||
		receipt.FactID != factID || receipt.ResolvedAssertionID != expectedAssertionID || receipt.CandidateRevision != expectedCandidateRevision {
		return fmt.Errorf("permanent fact deletion returned an inconsistent receipt")
	}
	return nil
}

func factDeleteUsage() {
	fmt.Fprintln(os.Stderr, "usage: witself fact delete [--subject self] [--dry-run] [--yes] [--idempotency-key KEY] PREDICATE")
	fmt.Fprintln(os.Stderr, "       witself fact delete --yes --fact-id FACT_ID --expected-assertion-id ASSERTION_ID --expected-candidate-revision REVISION --idempotency-key KEY")
}

func factDeletionReplayCommand(account, realm, agent, endpoint, tokenFile, factID, assertionID, candidateRevision, retryKey string) string {
	args := []string{"witself", "fact", "delete"}
	for _, option := range []struct {
		name  string
		value string
	}{
		{name: "--account", value: account},
		{name: "--realm", value: realm},
		{name: "--agent", value: agent},
		{name: "--endpoint", value: endpoint},
		{name: "--token-file", value: tokenFile},
	} {
		if strings.TrimSpace(option.value) != "" {
			args = append(args, option.name, quoteFactDeletionReplayArg(option.value))
		}
	}
	args = append(args,
		"--yes",
		"--fact-id", quoteFactDeletionReplayArg(factID),
		"--expected-assertion-id", quoteFactDeletionReplayArg(assertionID),
		"--expected-candidate-revision", quoteFactDeletionReplayArg(candidateRevision),
		"--idempotency-key", quoteFactDeletionReplayArg(retryKey),
	)
	return strings.Join(args, " ")
}

func printFactDeletionReplayCommand(account, realm, agent, endpoint, tokenFile string, preview *client.FactDeletionReceipt, retryKey string) {
	fmt.Fprintf(os.Stderr, "witself: exact value-free replay command:\n  %s\n", factDeletionReplayCommand(
		account, realm, agent, endpoint, tokenFile,
		preview.FactID, preview.ResolvedAssertionID, preview.CandidateRevision, retryKey,
	))
}

func quoteFactDeletionReplayArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func validateFactDeletionPreview(preview client.FactDeletionReceipt, _ string, predicate string) error {
	if preview.Applied {
		return fmt.Errorf("server marked a dry-run preview as applied")
	}
	if preview.ReceiptID != "" {
		return fmt.Errorf("server returned an apply receipt id during dry-run preview")
	}
	if preview.DeletionState != "active" {
		return fmt.Errorf("server returned deletion state %q for an active-fact preview", preview.DeletionState)
	}
	if preview.FactID == "" || preview.ResolvedAssertionID == "" || !factCandidateRevisionPattern.MatchString(preview.CandidateRevision) {
		return fmt.Errorf("server omitted deletion concurrency fields")
	}
	if preview.Subject == "" || preview.Predicate != predicate {
		return fmt.Errorf("server returned a different fact address")
	}
	return nil
}

func printFactDeletionReceipt(receipt client.FactDeletionReceipt, dryRun, jsonOut bool) int {
	if jsonOut {
		return printJSON(map[string]any{"deletion": receipt})
	}
	action := "would permanently delete"
	if !dryRun {
		fmt.Printf("permanently deleted\treceipt=%s\tfact=%s\tassertion=%s\tcandidate-revision=%s\tsubject=%s\tpredicate=%s\tsensitive=%t\tassertions=%d\tcandidates=%d\tuses=%d\treplayed=%t\n",
			receipt.ReceiptID, receipt.FactID, receipt.ResolvedAssertionID, receipt.CandidateRevision, receipt.Subject, receipt.Predicate, receipt.Sensitive,
			receipt.AssertionCount, receipt.CandidateCount, receipt.UsageCount, receipt.Replayed)
		return 0
	}
	fmt.Printf("%s\tfact=%s\tassertion=%s\tcandidate-revision=%s\tsubject=%s\tpredicate=%s\tsensitive=%t\tassertions=%d\tcandidates=%d\tuses=%d\n",
		action, receipt.FactID, receipt.ResolvedAssertionID, receipt.CandidateRevision, receipt.Subject, receipt.Predicate, receipt.Sensitive,
		receipt.AssertionCount, receipt.CandidateCount, receipt.UsageCount)
	return 0
}

func factPropose(args []string) int {
	fs := flag.NewFlagSet("fact propose", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	subject := fs.String("subject", "self", "stable subject key")
	valueType := fs.String("type", "", "logical value type (inferred when omitted)")
	recurrence := fs.String("recurrence", "", `recurrence rule; currently "annual" for date values`)
	cardinality := fs.String("cardinality", "one", "one, many, or one_at_a_time")
	reason := fs.String("reason", "", "why this may be durable")
	sensitive := fs.Bool("sensitive", false, "redact in inventory")
	jsonValue := fs.Bool("json-value", false, "parse VALUE as JSON instead of a string")
	sourceRef := fs.String("source-ref", "", "evidence reference such as a transcript entry")
	confidenceRaw := fs.Float64("confidence", -1, "confidence from 0 to 1")
	observedAtRaw := fs.String("observed-at", "", "observation time in RFC3339")
	validFromRaw := fs.String("valid-from", "", "validity start in RFC3339")
	validUntilRaw := fs.String("valid-until", "", "validity end in RFC3339")
	idempotencyKey := fs.String("idempotency-key", "", "retry key for exactly one logical proposal")
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: witself fact propose [flags] PREDICATE VALUE")
		return 2
	}
	var raw json.RawMessage
	if *jsonValue {
		raw = json.RawMessage(fs.Arg(1))
		if !json.Valid(raw) {
			fmt.Fprintln(os.Stderr, "witself: VALUE is not valid JSON")
			return 2
		}
	} else {
		raw, _ = json.Marshal(fs.Arg(1))
	}
	confidence, err := factConfidenceFlag(*confidenceRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --confidence %v\n", err)
		return 2
	}
	observedAt, err := factTimeFlag(*observedAtRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --observed-at %v\n", err)
		return 2
	}
	validFrom, err := factTimeFlag(*validFromRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --valid-from %v\n", err)
		return 2
	}
	validUntil, err := factTimeFlag(*validUntilRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: --valid-until %v\n", err)
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	factInput := client.SetFactInput{
		Subject: *subject, Predicate: fs.Arg(0), ValueType: *valueType, Value: raw,
		Recurrence:  *recurrence,
		Cardinality: *cardinality, Sensitive: *sensitive, SourceRef: *sourceRef,
		Confidence: confidence, ValidFrom: validFrom, ValidUntil: validUntil,
		IdempotencyKey: *idempotencyKey,
	}
	if observedAt != nil {
		factInput.ObservedAt = *observedAt
	}
	c, err := client.ProposeFact(ctx, conn.Endpoint, conn.Token, client.ProposeFactInput{SetFactInput: factInput, Reason: *reason})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(c)
	}
	fmt.Printf("%s\t%s\n", c.ID, c.Status)
	return 0
}

func factReview(args []string) int {
	fs := flag.NewFlagSet("fact review", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	status := fs.String("status", "open", "open, pending, conflict, confirmed, or rejected")
	limit := fs.Int("limit", 100, "maximum candidates to return, from 1 to 500")
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: witself fact review [flags]")
		return 2
	}
	if *limit < 1 || *limit > 500 {
		fmt.Fprintln(os.Stderr, "witself: --limit must be between 1 and 500")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	rows, err := client.ListFactCandidatesWithOptions(ctx, conn.Endpoint, conn.Token, client.FactCandidateListOptions{
		Status: *status,
		Limit:  *limit,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"candidates": rows})
	}
	w, flush := tableWriter("id\tstatus\tsubject\tpredicate\tvalue\tsensitive\tconflict")
	for _, c := range rows {
		value := string(c.Value)
		if c.Sensitive && value == "null" {
			value = "[redacted]"
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%t\t%s\n", c.ID, c.Status, c.Subject, c.Predicate, tabSafe(value), c.Sensitive, c.ConflictFactID)
	}
	flush()
	return 0
}

func factCandidate(args []string) int {
	fs := flag.NewFlagSet("fact candidate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: witself fact candidate [flags] CANDIDATE_ID")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	candidate, err := client.GetFactCandidate(ctx, conn.Endpoint, conn.Token, fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(candidate)
	}
	w, flush := tableWriter("id\tstatus\tsubject\tpredicate\tvalue\ttype\trecurrence\tsensitive\tsource\tconfidence\tobserved\tproposed\tconflict")
	_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\t%g\t%s\t%s\t%s\n",
		candidate.ID, candidate.Status, candidate.Subject, candidate.Predicate,
		tabSafe(string(candidate.Value)), candidate.ValueType, candidate.Recurrence,
		candidate.Sensitive, tabSafe(candidate.SourceRef), candidate.Confidence,
		candidate.ObservedAt.UTC().Format(time.RFC3339), candidate.ProposedAt.UTC().Format(time.RFC3339),
		candidate.ConflictFactID)
	flush()
	return 0
}

func factCandidateDecision(action string, args []string) int {
	fs := flag.NewFlagSet("fact "+action, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	idempotencyKey := fs.String("idempotency-key", "", "retry key for exactly one logical candidate decision")
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintf(os.Stderr, "usage: witself fact %s CANDIDATE_ID\n", action)
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if action == "confirm" {
		out, err := client.ConfirmFactCandidateWithIdempotency(ctx, conn.Endpoint, conn.Token, fs.Arg(0), *idempotencyKey)
		if err != nil {
			fmt.Fprintf(os.Stderr, "witself: %v\n", err)
			return 1
		}
		if *jsonOut {
			return printJSON(out)
		}
		fmt.Printf("confirmed %s as %s\n", fs.Arg(0), out.ID)
		return 0
	}
	out, err := client.RejectFactCandidateWithIdempotency(ctx, conn.Endpoint, conn.Token, fs.Arg(0), *idempotencyKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(out)
	}
	fmt.Printf("rejected %s\n", out.ID)
	return 0
}

func factUpcoming(args []string) int {
	fs := flag.NewFlagSet("fact upcoming", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account, realm, agent, endpoint, tokenFile := factConnectionFlags(fs)
	days := fs.Int("days", 30, "future window in days")
	timezone := fs.String("timezone", "", "IANA timezone")
	includeSensitive := fs.Bool("include-sensitive", false, "include sensitive dates and datetimes")
	jsonOut := jsonFlag(fs)
	if fs.Parse(args) != nil {
		return 2
	}
	if *days < 1 {
		fmt.Fprintln(os.Stderr, "witself: --days must be positive")
		return 2
	}
	ctx := context.Background()
	conn, err := connectAgent(ctx, *account, *realm, *agent, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	from := time.Now().UTC()
	rows, err := client.UpcomingFactsWithOptions(ctx, conn.Endpoint, conn.Token, client.FactUpcomingOptions{
		From: from, Until: from.Add(time.Duration(*days) * 24 * time.Hour),
		Timezone: *timezone, IncludeSensitive: *includeSensitive,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"occurrences": rows})
	}
	w, flush := tableWriter("when\tsubject\tpredicate\tvalue")
	for _, row := range rows {
		when := row.OccursOn
		if row.OccursAt != nil {
			when = row.OccursAt.Format(time.RFC3339)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", when, row.Fact.Subject, row.Fact.Predicate, tabSafe(string(row.Fact.Value)))
	}
	flush()
	return 0
}

func transcriptCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: witself transcript create|append|list|show|tail|redact|hook|flush|fence|status ...")
		return 2
	}
	switch args[0] {
	case "create":
		return transcriptCreate(args[1:])
	case "append":
		return transcriptAppend(args[1:])
	case "list":
		return transcriptList(args[1:])
	case "show":
		return transcriptShow(args[1:])
	case "tail":
		return transcriptTail(args[1:])
	case "redact":
		return transcriptRedact(args[1:])
	case "hook":
		return transcriptHook(args[1:])
	case "flush":
		return transcriptFlush(args[1:])
	case "fence":
		return transcriptFence(args[1:])
	case "status":
		return transcriptStatus(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "witself transcript: unknown subcommand %q\n", args[0])
		return 2
	}
}

func transcriptCreate(args []string) int {
	fs := flag.NewFlagSet("transcript create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent token")
	title := fs.String("title", "", "short transcript title")
	externalID := fs.String("external-id", "", "runtime/vendor conversation id")
	metadataFile := fs.String("metadata-file", "", "file containing a small JSON object")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	metadata, err := readJSONFile(*metadataFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connectDomain(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	tr, err := client.CreateTranscript(ctx, ep, tok, client.CreateTranscriptInput{
		ExternalID: *externalID,
		Title:      *title,
		Metadata:   metadata,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"transcript": tr})
	}
	fmt.Printf("%s\t%s\n", tr.ID, tabSafe(safeText(tr.Title)))
	return 0
}

func transcriptAppend(args []string) int {
	transcriptID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		transcriptID = strings.TrimSpace(args[0])
		args = args[1:]
	}
	fs := flag.NewFlagSet("transcript append", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent token")
	role := fs.String("role", "", "user|assistant|system|tool (required)")
	body := fs.String("body", "", "visible entry text")
	bodyFile := fs.String("body-file", "", "read visible text from FILE ('-' means stdin)")
	stdin := fs.Bool("stdin", false, "read visible text from stdin")
	payloadFile := fs.String("payload-file", "", "file containing a small JSON object")
	externalID := fs.String("external-id", "", "runtime/vendor message id for idempotency")
	model := fs.String("model", "", "optional model/version label")
	replyTo := fs.String("reply-to", "", "earlier entry id in this transcript")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if transcriptID == "" {
		transcriptID = strings.TrimSpace(fs.Arg(0))
	}
	if transcriptID == "" || strings.TrimSpace(*role) == "" {
		fmt.Fprintln(os.Stderr, "usage: witself transcript append TRANSCRIPT_ID --role user|assistant|system|tool (--body TEXT|--body-file FILE|--stdin|--payload-file FILE)")
		return 2
	}
	text, err := readBodyFromFlags(*body, *bodyFile, *stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	payload, err := readJSONFile(*payloadFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	if text == "" && len(payload) == 0 {
		fmt.Fprintln(os.Stderr, "witself: --body/--body-file/--stdin or --payload-file is required")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connectDomain(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	entry, err := client.AppendTranscriptEntry(ctx, ep, tok, transcriptID, client.AppendTranscriptEntryInput{
		ExternalID:     *externalID,
		Role:           *role,
		Body:           text,
		Payload:        payload,
		Model:          *model,
		ReplyToEntryID: *replyTo,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"entry": entry})
	}
	fmt.Printf("%d\t%s\t%s\n", entry.Sequence, entry.Role, entry.ID)
	return 0
}

func transcriptList(args []string) int {
	fs := flag.NewFlagSet("transcript list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent or operator token")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connectDomain(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	transcripts, err := client.ListTranscripts(ctx, ep, tok)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(map[string]any{"transcripts": transcripts})
	}
	if len(transcripts) == 0 {
		fmt.Fprintln(os.Stderr, "no transcripts")
		return 0
	}
	w, flush := tableWriter("updated\tid\tagent\ttitle")
	for _, tr := range transcripts {
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
			formatTime(tr.UpdatedAt), tr.ID, tr.OwnerAgentID, tabSafe(safeText(tr.Title)))
	}
	flush()
	return 0
}

func transcriptShow(args []string) int {
	transcriptID := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		transcriptID = strings.TrimSpace(args[0])
		args = args[1:]
	}
	fs := flag.NewFlagSet("transcript show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := accountFlag(fs)
	endpoint := fs.String("endpoint", "", "witself-server endpoint URL")
	tokenFile := fs.String("token-file", "", "file containing an agent or operator token")
	jsonOut := jsonFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if transcriptID == "" {
		transcriptID = strings.TrimSpace(fs.Arg(0))
	}
	if transcriptID == "" {
		fmt.Fprintln(os.Stderr, "usage: witself transcript show TRANSCRIPT_ID")
		return 2
	}
	ctx := context.Background()
	ep, tok, err := connectDomain(ctx, *account, *endpoint, *tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	detail, err := client.GetTranscript(ctx, ep, tok, transcriptID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(detail)
	}
	fmt.Printf("transcript %s", detail.Transcript.ID)
	if detail.Transcript.Title != "" {
		fmt.Printf(" - %s", safeText(detail.Transcript.Title))
	}
	fmt.Printf("\nagent: %s\ncreated: %s\n\n", detail.Transcript.OwnerAgentID, formatTime(detail.Transcript.CreatedAt))
	for _, entry := range detail.Entries {
		fmt.Printf("--- %d  %s  %s  %s ---\n", entry.Sequence, entry.Role, entry.ID, formatTime(entry.CreatedAt))
		if entry.Body != "" {
			fmt.Printf("%s\n", safeText(entry.Body))
		}
		if len(entry.Payload) > 0 && string(entry.Payload) != "null" {
			fmt.Printf("payload: %s\n", safeText(string(entry.Payload)))
		}
		fmt.Println()
	}
	return 0
}

func readJSONFile(path string) (json.RawMessage, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read JSON file: %w", err)
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("%s does not contain valid JSON", path)
	}
	return json.RawMessage(raw), nil
}

func usage(w io.Writer) {
	cliout.Line(w, "witself — the Witself CLI (alias: ws)")
	cliout.Line(w)
	cliout.Line(w, "Usage:")
	cliout.Line(w, "  witself version              Print version information")
	cliout.Line(w, "  witself update [--check]     Update this program to the newest release")
	cliout.Line(w, "  witself gen-bootstrap-token  Generate an operator bootstrap token")
	cliout.Line(w, "  witself auth login           Exchange a bootstrap token for an operator token")
	cliout.Line(w, "  witself account create       Create a Witself Cloud account")
	cliout.Line(w, "  witself account adopt        Bind an existing account (id + token) to a local name")
	cliout.Line(w, "  witself account list         List this machine's local account names")
	cliout.Line(w, "  witself account status       Show an account's lifecycle status")
	cliout.Line(w, "  witself account placement    Show or change account cell-placement policy")
	cliout.Line(w, "  witself account route        Show, set, or clear a local connection route")
	cliout.Line(w, "  witself account recover      Email a recovery code, redeem it for a fresh owner token")
	cliout.Line(w, "  witself account change-email Move the account to a new address (code-confirmed)")
	cliout.Line(w, "  witself account change-display-name  Rename the account (owner only)")
	cliout.Line(w, "  witself account suspend      Freeze every write on the account (owner only)")
	cliout.Line(w, "  witself account resume       Un-freeze an owner-suspended account")
	cliout.Line(w, "  witself account resend-verification  Email a fresh verification link")
	cliout.Line(w, "  witself account close        Permanently close an account (owner only)")
	cliout.Line(w, "  witself account forget       Remove a local account binding (server untouched)")
	cliout.Line(w, "  witself realm create|list|delete|email-alias")
	cliout.Line(w, "  witself agent create|list|peers|delete")
	cliout.Line(w, "  witself plan list|status|upgrade|downgrade|cancel  Inspect catalog and effective account policy")
	cliout.Line(w, "  witself legal [DOCUMENT]    Read the published legal documents and versions")
	cliout.Line(w, "  witself export              Download and verify a self-service account archive")
	cliout.Line(w, "  witself billing show|invoices|payments|portal|setup  Inspect provider billing and open hosted flows")
	cliout.Line(w, "  witself operator list|create|delete")
	cliout.Line(w, "  witself token create|revoke  Mint or revoke agent/operator tokens")
	cliout.Line(w, "  witself self show|card       Show the self digest or bounded visual identity card")
	cliout.Line(w, "  witself usage                Show token-bound agent usage over time")
	cliout.Line(w, "  witself fact status|set|get|list|history|delete  Inspect capacity; store, review, and permanently delete durable facts")
	cliout.Line(w, "  witself password generate    Generate a password locally with cryptographic randomness")
	cliout.Line(w, "  witself vault key init|status|enroll|recovery|rotate|rotation  Manage client-held key custody")
	cliout.Line(w, "  witself secret create|status|list|search|show|reveal|archive|restore|delete  Manage agent-owned structured secrets")
	cliout.Line(w, "  witself totp show|code       Inspect TOTP metadata or generate a code locally")
	cliout.Line(w, "  witself fact delete --yes --fact-id ID --expected-assertion-id ID --expected-candidate-revision REVISION --idempotency-key KEY  Replay an exact deletion")
	cliout.Line(w, "  witself memory capture|show|list|recall|history|adjust|forget|restore|reactivate|evidence|curate  Manage narrative memories")
	cliout.Line(w, "  witself avatar show|history|version|style|propose|activate|rollback|reset|generation|operator  Manage versioned agent avatars")
	cliout.Line(w, "  witself transcript create|append|list|show|tail|redact  Record, retrieve, and redact AI interactions")
	cliout.Line(w, "  witself message send|reply|list|listen|read|ack|claim|renew|release|complete|request  Exchange and process durable realm-local agent messages")
	cliout.Line(w, "  witself email status|address|list|listen|read|code-candidates|code-consumed|ack|claim|renew|release|complete|operator  Inspect and process receive-only agent email")
	cliout.Line(w, "  witself integrations [--json]  Show supported AI runtimes and installation status")
	cliout.Line(w, "  witself integration status --runtime RUNTIME  Show recent local hydration evidence")
	cliout.Line(w, "  witself email-domain request|list  Request and inspect organization-owned inbound email domains")
	cliout.Line(w, "  witself install RUNTIME[,RUNTIME...]|all  Install runtime memory and MCP integration")
	cliout.Line(w, "  witself uninstall RUNTIME[,RUNTIME...]|all  Remove runtime integration (preserves data)")
	cliout.Line(w, "  witself mcp serve             Serve Witself tools over local stdio MCP")
	cliout.Line(w, "  witself dashboard serve|status|stop  Serve a local content-read-only Agent Console, list registered ones, or stop one")
	cliout.Line(w, "  witself dashboard open [--print-url]  Verify and open a running console, or deliberately print its private opening URL")
	cliout.Line(w, "  witself tui [--agent NAME] [--demo]  Open the native agent terminal workspace")
	cliout.Line(w, "  witself local checkpoint create|inspect|delete|repair-journal  Opt-in cold local-cell checkpoints (--checkpoint-mode=cold-v1); not restore-verified")
	cliout.Line(w, "  witself help                 Show this help")
	cliout.Line(w)
	cliout.Line(w, "Cloud commands take --account NAME (a local account name; when omitted,")
	cliout.Line(w, `WITSELF_ACCOUNT or "default"). Self-hosted: --endpoint URL --token-file FILE.`)
}
