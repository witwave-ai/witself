package localcell

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateAdmissionManager fixedCause = "localcell: update service manager is unavailable"
	updateAdmissionAbsent                = updateTxnAbsent
	updateAdmissionOwned                 = updateTxnPresent
)

type updateAdmissionService struct {
	// Owned artifacts have verified paths, ownership and command where applicable.
	registration, unit, link updateTxnPresence
	inspect                  func(context.Context, ServiceDescriptor) (ServiceObservation, error)
}

type updateAdmissionServiceReader func(context.Context, updateStoreScope) (updateAdmissionService, error)

type updateColdAdmission struct {
	source                   *updateColdSource
	witness                  updateColdWitness
	sourceSystem             string
	settings                 updatePGSettings
	walSegmentBytes          uint64
	account, postgresVersion string
	coreVersion              int
	enabled                  bool
	priorDescriptor          string
	bootstrap                string
	profile                  updatePGConfig
}

func (s *updateCommandScope) admitCommandCold(ctx context.Context, earlierBoot bool, service updateAdmissionServiceReader) (updateColdAdmission, error) {
	if s.store.heldByStartingHost() {
		return updateColdAdmission{}, errUpdateStartingHost
	}
	var admission updateColdAdmission
	err := s.withCommandRead(ctx, func() error {
		source := s.store.cold
		root := s.store.hold.directories[0]
		initial, err := source.observeUpdateCold(ctx, nil)
		if err != nil {
			return err
		}
		// Bind pre-barrier custody to the resulting copy plan.
		identities := updateAdmissionIdentities(root)
		witness, err := initial.syncUpdateCold(ctx, earlierBoot)
		if err != nil {
			return err
		}
		for name, before := range identities {
			if !sameUpdateCopySource(witness.plan.source[name], before) {
				return errUpdateColdChanged
			}
		}
		if admission, err = witness.readUpdateAdmissionPG(ctx, root); err != nil {
			return err
		}
		admission.source, admission.witness = source, witness
		admission.enabled, admission.priorDescriptor, err = s.store.readUpdateAdmissionService(ctx, root, service)
		return err
	})
	if err != nil {
		return updateColdAdmission{}, err
	}
	return admission, nil
}

func (s *updateCommandScope) recheckCommandCold(ctx context.Context, admission updateColdAdmission, prep updatePreparation) (updatePGConfig, error) {
	var current updateColdAdmission
	err := s.withCommandRead(ctx, func() error {
		w := admission.witness
		if admission.source != s.store.cold || w.plan == nil {
			return errUpdateColdChanged
		}
		var err error
		if current, err = w.readUpdateAdmissionPG(ctx, s.store.hold.directories[0]); err != nil {
			return err
		}
		if current.sourceSystem != admission.sourceSystem || current.settings != admission.settings ||
			current.walSegmentBytes != admission.walSegmentBytes || current.bootstrap != admission.bootstrap {
			return errUpdateColdChanged
		}
		return w.initial.recheckUpdateCold(ctx, &prep.Fence, true)
	})
	if err != nil {
		return updatePGConfig{}, err
	}
	return current.profile, nil
}

func updateAdmissionIdentities(root *os.File) map[string]unix.Stat_t {
	names := []string{"manifest.json", "run/postgres.password"}
	for _, purpose := range principalCredentialPurposes {
		parts, _ := credentialPathParts(purpose)
		names = append(names, strings.Join(parts, "/"))
	}
	identities := make(map[string]unix.Stat_t, len(names))
	for _, name := range names {
		identities[name], _ = updateCopyStat(root, name)
	}
	return identities
}

func (w updateColdWitness) readUpdateAdmissionPG(ctx context.Context, root *os.File) (updateColdAdmission, error) {
	pg, err := w.measureUpdatePGSource(ctx)
	if err != nil {
		return updateColdAdmission{}, err
	}
	c := w.initial.source.cell
	reader := updateCopySession{ctx: ctx, dir: root}
	expected := w.plan.source["manifest.json"]
	raw, err := reader.readCopyMember("manifest.json", updateStoreMaxBytes, &expected)
	var m Manifest
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return updateColdAdmission{}, errUpdateColdChanged
	}
	password, err := c.password(ctx)
	if err != nil {
		return updateColdAdmission{}, err
	}
	if err := c.validatePrincipalPasswords(ctx, &m); err != nil {
		return updateColdAdmission{}, err
	}
	for name, current := range updateAdmissionIdentities(root) {
		if !sameUpdateCopySource(current, w.plan.source[name]) {
			return updateColdAdmission{}, errUpdateColdChanged
		}
	}
	roles := []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof}
	profile, err := renderUpdatePGConfig(pg.settings, roles)
	if err != nil || !updatePGStartRoles(roles, false) {
		return updateColdAdmission{}, errUpdatePGProfile
	}
	if _, err := updatePGClientConfig(password); err != nil {
		return updateColdAdmission{}, err
	}
	return updateColdAdmission{
		sourceSystem: pg.system, settings: pg.settings, walSegmentBytes: pg.walSegmentBytes, account: m.AccountID, postgresVersion: m.PostgreSQLVersion,
		coreVersion: m.LastVerifiedSchemaVersion, bootstrap: password, profile: profile,
	}, nil
}

func (s updateStore) readUpdateAdmissionService(ctx context.Context, root *os.File, service updateAdmissionServiceReader) (bool, string, error) {
	d, prior, err := readUpdateAdmissionDescriptor(ctx, root, s.scope)
	if err != nil || service == nil {
		return false, "", errUpdateServiceUnverified
	}
	artifacts, err := service(ctx, s.scope)
	if err != nil {
		return false, "", errUpdateServiceUnverified
	}
	for _, state := range [...]updateTxnPresence{artifacts.registration, artifacts.unit, artifacts.link} {
		if state != updateAdmissionAbsent && (state != updateAdmissionOwned || prior == updatePlanNoPriorDescriptor) {
			return false, "", errUpdateServiceUnverified
		}
	}
	if artifacts.registration == updateAdmissionAbsent && artifacts.unit == updateAdmissionAbsent && artifacts.link == updateAdmissionAbsent {
		return false, prior, nil
	}
	if artifacts.inspect == nil {
		return false, "", errUpdateAdmissionManager
	}
	manager, err := artifacts.inspect(ctx, d)
	if errors.Is(err, ErrServiceOwnershipConflict) || manager.Registered && !manager.Owned {
		return false, "", errUpdateServiceUnverified
	}
	if err != nil || !manager.Available {
		return false, "", errUpdateAdmissionManager
	}
	return artifacts.link == updateAdmissionOwned, prior, nil
}

func readUpdateAdmissionDescriptor(ctx context.Context, root *os.File, scope updateStoreScope) (ServiceDescriptor, string, error) {
	var st unix.Stat_t
	var d ServiceDescriptor
	if unix.Fstatat(int(root.Fd()), "service", &st, unix.AT_SYMLINK_NOFOLLOW) == unix.ENOENT {
		return d, updatePlanNoPriorDescriptor, nil
	}
	reader := updateCopySession{ctx: ctx}
	dir, err := reader.openDirectory(root, "service")
	if err != nil {
		return d, "", errUpdateServiceUnverified
	}
	defer func() { _ = dir.Close() }()
	reader.dir = dir
	raw, err := reader.readCopyMember("descriptor.json", updateStoreMaxBytes, nil)
	switch {
	case !updateCopyNamed(root, "service", dir, true):
		return d, "", errUpdateServiceUnverified
	case err == os.ErrNotExist:
		return d, updatePlanNoPriorDescriptor, nil
	case err != nil || jsonv2.Unmarshal(raw, &d, jsonv2.RejectUnknownMembers(true)) != nil ||
		validateServiceDescriptorOwner(d, scope.UID) != nil || d.Root != scope.Root || d.InstallationID != scope.InstallationID ||
		d.Adapter != "systemd-user" || d.Payload.Host != filepath.Join(scope.Root, updateMarkEntry) ||
		d.Payload.Generation != scope.InstallationID+"-1" || d.Payload.Args == nil || len(d.Payload.Args) != 0:
		return ServiceDescriptor{}, "", errUpdateServiceUnverified
	}
	return d, update.Digest(raw), nil
}
