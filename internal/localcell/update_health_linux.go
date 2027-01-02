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
	"github.com/witwave-ai/witself/internal/localcell/update/port"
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
	return prepareUpdateHealthAtLimits(input, moment, limits)
}

func prepareUpdateHealthAtLimits(input updateHealthInput, moment time.Time, limits updateHealthLimits) (*updateHealthProof, error) {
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

type updateHealthRunInput struct {
	prep           updatePreparation
	plan           updatePlan
	subject        updateTxnSubject
	progress       updateProgressObservation
	start          updatePGStart
	postmaster     updateLaunchedProcess
	incarnation    updatePGIncarnation
	login          updateMigrationProofLogin
	server, worker updateHealthProgram
}

// withUpdateHealth lends the gate and both launches for the lifetime of use.
func (s updateStore) withUpdateHealth(ctx context.Context, input updateHealthRunInput, limits updateHealthLimits,
	use func(*probe.SwitchGate, update.Binding, updateLaunchedProcess, updateLaunchedProcess) error, cut func(string)) error {
	if s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	_, err := s.checkHeldUpdateProgress(ctx, input.prep, input.plan, input.subject, input.progress, 12, input.start, input.postmaster)
	if err != nil {
		return err
	}
	head := input.progress.progress.head
	if err := s.appendHeldUpdateEvent(ctx, input.subject, &head, updateActivated, updateTxnStarted, "", nil); err != nil {
		return err
	}
	step := func(name string) {
		if cut != nil {
			cut(name)
		}
	}
	step("after_13")
	if err := ctx.Err(); err != nil {
		return err
	}
	socket, err := openUpdatePGDir(int(s.hold.directories[0].Fd()), input.postmaster.intent.Endpoint)
	if err != nil {
		return errUpdateHealth
	}
	defer func() { _ = socket.Close() }()
	endpoint := filepath.Join(s.scope.Root, input.postmaster.intent.Endpoint)
	proof, err := prepareUpdateHealthAtLimits(updateHealthInput{
		start: input.start, postmaster: input.postmaster, incarnation: input.incarnation, socket: socket,
		root: s.scope.Root, endpoint: endpoint, password: input.login.password, expiry: input.login.expires,
		server: input.server, worker: input.worker, account: input.plan.Account, schemas: input.plan.SchemaTo,
	}, time.Now(), limits)
	if err != nil {
		return err
	}
	defer proof.closeUpdateHealth()
	deliveryCtx, cancelDelivery := context.WithDeadline(ctx, proof.delivery)
	defer cancelDelivery()
	step("before_server_launch")
	server, err := launchUpdateProcess(deliveryCtx, s, proof.server.intent, proof.server.argv, proof.server.env, &proof.server.proof, nil)
	defer func() { _ = server.Handle.Close() }()
	if err != nil {
		return err
	}
	step("before_worker_launch")
	worker, err := launchUpdateProcess(deliveryCtx, s, proof.worker.intent, proof.worker.argv, proof.worker.env, &proof.worker.proof, nil)
	defer func() { _ = worker.Handle.Close() }()
	if err != nil {
		return err
	}
	step("after_launches")
	step("before_server_endpoint")
	if err := checkUpdateHealthEndpoint(deliveryCtx, limits.exchange, server, proof.server); err != nil {
		return err
	}
	step("before_worker_endpoint")
	if err := checkUpdateHealthEndpoint(deliveryCtx, limits.exchange, worker, proof.worker); err != nil {
		return err
	}
	kind, body, err := update.ProgramsProgress(server.Attempt, worker.Attempt)
	if err != nil {
		return errUpdateProgress
	}
	if err := s.appendHeldUpdateEvent(deliveryCtx, input.subject, &head, updateActivated, updateTxnCompleted, kind, body); err != nil {
		return err
	}
	step("after_14")
	if err := s.appendHeldUpdateEvent(deliveryCtx, input.subject, &head, updateHealthVerified, updateTxnStarted, "", nil); err != nil {
		return err
	}
	step("after_15")
	if err := s.exchangeUpdateHealth(deliveryCtx, limits.exchange, proof, server, proof.server, step); err != nil {
		return err
	}
	if err := s.exchangeUpdateHealth(deliveryCtx, limits.exchange, proof, worker, proof.worker, step); err != nil {
		return err
	}
	holdCtx, cancelHold := context.WithDeadline(ctx, proof.hold)
	defer cancelHold()
	step("before_sql")
	sqlCtx, cancelSQL := context.WithTimeout(holdCtx, s.cell.cfg.Timeout)
	sql, err := s.recordUpdateSQL(sqlCtx, input.start, input.postmaster, input.incarnation, false, nil)
	cancelSQL()
	if err != nil {
		return err
	}
	kind, body, err = updateHealthProgress(sql, proof.judge.Evidence().Bytes())
	if err != nil {
		return err
	}
	if err := s.appendHeldUpdateEvent(holdCtx, input.subject, &head, updateHealthVerified, updateTxnCompleted, kind, body); err != nil {
		return err
	}
	step("after_16")
	gateCtx, cancelGate := context.WithDeadline(updateOperation(ctx), proof.hold)
	defer cancelGate()
	step("before_reread")
	binding, err := s.readUpdateHealthBinding(gateCtx, input.prep, input.plan, input.subject)
	if err != nil {
		return err
	}
	data := s.cell.path("journal", "updates", input.prep.OperationID, "copy", "pg")
	gate, err := probe.NewSwitchGate(gateCtx, proof.judge, binding, proof.server.line, proof.worker.line,
		[3]*os.File{server.Handle, worker.Handle, input.postmaster.Handle},
		bindUpdateHealthProcesses(server, worker, input.postmaster, input.incarnation, socket, endpoint, data))
	if err != nil {
		return err
	}
	return use(gate, binding, server, worker)
}

func checkUpdateHealthEndpoint(ctx context.Context, limit time.Duration, process updateLaunchedProcess, role updateHealthRole) error {
	exchangeCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return process.checkUpdateProofEndpoint(exchangeCtx, role.line, role.grant.Binding)
}

func (s updateStore) exchangeUpdateHealth(ctx context.Context, limit time.Duration, proof *updateHealthProof,
	process updateLaunchedProcess, role updateHealthRole, step func(string)) error {
	step("before_" + role.intent.Role + "_grant")
	exchangeCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if !updateProcessHolds(exchangeCtx, s) {
		return errUpdateHealth
	}
	step("before_" + role.intent.Role + "_send")
	if err := process.sendUpdateProofGrant(exchangeCtx, role.line, role.grant); err != nil {
		return err
	}
	answer, err := role.line.ReceiveAnswer(exchangeCtx)
	if err != nil || proof.judge.AcceptAnswer(role.intent.Role, answer, time.Now()) != probe.LiveOK {
		return errUpdateHealth
	}
	return nil
}

func updateHealthProgress(sql update.SQLEvidence, live []byte) (string, []byte, error) {
	if _, reason := probe.ReadLiveEvidence(live); reason != probe.LiveOK {
		return "", nil, errUpdateHealth
	}
	raw, err := sql.Bytes()
	if err != nil {
		return "", nil, errUpdateHealth
	}
	return update.HealthProgress(update.Digest(raw), live)
}

func (s updateStore) readUpdateHealthBinding(ctx context.Context, prep updatePreparation, plan updatePlan,
	subject updateTxnSubject) (binding update.Binding, err error) {
	scan, err := s.readUpdateHealthProgress(ctx, subject, 16)
	if err != nil {
		return binding, err
	}
	return updateTxnSwitchBinding(plan.updatePlanIntent(prep), scan), nil
}

func (s updateStore) readUpdateHealthProgress(ctx context.Context, subject updateTxnSubject, number uint64) (updateTxnScanResult, error) {
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil {
		return updateTxnScanResult{}, err
	}
	seen, _, err := s.cell.settleUpdateProgress(ctx, s.hold, log, subject, &s)
	if err != nil {
		return updateTxnScanResult{}, err
	}
	scan, ok := updateTxnScan(subject, seen.progress)
	if !ok || scan.head.revision != number || seen.proposed != (updateTxnEvent{}) || seen.replay != (updateProgressReplay{}) {
		return updateTxnScanResult{}, errUpdateProgress
	}
	return scan, nil
}

func bindUpdateHealthProcesses(server, worker, postmaster updateLaunchedProcess, inc updatePGIncarnation,
	socket *os.File, endpoint, data string) func(context.Context) error {
	return func(ctx context.Context) error {
		return checkUpdateHealthProcesses(ctx, server, worker, postmaster, inc, socket, endpoint, data)
	}
}

func newUpdateSwitchRound(gate *probe.SwitchGate, permitted func(context.Context) error) port.Round {
	momentFor := func(moment update.SwitchMoment) probe.LiveMoment {
		switch moment {
		case update.SwitchIntent:
			return probe.BeforeIntent
		case update.SwitchCommit:
			return probe.BeforeCommit
		}
		return 0
	}
	directionFor := func(next probe.SwitchNext) port.Direction {
		switch next {
		case probe.SwitchCommit:
			return port.Direction{Commit: true}
		case probe.SwitchForward:
			return port.Direction{Forward: true}
		case probe.SwitchGiveUp:
			return port.Direction{GiveUp: true}
		case probe.SwitchHold:
			return port.Direction{Hold: true}
		case probe.SwitchStopHere:
			return port.Direction{}
		}
		return port.Direction{}
	}
	return port.Round{
		Proof: func(moment update.SwitchMoment) update.SwitchProof {
			if mapped := momentFor(moment); mapped != 0 {
				return gate.SwitchProof(mapped)
			}
			return update.SwitchProof{}
		},
		Resolve: func(moment update.SwitchMoment, published port.Published) port.Direction {
			mapped := momentFor(moment)
			if mapped == 0 {
				return port.Direction{}
			}
			publication := probe.SwitchUnproved
			switch published {
			case port.Published{Replaced: true}:
				publication = probe.SwitchReplaced
			case port.Published{NotReplaced: true}:
				publication = probe.SwitchNotReplaced
			}
			return directionFor(gate.Resolve(mapped, publication))
		},
		Abandon: func() port.Direction { return directionFor(gate.Abandon()) },
		Release: func(ctx context.Context) error { return gate.Release(ctx, permitted) },
	}
}

func useUpdateSwitchRound(permitted func(context.Context) error, use func(port.Round, update.Binding) error) func(*probe.SwitchGate, update.Binding, updateLaunchedProcess, updateLaunchedProcess) error {
	return func(gate *probe.SwitchGate, binding update.Binding, _, _ updateLaunchedProcess) error {
		return use(newUpdateSwitchRound(gate, permitted), binding)
	}
}
