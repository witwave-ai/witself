// Package install prepares a stopped local cell from an explicitly trusted set.
package install

import (
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/store"
)

// Request supplies all authority for a fresh installation.
type Request struct {
	Root, SetDir string
	Roots        []trust.PublicKey
	Clock        trust.Clock
	Expiry       time.Time
	// ReleaseTag is the only release whose set is accepted. Empty accepts the set of any release.
	ReleaseTag string
}

// Token requires an explicit Reveal to obtain the bearer.
type Token = store.InstallationToken

// Result is returned only after the installation session closes successfully.
type Result struct {
	InstallationID, AccountID, RealmID, OperatorID, AgentID string
	Window                                                  store.InstallationWindow
	OperatorToken, AgentToken                               Token
}

// Reason identifies an installation outcome without including caller data.
type Reason string

// Installation failures have a fixed vocabulary. SetUnreadable identifies a document read refusal.
const (
	Unsupported         Reason       = "unsupported"
	RequestInvalid      Reason       = "request_invalid"
	SetRefused          Reason       = "set_refused"
	ArchiveRefused      Reason       = "archive_refused"
	PrerequisiteMissing Reason       = "prerequisite_missing"
	AlreadyInstalled    Reason       = "already_installed"
	Unreadable          Reason       = "unreadable"
	Unfinished          Reason       = "unfinished"
	Busy                Reason       = "busy"
	Cancelled           Reason       = "cancelled"
	Failed              Reason       = "failed"
	SetUnreadable       trust.Reason = "set_unreadable"
)

// MaxRootBytes reserves space for the control socket in a Linux Unix socket path.
const MaxRootBytes = 107 - len("/service/control.sock")

// Error carries a verifier reason for SetRefused or a path hint for RequestInvalid.
type Error struct {
	Reason      Reason
	SetReason   trust.Reason
	RootTooLong bool
}

func (e *Error) Error() string {
	switch e.Reason {
	case SetRefused:
		return string(e.Reason) + ": " + string(e.SetReason)
	case Unfinished:
		return "unfinished: an earlier installation or removal did not finish, or one is still running. If none is running, remove it with its installation ID, then install again."
	case Unreadable:
		return "unreadable: the directory must be absent, or empty and owned by you with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is."
	default:
		return string(e.Reason)
	}
}
