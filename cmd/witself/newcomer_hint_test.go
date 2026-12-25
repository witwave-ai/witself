package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/legal"
	"github.com/witwave-ai/witself/internal/local"
)

const newcomerSignUp = "`witself account create --email YOU@EXAMPLE.COM --accept-terms`"

func newcomerHome(t *testing.T) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, name := range []string{"WITSELF_ACCOUNT", "WITSELF_REALM", "WITSELF_AGENT"} {
		t.Setenv(name, "")
	}
}

// Someone who has just installed Witself has neither an account nor an agent.
// The commands they try first must say how to sign up, not ask for a flag.
// Someone who has an account must never be told to create another one.
func TestCommandsWithoutAnAccountSayHowToSignUp(t *testing.T) {
	commands := []struct {
		name, noAgent string
		run           func() error
	}{
		{"facts and self", "--agent is required when --token-file is not supplied", func() error {
			_, err := connectAgent(t.Context(), "", "", "", "", "")
			return err
		}},
		{"secrets", "an agent selector is required", func() error {
			_, err := connectSecretCLI(t.Context(), "", "", "", "", "")
			return err
		}},
	}
	for _, command := range commands {
		t.Run(command.name, func(t *testing.T) {
			newcomerHome(t)
			err := command.run()
			if !errors.Is(err, local.ErrNoAccounts) || !strings.Contains(err.Error(), newcomerSignUp) ||
				!strings.Contains(err.Error(), legal.BaseURL) || strings.Contains(err.Error(), "agent") {
				t.Fatalf("without an account: %v; want the sign-up command, the terms and nothing about agents", err)
			}

			if err := local.Save("personal", local.Account{ID: "acc_1"}, "witself_opr_owner"); err != nil {
				t.Fatal(err)
			}
			err = command.run()
			if err == nil || errors.Is(err, local.ErrNoAccounts) || strings.Contains(err.Error(), "account create") ||
				!strings.Contains(err.Error(), "--account NAME") {
				t.Fatalf("with an account under another name: %v; want --account and no sign-up command", err)
			}

			if err := local.Save("default", local.Account{ID: "acc_2"}, "witself_opr_owner"); err != nil {
				t.Fatal(err)
			}
			if err = command.run(); err == nil || err.Error() != command.noAgent {
				t.Fatalf("with an account but no agent: %v; want %q", err, command.noAgent)
			}
		})
	}
}

func TestTUIWithoutAnAccountSaysHowToSignUp(t *testing.T) {
	newcomerHome(t)
	terminal, connect := agentTUITerminal, accountConsoleConnect
	t.Cleanup(func() { agentTUITerminal, accountConsoleConnect = terminal, connect })
	agentTUITerminal = func() bool { return true }

	_, msg, code := capturePlanCLI(t, func() int { return tuiCmd(nil) })
	if code != 1 || !strings.Contains(msg, newcomerSignUp) || !strings.Contains(msg, "tui --demo") {
		t.Fatalf("exit %d, %q; want the sign-up command and the demo", code, msg)
	}

	// Every other connection error keeps the fixed, value-free sentence.
	accountConsoleConnect = func(context.Context, string, string, string, string, string) (agentConnection, error) {
		return agentConnection{}, errors.New("synthetic private detail")
	}
	_, msg, code = capturePlanCLI(t, func() int { return tuiCmd(nil) })
	if code != 1 || !strings.Contains(msg, "could not resolve the agent connection") || strings.Contains(msg, "synthetic private detail") {
		t.Fatalf("exit %d, %q; want the fixed sentence only", code, msg)
	}
}

func TestMissingNamedAccountKeepsItsNameInTheSignUpCommand(t *testing.T) {
	newcomerHome(t)
	_, _, err := local.ResolveAccount("work")
	if err == nil || !strings.Contains(err.Error(), "`witself account create --name work --email YOU@EXAMPLE.COM --accept-terms`") {
		t.Fatalf("error = %v", err)
	}
}
