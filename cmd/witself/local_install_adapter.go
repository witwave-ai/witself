package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

type localCellCommand func(context.Context, []string, localCellActions, []trust.PublicKey, io.Writer) int

func runLocalCell(command localCellCommand, args []string) int {
	ctx, stop := localServiceContext()
	defer stop()
	return command(ctx, args, localCellAdapter(), trust.ProductionRoots(), os.Stdout)
}

// localInstalled is the only place that tells the two tokens apart by name.
func localInstalled(r install.Result) localInstallResult {
	return localInstallResult{
		installationID: r.InstallationID, accountID: r.AccountID, realmID: r.RealmID, operatorID: r.OperatorID, agentID: r.AgentID,
		admission: r.Window.Admission, deadline: r.Window.Deadline,
		operatorToken: r.OperatorToken.Reveal, agentToken: r.AgentToken.Reveal,
	}
}

func localCellAdapter() localCellActions {
	return localCellActions{
		free: local.LocalSignInFree,
		install: func(ctx context.Context, req install.Request) (localInstallResult, error) {
			r, err := install.Install(ctx, req)
			if err != nil {
				return localInstallResult{}, err
			}
			return localInstalled(r), nil
		},
		status: install.Status,
		start:  install.Start, register: install.Register, repair: install.Repair,
		save: func(_ context.Context, name string, account local.Account, operator, agent string) error {
			return local.SaveLocalSignIn(name, account, operator, agent)
		},
		load: local.Load, remove: install.Remove, deleteIf: local.DeleteIf,
	}
}

func runLocalService(verb string, args []string) int {
	return localServiceCommand(verb, args, localCellAdapter(), os.Stdout)
}

func localServiceContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}
