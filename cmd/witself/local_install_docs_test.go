package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
)

func installGuide(t *testing.T, start, end string) string {
	t.Helper()
	raw, err := os.ReadFile(commandSurfaceDoc)
	liMust(t, err)
	_, section, found := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), start)
	section, _, ended := strings.Cut(section, end)
	if !found || !ended {
		t.Fatalf("cannot locate guide section %q", start)
	}
	return section
}

// Keep the examples and the table in sync in both directions. Never pass
// Markdown to a shell, even for the assignment containing a command.
func installExamples(t *testing.T, guide string) []string {
	t.Helper()
	var lines []string
	fenced := false
	for line := range strings.SplitSeq(guide, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
		} else if fenced && (strings.Contains(line, "witself ") || strings.HasPrefix(line, "agent_file=")) {
			lines = append(lines, line)
		}
	}
	if fenced {
		t.Fatal("unclosed example block")
	}
	return lines
}

func TestLocalInstallExamples(t *testing.T) {
	liSetup(t)
	for _, key := range []string{"WITSELF_ENDPOINT", "WITSELF_TOKEN_FILE", "WITSELF_TOKEN", "WITSELF_REALM", "WITSELF_AGENT"} {
		t.Setenv(key, "")
	}
	// Use only the fixed examples below. Never execute Markdown as shell input.
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := liAgent
		if r.URL.Path == "/v1/realms" {
			want = liOperator
		}
		if r.Header.Get("Authorization") != "Bearer "+want {
			t.Error("wrong sign-in for example")
		}
		select {
		case requests <- r.URL.Path:
		default:
			t.Error("unexpected extra request")
		}
		_, _ = io.WriteString(w, `{"identity":{"account_id":"`+liAccount+`","realm_name":"default","agent_name":"default"},"transcript":{"id":"trn_example"}}`)
	}))
	defer server.Close()
	account := local.Account{ID: liAccount, Route: &local.Route{Kind: "local", Endpoint: server.URL}}
	liMust(t, local.SaveLocalSignIn("lab", account, liOperator, liAgent))
	file, err := local.AgentTokenPath("lab", "default", "default")
	liMust(t, err)
	install := installGuide(t, "### `witself local install`", "### `witself local status`")
	facts := installGuide(t, "### `witself fact set NAME VALUE`", "### `witself fact delete PREDICATE`")
	lines := installExamples(t, install)
	const prefix = `agent_file="${WITSELF_HOME:-$HOME/.witself}/`
	var assignment string
	for _, line := range lines {
		if suffix, ok := strings.CutPrefix(line, prefix); ok {
			path, quoted := strings.CutSuffix(suffix, `"`)
			if !quoted || filepath.FromSlash(os.Getenv("WITSELF_HOME")+"/"+path) != file {
				t.Fatal("documented agent_file differs from AgentTokenPath")
			}
			assignment = line
		}
	}
	if assignment == "" {
		t.Fatal("missing default agent file")
	}
	expected := make(map[string][]string)
	word := regexp.MustCompile(`"[^"]*"|\S+`)
	for _, tc := range []struct{ guide, path, example string }{
		{install, "realms", "realm list --account lab"},
		{install, "self", "self show --account lab --agent default"},
		{install, "facts", "fact set --account lab --agent default --type string project/name Orchard"},
		{install, "facts", "fact get --account lab --agent default project/name"},
		{install, "memories", `memory capture --account lab --agent default --idempotency-key orchard-first-run --evidence-unavailable-reason not_recorded --content "Orchard uses the local cell."`},
		{install, "memories:recall", "memory recall --account lab --agent default Orchard"},
		{install, "transcripts", `transcript create --account lab --token-file "$agent_file" --title Orchard`},
		{install, "transcripts/trn_example/entries", `transcript append --account lab --token-file "$agent_file" --role user --body "Check the orchard." "$transcript_id"`},
		{facts, "facts", `fact set --account lab --agent default display-name "Browser Agent"`},
		{facts, "facts", "fact set --account lab --agent default --type email email builder@example.com"},
		{facts, "facts", "fact set --account lab --agent default --type string aws/account-id 123456789012"},
		{facts, "facts", "fact get --account lab --agent default email"},
		{facts, "facts", "fact get --account lab --agent default --json aws/account-id"},
		{facts, "facts", "fact list --account lab --agent default"},
		{facts, "facts", "fact list --account lab --agent default --category aws --limit 10"},
	} {
		line := "witself " + tc.example
		if tc.path == "transcripts" {
			expected[tc.guide] = append(expected[tc.guide], assignment)
			line = "transcript_id=$(" + line + " | cut -f1)"
		}
		expected[tc.guide] = append(expected[tc.guide], line)
		args := word.FindAllString(tc.example, -1)
		for i, arg := range args {
			switch arg {
			case `"$agent_file"`:
				args[i] = file
			case `"$transcript_id"`:
				args[i] = "trn_example"
			default:
				args[i] = strings.Trim(arg, `"`)
			}
		}
		out, _, code := capturePlanCLI(t, func() int { return run(args) })
		if code != 0 || tc.path == "transcripts" && !strings.HasPrefix(out, "trn_example\t") {
			t.Fatalf("%s %s example failed", args[0], args[1])
		}
		select {
		case path := <-requests:
			if path != "/v1/"+tc.path {
				t.Errorf("unexpected route for %s %s", args[0], args[1])
			}
		default:
			t.Errorf("no request for %s %s", args[0], args[1])
		}
	}
	if !slices.Equal(lines, expected[install]) || !slices.Equal(installExamples(t, facts), expected[facts]) {
		t.Fatal("fenced examples differ from the tested commands")
	}
}

func TestLocalInstallGuide(t *testing.T) {
	for _, tc := range []struct {
		start, end string
		phrases    []string
	}{
		{"### `witself local install`", "### `witself local status`", []string{
			"at most 86 bytes after links are resolved", "at most 24 hours after creation",
			"unauthorized: invalid token", "keeps running and reports ready",
			"The first two sign-ins cannot be extended. Before they end, the owner sign-in can create further tokens with `witself token create`. Remove the installation and install again only if no owner sign-in still works, including any owner tokens created with `witself token create`.",
		}},
		{"### `witself local start`", "### `witself local register`", []string{
			"After a forced kill, `state` stays `running` while the children survive, but `ready` is false until a host runs again. Then `ready` can briefly be true for the previous server until the new host stops it.",
			"Before restarting, note the `pid` in `ROOT/run/server.json`; then wait until `status` shows `running`, after any `busy` period, with a different `pid`.",
			"no `service/registered` record or both recorded entries are gone",
			"manager is unreachable", "unit and enablement directories", "take the host lock", "no cell process is alive",
			"If the installation is still busy, `register` can report `service_conflict` or `manager_unavailable` from a single inspection after the wait.",
			"If another command on this installation is running or the user manager is restarting, retry `register` when it finishes.",
			"With `manager_unavailable`, you can use `witself local start` in the foreground when the installation is free.",
		}},
		{"DeepSeek Harness discovers", "On macOS and Linux, a new installation", []string{
			"Without dedicated hooks", "only when the recorded CLI is executable", "with dsh's bounded stderr message",
			"With dedicated hooks, the composition check is always required", "missing or non-executable CLI is reported as unavailable",
			"a fixed message without dsh's output", "an executable include anywhere in the tree", "`<<` merge keys",
			"a foreign row whose isolation names the capture shell or policy",
			dshLegacyHooksRowID, "$DSH_HOME/hooks.json",
		}},
	} {
		section := strings.Join(strings.Fields(installGuide(t, tc.start, tc.end)), " ")
		for _, phrase := range tc.phrases {
			if !strings.Contains(section, phrase) {
				t.Errorf("guide missing %q", phrase)
			}
		}
	}
	guide := installGuide(t, "DeepSeek Harness discovers", "On macOS and Linux, a new installation")
	rows := []string{
		"| Row ID | Plugin | Required isolation | Required configuration |",
		"|---|---|---|---|",
		fmt.Sprintf("| `%s` | `%s` | None | The composition check verifies the plugin name and ID. |", dshPatchRowID, dshMCPClientPluginName),
		fmt.Sprintf("| `%s` | `%s` | `sandboxPolicy: %s`, `systemPrompt: true` | `mode: workspace-write`, `workspaceRoot` set to the installed `WITSELF_HOME` |", dshHooksPolicyRowID, dshHooksPolicyPlugin, dshCapturePolicy),
		fmt.Sprintf("| `%s` | `%s` | `shell: %s`, `sandboxPolicy: %s`, `settings: true` | None |", dshHooksShellRowID, dshHooksShellPlugin, dshCaptureShell, dshCapturePolicy),
		fmt.Sprintf("| `%s` | `%s` | `shell: %s` | `configPath` set to `$DSH_HOME/witself-hooks.json` |", dshHooksPatchRowID, dshHooksBridgePluginName, dshCaptureShell),
	}
	if !strings.Contains(guide, "\n"+strings.Join(rows, "\n")+"\n\n") {
		t.Fatal("dedicated hook rows differ from the installed configuration")
	}
}
