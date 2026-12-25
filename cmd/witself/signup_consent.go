package main

import (
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/witwave-ai/witself/internal/local"
)

// askForSignupConsent tells someone who signs up without an invite which
// documents to accept, and gives their own command with --accept-terms added.
// Nothing has been saved or sent at this point.
func askForSignupConsent(endpoint string, saved bool, given [][2]string) int {
	legalBase, err := signupLegalBase(endpoint)
	if err != nil {
		fmt.Fprintf(os.Stderr, "witself: %v\n", err)
		return 2
	}
	command := "witself account create"
	for _, flag := range given {
		if flag[1] == "" || flag == [2]string{"--endpoint", defaultControlPlane} {
			continue
		}
		command += " " + flag[0] + " " + shellWord(flag[1], runtime.GOOS)
	}
	fmt.Fprintf(os.Stderr, "witself: to sign up without an invite, accept the Terms of Service and the Privacy Policy\n"+
		"    Terms of Service: %[1]s/terms\n    Privacy Policy: %[1]s/privacy\n", legalBase)
	if saved {
		fmt.Fprintln(os.Stderr, "    The sign-up saved for this name has no acceptance and created no account. The command below starts it again.")
	}
	fmt.Fprintf(os.Stderr, "    Nothing was sent or changed. If you accept both, run:\n    %s --accept-terms\n", command)
	return 2
}

// explainSignupConflict says how to go on when a different sign-up is saved
// under this name. It reads that record again: another run may have saved it,
// or its account, since this command started.
func explainSignupConflict(localName string) {
	saved, _ := local.ReadAccountProvisionJournal(localName)
	if saved.AccountID != "" {
		fmt.Fprintf(os.Stderr, "    Account %s was already created under %q by a different sign-up."+
			" To finish it, repeat the original command, with its invite if it had one.\n", saved.AccountID, localName)
		return
	}
	fmt.Fprintf(os.Stderr, "    A different sign-up is saved under %q, and an account may already exist for it."+
		" Repeat that command exactly, or choose another local name with --name.\n", localName)
}

// shellWord quotes a value for the shell it is pasted into: a POSIX shell, or
// cmd.exe and PowerShell on Windows. Those two read double quotes the same way
// unless the value has one of the characters below or ends with a backslash.
// Such a value gets single quotes, which only PowerShell understands.
// PowerShell also takes curly quotes for quotes, and a leading @ for its own.
// zsh expands a word that starts with an equals sign.
func shellWord(value, goos string) string {
	windows, plain := goos == "windows", "@+=:./_-"
	if windows {
		plain += `\`
	}
	if strings.IndexFunc(value, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune(plain, r)
	}) < 0 && !strings.HasPrefix(value, "=") && (!windows || !strings.HasPrefix(value, "@")) {
		return value
	}
	if !windows {
		return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
	}
	if !strings.ContainsAny(value, "\"\u201c\u201d\u201e$`%!^") && !strings.HasSuffix(value, `\`) {
		return `"` + value + `"`
	}
	return "'" + strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019",
		"\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b").Replace(value) + "'"
}
