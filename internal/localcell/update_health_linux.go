package localcell

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"golang.org/x/sys/unix"
)

const (
	updateHealthDelivery            = 3 * time.Minute
	updateHealthHold                = 5 * time.Minute
	updateHealthExchange            = 5 * time.Second
	errUpdateHealth      fixedCause = "update_health_unproved"
)

type updateHealthLimits struct{ delivery, hold, exchange time.Duration }

type updateHealthProgram struct{ path, digest string }

type updateHealthInput struct {
	start          updatePGStart
	postmaster     updateLaunchedProcess
	incarnation    updatePGIncarnation
	socket         *os.File
	root, endpoint string
	password       string
	expiry         time.Time
	server, worker updateHealthProgram
	account        string
	schemas        update.Schemas
}

type updateHealthRole struct {
	line      *probe.UpdateLink
	grant     probe.Grant
	intent    updatePermitIntent
	argv, env []string
	proof     updateProcessProof
}

type updateHealthProof struct {
	judge          *probe.LiveJudge
	delivery, hold time.Time
	server, worker updateHealthRole
}

func (p *updateHealthProof) closeUpdateHealth() {
	for _, role := range [...]*updateHealthRole{&p.server, &p.worker} {
		if role.line != nil {
			_ = role.line.Close()
			_ = role.proof.file.Close()
		}
	}
}

func checkUpdateHealthProcesses(ctx context.Context, server, worker, postmaster updateLaunchedProcess, inc updatePGIncarnation, socket *os.File, endpoint, data string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, p := range [...]updateLaunchedProcess{server, worker} {
		birth, alive, err := processIdentity(p.PID)
		if err != nil || !alive || birth != p.Identity {
			return errUpdateHealth
		}
	}
	if !updateSQLLive(postmaster, inc, socket, endpoint) {
		return errUpdateHealth
	}
	working, err := processWorksIn(postmaster.PID, data)
	if ended := ctx.Err(); ended != nil {
		return ended
	}
	if err != nil || !working {
		return errUpdateHealth
	}
	return nil
}

func prepareUpdateHealth(input updateHealthInput, moment time.Time) (*updateHealthProof, error) {
	var _ [(updateHealthDelivery-updateHealthExchange)/time.Second - 1]struct{}
	var _ [(updateHealthHold-updateHealthDelivery)/time.Second - 1]struct{}
	limits := updateHealthLimits{delivery: updateHealthDelivery, hold: updateHealthHold, exchange: updateHealthExchange}
	if moment.Add(limits.hold).After(input.expiry.Truncate(time.Microsecond)) {
		return nil, errUpdateHealth
	}
	var entropy [64]byte
	if n, err := unix.Getrandom(entropy[:], unix.GRND_NONBLOCK); err != nil || n != len(entropy) {
		return nil, errUpdateHealth
	}
	return buildUpdateHealth(input, moment, limits, bytes.NewReader(entropy[:]), nil)
}

func buildUpdateHealth(input updateHealthInput, moment time.Time, limits updateHealthLimits, random io.Reader, cut func(string) bool) (_ *updateHealthProof, err error) {
	proof := &updateHealthProof{delivery: moment.Add(limits.delivery), hold: moment.Add(limits.hold)}
	if proof.hold.After(input.expiry.Truncate(time.Microsecond)) {
		return nil, errUpdateHealth
	}
	endpoint, err := filepath.Rel(input.root, input.endpoint)
	if err != nil || !validUpdatePermitPath(endpoint) || !validUpdatePermitPath(input.server.path) || !validUpdatePermitPath(input.worker.path) {
		return nil, errUpdateHealth
	}
	scope := input.start.intent.Scope
	candidate := probe.Candidate{Identity: scope.Candidate, Database: localDatabaseName, Role: updateProofRole,
		DefaultAccount: input.account, Marker: probe.Marker(updateSQLMarker(scope))}
	peer := probe.Peer{Network: "unix", Address: probe.AddressFingerprint(updatePGSocketRelative + "/" + updatePGSocketName)}
	roles := [...]*updateHealthRole{&proof.server, &proof.worker}
	var planRoles [2]probe.LiveRole
	for i, role := range roles {
		program := [...]updateHealthProgram{input.server, input.worker}[i]
		intent := input.start.intent
		intent.Role, intent.Program, intent.ProgramDigest = [...]string{probe.ServerRole, probe.WorkerRole}[i], program.path, program.digest
		intent.Attempt, err = id.New("attempt")
		if err != nil {
			return nil, errUpdateHealth
		}
		intent.Number, intent.ParentPID, intent.ParentIdentity, intent.Namespace = 0, 0, "", ""
		intent.Endpoint = endpoint
		role.intent = intent
		binding := intent.updateProofBinding(candidate, "")
		planRoles[i] = probe.LiveRole{Image: binding.Process.Image, Instance: binding.Process.Instance, Attempt: binding.Attempt, Peer: peer}
	}
	inc := input.incarnation
	judge, reason := probe.NewLiveJudge(probe.LivePlan{Installation: scope.Installation, Operation: scope.Operation,
		Generation: uint64(scope.Generation), Candidate: candidate, Core: input.schemas.Core, Sync: input.schemas.Sync,
		PostmasterStart: inc.Started, Server: planRoles[0], Worker: planRoles[1],
		DeliveryDeadline: proof.delivery, HoldDeadline: proof.hold, SampleLimit: limits.exchange}, random)
	if reason != probe.LiveOK || cut != nil && cut("judge") {
		return nil, errUpdateHealth
	}
	proof.judge = judge
	var dir unix.Stat_t
	if input.socket == nil || unix.Fstat(int(input.socket.Fd()), &dir) != nil {
		return nil, errUpdateHealth
	}
	connection := probe.ProgramConnection{Directory: input.endpoint, Device: uint64(dir.Dev), Inode: dir.Ino, Socket: updatePGSocketName,
		Password: []byte(input.password), PostmasterPID: input.postmaster.PID, PostmasterCreation: inc.Birth, PostmasterStart: inc.Started}
	defer func() {
		if err != nil {
			proof.closeUpdateHealth()
		}
	}()
	for _, role := range roles {
		role.line, role.proof.file, err = probe.NewLink()
		if err != nil || cut != nil && cut(role.intent.Role+"_line") {
			return nil, errUpdateHealth
		}
		// The judge was built with these two fixed roles.
		role.grant, _ = judge.Grant(role.intent.Role)
		args, environment, err := probe.BuildProgramOrder(role.grant, proof.hold, connection, []string{"LC_ALL=C", "LANG=C"})
		if err != nil || cut != nil && cut(role.intent.Role+"_order") {
			return nil, errUpdateHealth
		}
		role.argv, err = buildUpdateProcessArgv(filepath.Join(input.root, role.intent.Program), args)
		if err != nil {
			return nil, errUpdateHealth
		}
		role.env, role.proof.candidate, role.proof.challenge = environment, candidate, role.grant.Binding.Challenge
	}
	return proof, nil
}
