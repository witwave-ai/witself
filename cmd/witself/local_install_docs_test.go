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
			"Release `v0.0.349` is the first one with a set that has such signatures.",
			"The first two sign-ins cannot be extended. Before they end, the owner sign-in can create further tokens with `witself token create`. Remove the installation and install again only if no owner sign-in still works, including any owner tokens created with `witself token create`.",
			"The program also accepts only the set of its own release. `witself version` names that release, without the `v` of its tag. " +
				"A set that passes the earlier checks but belongs to another release is refused with `set_reason` of `wrong_tag`, and nothing is created. " +
				"Each set contains the `witself` program of its release: use that program to install from it. A release without a set cannot install a cell. " +
				"A program that you built from source, and for which `witself version` says `dev`, belongs to no release and takes the set of any release.",
		}},
		{"### `witself local remove`", "### `witself local start`", []string{
			"If another installation lies inside this one, removal answers `foreign_content` before it changes anything. Remove the inner installation first.",
			"Then delete the inner folder by hand, which deletes the inner cell's database and checkpoints for good, and run the outer removal again.",
			"This also deletes the files that the outer cell keeps in that folder, and the outer cell may not run afterwards, so do it only if both cells are to go.",
			"If the removal of the inner one answers `unreadable`, first run it again with the `witself` that installed it, or a newer one. If the answer stays, the folder is damaged, or it was copied or moved there. Move it out of this installation, and then run the outer removal again.",
			"After a power cut, removal can keep answering `busy` or `failed` because of that file, although no program of this cell runs. Then start the cell once with `witself local start`, after `witself local repair` if status shows `faulted`, stop it with Ctrl-C, and run the removal again. If a removal of this cell was already cut off, do not start it.",
			"`manager_unavailable`, `service_binding_unreadable`, `service_conflict`,",
			"Only one removal can change an installation at a time. While a removal holds the installation's record, another `witself local remove` that reaches that record answers `busy` before it checks the binding, and changes nothing. An earlier check can give another of the reasons above. Let the first removal end, then run the command again if the installation is still there.",
			"`service_binding_unreadable` means that the removal had to settle this cell first, because a process with a number that this installation recorded still ran without its host or an operation on the cell was open, and that what stands at `binding.json` in the folder `service` is not a private file of this user or could not be read. Nothing was changed.",
			"Run the command again. If it says the same, remove the name `binding.json` by hand, and then run the command again.",
		}},
		{"### `witself local start`", "### `witself local register`", []string{
			"Run `witself local start --root PATH` on Linux amd64 to launch the installed generation in this terminal. The command verifies the program of the activated generation, checks that `binding.json` names the exact activation of that generation or the one it directly replaced, and replaces itself with what the installation's entry names.",
			"A healthy repeat adds the record if it is missing, after checking again that the installation and its descriptor are the ones it confirmed. It also restores automatic startup if it was lost, without restarting the cell.",
			"After a forced kill, `state` stays `running` while the children survive, but `ready` is false until a host runs again. Then `ready` can briefly be true for the previous server until the new host stops it.",
			"Before restarting, note the `pid` in `ROOT/run/server.json`; then wait until `status` shows `running`, after any `busy` period, with a different `pid`.",
			"no `service/registered` record or both recorded entries are gone",
			"manager is unreachable", "unit and enablement directories", "take the host lock", "no cell process is alive",
			"If the installation is still busy, `register` can report `service_conflict` or `manager_unavailable` from a single inspection after the wait.",
			"If another command on this installation is running or the user manager is restarting, retry `register` when it finishes.",
			"With `manager_unavailable`, you can use `witself local start` in the foreground when the installation is free.",
			"check `witself local status`, run `witself local repair` if the cell is still `faulted`, end the host as that command explains, and then run the removal again.",
			"The removal itself names no command that stops a host.",
			"When removal has to stop programs of a cell that has a service record but no host, it checks `binding.json` in the folder `service`.",
			"When the installation's structure is valid and its journal is settled, removal checks the binding against the activated generation and the one it directly replaced. A match at the named generation's activation revision selects the activated generation's programs.",
			"Otherwise a usable binding selects the generation it names.",
			"If the chosen generation cannot be verified, removal has no programs to stop PostgreSQL.",
			"If `binding.json` is missing or damaged, removal uses the programs of the generation named by the service record, unless it is a `systemd-user` record that names the installation's entry as its host.",
			"If the service record is of that kind, `binding.json` is missing or damaged and a process with the number recorded for PostgreSQL is alive, the step that chooses these programs changes nothing and answers `busy`.",
			"Where `witself local repair` exists, run it, and then run the removal again. If the removal then says the same, or if that command does not exist on this platform, make sure that the PostgreSQL process is this installation's, end it by hand, and then run the removal again.",
			"If the number belongs to another program by now, leave that program alone and run the removal again after it has ended or after the computer was restarted.",
			"If PostgreSQL of this installation still runs then, the removal still needs the programs that stop it.",
			"An unfinished update, a user manager that cannot be reached while a unit is recorded, or a process that removal cannot check can make the removal refuse before it reaches that step, with their own answers.",
			"The first preparation by `start` or `register` writes `binding.json` for the activation or finds it already written. It then writes the service record with the entry as its host. Later starts leave the binding as it is.",
			"If the cell cannot be started and has a service record, run the removal from a login where the user manager is reachable.",
			"Other reasons have these messages, with three exceptions.",
			"When either command confirms a fault, it adds how to use [`witself local repair`](#witself-local-repair) to the message for `state_refused`, and `register` also to the one for `registered_unhealthy`.",
			"When the refusal can come from a lost entry or a lost `binding.json`, both commands add that `witself local repair` may fix it if the cell is stopped. This follows `service_conflict` when the command has recognized the service record as one of this installation that names its entry, or has found none, as well as `exec_failed` and `registered_unhealthy` without a confirmed fault.",
			"It also covers a `service/binding.json` that, when the command checks it, cannot be read, is missing, or names neither the exact activation of the activated generation nor the one it directly replaced.",
			"Without a service record a missing entry gives this reason too. With one, `start` answers `exec_failed` for a missing entry.",
			"When `register` confirms the running host of a unit that was already registered, it also gives `service_conflict` if the entry cannot be read, is missing, or names the host of neither generation.",
			"The command executes the installation's entry, the link `witself-service-host` in the installation folder. If the entry or `binding.json` is lost, end a host that still runs, run `witself local repair`, and start again.",
			"If a removal of this cell was cut off, do not start the cell. Run `witself local remove` again. A removal deletes the entry first, then the service record, then the file `pg/PG_VERSION`, and only then other data.",
			"Once that file is gone, `witself local status` says `unfinished` for the stopped cell, its `start` and `register` answer `unfinished` before they write anything, and the repair does not write the entry.",
			"A cell whose removal was cut off before that has lost no data. Without the entry and the service record its `start` and `register` answer `service_conflict` before they write anything, and the repair that writes the entry again says not to start the cell if a removal was cut off.",
			"If a start through the entry loads the host of the generation that was directly replaced and that host passes its checks, it hands the start over to the activated generation's host. This works in the foreground and at login. The entry and binding can each still name the generation that was directly replaced. Later starts leave both as they were.",
			"An invalid handover target or failed replacement gives `handover_failed` and exit code 6. If the journal cannot be read or has no settled activation, the host gives the journal's refusal, also with exit code 6. Check `witself local status` before trying again. If a file is damaged or cannot be read, check the disk too.",
			"Running the activated host by its own path also requires an entry that names one of those two hosts. If the other checks pass and the entry is missing, is the wrong kind of file or has the wrong text, the host reports `entry_invalid` and exits with code 6.",
			"A link with the right text can pass this check even if its target is gone. Starting through a broken link fails before that host runs. With a settled journal, a host older than the directly replaced generation reports `payload_identity_changed` and exits with code 6. To restore the entry and binding to the activated generation, stop the host and run `witself local repair`. Repair does not replace an entry that is the wrong kind of file. Its message then gives the name to remove by hand before you run it again.",
			"The activated generation's own program can also say `payload_identity_changed` if its file has changed or it cannot read it. Repair leaves damaged or missing program files as they are.",
			"After a host reads and verifies its own program, a different installation ID makes it exit with status 6 and `localcell: installation identity differs` before it starts anything.",
			"Use the `witself` that installed the cell, or a newer one. An older one may not be able to open the installation. Its `witself local status`, `start`, `register` and `remove` then answer `unreadable`, and its `witself local repair` answers `state_unreadable`. They change nothing, and from an older program this answer does not mean that the cell is damaged. Do not move or delete the installation folder, not even when an older `witself local install` at the same path answers `unreadable` and its message speaks of moving the directory aside. Run the command again with the right `witself`.",
		}},
		{"### `witself local register`", "### `witself local repair`", []string{
			"systemd does not restart a service host that was killed or that ended by itself. The cell then stays down until you start it again, for example with `register`, or until the login's user manager starts the next time.",
			"If the unit’s own host or its service records show a fault while the command confirms that host, the message names [`witself local repair`](#witself-local-repair). The reason is `registered_unhealthy` if this command registered the unit, which then stays registered. Otherwise it is `state_refused`. Run `register` again after the repair.",
			"If the manager reports the unit that this command registered as failed, the reason is `registered_unhealthy` and the message says that `witself local repair` may help if the cell is stopped. `witself local status` still shows whether the cell is `faulted`.",
			"Repeating it on a healthy unit observes the host without rewriting intent or restarting it. To confirm a live host, registration checks that it reports the activated generation.",
			"It checks that the entry names the activated host or the host it directly replaced, and that the binding names either exact activation. If the same host answers while that evidence changes, registration tries again. If the evidence stays the same and either record fails the check, registration answers `service_conflict` for an already registered unit it is checking, or `registered_unhealthy` after applying the registration. A repeat can also refuse a missing or damaged binding before it asks the host. For these refusals, stop the cell and run `witself local repair`, then retry.",
			"The command does not confirm a fault that the service record already held when it began. While the host of that cell still runs, the reason is `busy` and the message does not name `witself local repair`, but `witself local status` shows `faulted`.",
		}},
		{"### `witself local status`", "### `witself local remove`", []string{
			"or a stopped or interrupted cell whose database directory or whose file `pg/PG_VERSION` is gone.",
			"A removal that was cut off before that can still show `stopped`.",
			"`faulted` means that the service recorded a fault", "No other state has a message.",
			"An older `witself` can answer `unreadable` for an installation that is whole.",
		}},
		{"**When a launch is refused.**", "**Check the saved route after either launch.**", []string{
			"stopped for good as `faulted`. End its service host, then clear the fault with [`witself local repair`](#witself-local-repair)",
			"No repair ends maintenance.",
			"For a fault, but not for maintenance, the message also names `witself local repair`.",
			"If the service record already held a fault when the command began and the host still runs, the reason is `busy` too. The message then does not name `witself local repair`, but `witself local status` shows `faulted`.",
		}},
		{"### `witself local repair`", "## First Implementation Slice", []string{
			"starts nothing, deletes no user data", "never changes the requested state",
			"| `host_running` | The service records hold a fault or an interrupted write, or cannot be read, and an authenticated service host answers the observation or defers it. A live host is never repaired. Beside a running host whose service records can be read and hold neither, the answer is `none`. |",
			"| `busy` | A lock is held by another command or by a service host whose observation is silent or refused. |",
			"Press Ctrl-C in the terminal of a foreground host, even if the cell has a recorded unit.",
			"`repair` does not stop it: you end it yourself. Before you act, find out how this host was started.",
			"does not ask the service manager",
			"For a foreground host without a terminal, use the program that started `witself local start`", "end that host with a normal SIGTERM, which the host handles like Ctrl-C",
			"Do not guess a process number, match processes by name, force the end or signal the programs of the cell.",
			"first check with `systemctl --user status` that the unit from the message is active and belongs to this installation. Then run `systemctl --user stop` with that unit name. If the message names no unit, do not stop one.",
			"Run `witself local repair` again only after the host has ended.",
			"| Recorded | `running` | An enabled unit starts the host and the cell. | `witself local register` |",
			"| Recorded | `stopped` | An enabled unit starts the host only. The cell stays stopped. | `witself local register` |",
			"| None | `running` or `stopped` | Nothing starts. | `witself local start` |",
			"sets the requested state to `stopped`, whatever the write asked for. It refuses if the service record says maintenance.",
			"stopping the unit lets the service manager end that program",
			"It refuses unless PostgreSQL was shut down cleanly",
			"| `none` | The service records had no fault when the command read them last, and the command did not clear one. The message reports any observed or possible effects. |",
			"| `operation_open` | The installation is incomplete, an operation did not finish, or ownership or the records changed. The message states the evidence for the refusal and whether earlier steps could have changed the cell. |",
			"| `state_unreadable` | The record named in `record` is missing, cannot be read, does not match this installation, or cannot be advanced. A later missing owner lock can follow earlier changes. |",
			"| `binaries_unavailable` | A program of this cell may still run, and the installed programs that would stop it could not be verified. |",
			"| `not_stopped` | With `refused`, the command was cancelled before it stopped anything. With `failed`, there are two cases. If the message speaks only of the entry or of `binding.json`, the command was cancelled after it wrote one of them, or may have, and it did not look for a fault. Otherwise the fault is still recorded, unless the message says that it may be: the command was cancelled, or a process named in this cell’s records could not be proven stopped. |",
			"| `write_failed` | The entry, the record `binding.json` or another record could not be written, or `binding.json` could not be checked after the entry was written; the message says which. After a failed write of the entry or of `binding.json`, and after that failed check, the command did not look for a fault. After a failed write of another record the fault may still be recorded. If the disk is full, free some space before running the command again. Run `witself local status`. |",
			"The command first restores the installation's entry if it is missing or out of date, also when the cell has no fault.",
			"what stands at the name of the entry, or at `.witself-service-host.next`, is not a link of this user, or what stands at `binding.json` in the folder `service` is not a private file of this user. The command does not replace it. Remove the name that the message gives by hand, and then run the command again. |",
			"| `reinstall_required` | The records had no fault as for `none`. The installation's record of its versions has a form that this program does not read, or its trust records do not match it, so its entry cannot be checked. Remove the installation with `witself local remove`, and then install again. The removal deletes the database and every checkpoint below `recovery/`. |",
			"Only `none` without a change becomes `entry_blocked` or `reinstall_required`.",
			"| What stands at the name of the entry, or at `.witself-service-host.next`, is not a link of this user, or what stands at `binding.json` in the folder `service` is not a private file of this user. | Remove the name that the message gives by hand, and then run the command again. |",
			"| The installation's record of its versions has a form that this program does not read, or its trust records do not match it, so its entry cannot be checked. | Remove the installation with `witself local remove`, and then install again. The removal deletes the database and every checkpoint below `recovery/`. |",
			"If that record cannot be read, the message names no command. If the installation has to be removed and installed again, the message says that instead of how to start the cell.",
			"Without that file this command does not write the entry. If a removal of this cell was cut off before that, the cell has lost no data yet, and a repair can restore the entry. Do not start such a cell; run `witself local remove` again.",
			"Run the removal again in that case too.",
			"`witself local repair` cannot end that program. `witself local start` is refused for such a cell. Remove the cell from a login where the systemd user manager is reachable. Without that manager the removal answers `manager_unavailable` if a unit is recorded and `busy` if none is. Where no unit is recorded, ending the process by hand can free the removal.",
			"By then the command may have written the entry `witself-service-host` or the record `binding.json`, added journal records,",
			"The entry is the link `witself-service-host` directly in the installation folder; it is up to date when it names the service host of the activated generation.",
			"If the service records hold a fault, the command then settles an interrupted start or stop, stops the programs of this cell that still run, and clears the fault. Without a recorded fault it leaves such programs alone. The next host that `start` or `register` launches stops them before it starts the cell, and `remove` can stop them too.",
			"The command then checks the record `binding.json` in the folder `service` and restores it within the limits described below. That record is up to date when it names the exact activation of the same generation. The first preparation by `start` or `register` writes `binding.json` or finds it already written, then writes a service record naming the entry. Later starts leave the binding as it is.",
			"A `binding.json` that names another activation, including the one that was directly replaced, is brought up to date if its record revision can advance. If the binding is missing, damaged, or stale with the greatest record revision, the command writes a new record only if a `systemd-user` service record names the entry as its host.",
			"Even with the user manager, removal may have no programs to stop a PostgreSQL that survives its host. When the service record names the entry, a missing binding can leave removal without a generation to use. Repair cannot restore that binding if it cannot read the installation's record of its versions or verify its trust records. Even with a good binding, the chosen generation's programs may be damaged or missing. This can also happen with a registered, inactive unit. Make sure the PostgreSQL process is this installation's, end it by hand, then run the removal again. Do not use PostgreSQL programs from elsewhere.",
			"If `binding.json` is in the way, an entry that is missing or out of date is not restored either until that name is removed, and the message then names only `binding.json`.",
			"| The entry or `binding.json` was not checked, or not replaced, because | What to do |",
			"| The command was cancelled before it checked the entry, or before it wrote `binding.json` again. The message says this beside `none` only. | Run the command again. |",
			"| A record or the installation could not be read. | Run `witself local status`. If the message tells you to run the command again, do that first. |",
			"| `desired_state` | The requested state in the last read, `running` or `stopped`. |",
			"Read `none` and `operation_open` as reports of the command's observations. Run `witself local status` before running the same command again, which is safe.",
			"The three change members report effects observed by this command. The message also describes what earlier steps may have changed.", "A process that does not match its record is never signalled.",
			"Cancellation changes `write_failed`, `binaries_unavailable` and `operation_open` without proof of unfinished work to `not_stopped`. An incomplete installation or unfinished operation proved under ownership keeps `operation_open`. A completed repair stays `repaired`, and every other settled answer stands. If the command is cancelled while it writes the entry or `binding.json`, or between the two, it ends there with `not_stopped` and `failed`, before it looks for a fault. Run it again.",
			"It names that one step and does not say that a fault is gone.",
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
	cell := installGuide(t, "### `witself local install`", "## First Implementation Slice")
	if strings.Contains(strings.ToLower(strings.Join(strings.Fields(cell), " ")), "earlier build") {
		t.Error("guide speaks of an installation of an earlier build")
	}
	research, err := os.ReadFile("../../docs/research/local-cell/component-set-trust.md")
	liMust(t, err)
	_, activation, found := strings.Cut(strings.ReplaceAll(string(research), "\r\n", "\n"), "\n\n`Activate` is the sole generation producer")
	activation, _, ended := strings.Cut(activation, "\n\n")
	if !found || !ended || !strings.Contains(strings.Join(strings.Fields(activation), " "), "It does not execute the host. The first preparation writes a service record naming the installation's entry and a placeholder generation. `binding.json` names the activated generation once its publication has succeeded; until then the activation journal decides.") {
		t.Error("component-set guide activation paragraph missing the service record and binding distinction")
	}
	repair := installGuide(t, "### `witself local repair`", "## First Implementation Slice")
	for _, claim := range localRepairUnproven {
		if strings.Contains(strings.ToLower(strings.Join(strings.Fields(repair), " ")), claim) {
			t.Errorf("guide claims what a receipt cannot prove: %s", claim)
		}
	}
	for _, reason := range localRepairReasons() {
		start := "\n| `" + string(reason) + "` | "
		_, row, _ := strings.Cut(repair, start)
		row, _, _ = strings.Cut(strings.ToLower(row), "\n")
		if strings.Count(repair, start) != 1 {
			t.Errorf("guide has no single row for the repair reason %s", reason)
		}
		// Only a later read can say that a fault remains after these two.
		for _, claim := range localRepairRemains {
			if (reason == "none" || reason == "operation_open") && strings.Contains(row, claim) {
				t.Errorf("guide claims a remaining fault for %s", reason)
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
