package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"

	"io"

	"path/filepath"
	"runtime"

	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// The operator supplies test roots explicitly. There is no ambient root or
// environment-variable activation, no candidate execution, and no networking.
func trustCommandClock() trust.Clock { return trust.Clock{Now: time.Now().UTC(), Trusted: true} }

type trustCommandFlags struct {
	root, bundle, rootPEM, os, arch, generation string
	channel, identity, dataRoot, pgdata         string
	owned, writes                               repeatedPaths
	revision                                    uint64
	claim                                       trust.HandoffPredecessor
	launchCheck                                 bool
}

type repeatedPaths []string

func (p *repeatedPaths) String() string { return "" }
func (p *repeatedPaths) Set(value string) error {
	if len(*p) >= 64 || len(value) > 1024 {
		return errors.New("invalid_arguments")
	}
	*p = append(*p, value)
	return nil
}

func parseTrustCommand(args []string) (trustCommandFlags, error) {
	var values trustCommandFlags
	f := flag.NewFlagSet("localcellharness trust", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&values.root, "root", "", "explicit absolute private test root")
	f.StringVar(&values.bundle, "component-set-dir", "", "explicit local signed component-set bundle")
	f.StringVar(&values.rootPEM, "trust-root-pem", "", "explicit TEST-ONLY public trust root")
	f.StringVar(&values.os, "os", runtime.GOOS, "declared target OS; no executable is launched")
	f.StringVar(&values.arch, "arch", runtime.GOARCH, "declared target architecture")
	f.StringVar(&values.generation, "generation", "", "explicit payload generation")
	f.StringVar(&values.claim.Generation, "claim-generation", "", "generation that the discarded activation would replace")
	f.Uint64Var(&values.claim.Revision, "claim-revision", 0, "activation revision of that generation")
	f.StringVar(&values.channel, "channel", "", "declared owning channel")
	f.StringVar(&values.identity, "installing-identity", "", "caller-declared installing uid or SID")
	f.StringVar(&values.dataRoot, "data-root", "", "explicit data root for ownership overlap checks")
	f.StringVar(&values.pgdata, "pgdata", "", "explicit PGDATA for ownership overlap checks")
	f.Var(&values.owned, "owned-path", "declared absolute channel-owned path; repeat up to 64")
	f.Var(&values.writes, "write-path", "candidate absolute write path; repeat up to 64")
	f.Uint64Var(&values.revision, "revision", 0, "next explicit channel receipt revision")
	f.BoolVar(&values.launchCheck, "launch-check", false, "verify payload identity after activation; does not launch")
	if f.Parse(args) != nil || f.NArg() != 0 {
		return values, errors.New("invalid_arguments")
	}
	if values.rootPEM == "" {
		return values, trust.ReasonNoTrustRoot
	}
	if !filepath.IsAbs(values.root) || values.root != filepath.Clean(values.root) || values.bundle == "" {
		return values, errors.New("invalid_arguments")
	}
	return values, nil
}

func readHarnessPublicRoot(path string) (trust.PublicKey, error) {
	raw, err := trust.ReadPublicKeyInput(path)
	if err != nil {
		return trust.PublicKey{}, err
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "TEST-ONLY PUBLIC KEY" || len(rest) != 0 || len(block.Headers) != 0 {
		return trust.PublicKey{}, trust.ReasonInvalidKey
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return trust.PublicKey{}, trust.ReasonInvalidKey
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return trust.PublicKey{}, trust.ReasonInvalidKey
	}
	return trust.PublicKeyFromRSA(key)
}

type harnessBundle struct {
	rootKey trust.PublicKey
	trust.SetBundle
}

func loadHarnessBundle(values trustCommandFlags, clock trust.Clock, acquire bool) (harnessBundle, error) {
	key, err := readHarnessPublicRoot(values.rootPEM)
	if err != nil {
		return harnessBundle{}, err
	}
	bundle, err := trust.ReadSetDirectory(values.bundle, values.root, []trust.PublicKey{key}, clock, "", values.os, values.arch, acquire)
	return harnessBundle{key, bundle}, err
}

func runInstallationCreate(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("installation create", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("root", "", "explicit absolute private test root")
	id := flags.String("id", "", "installation identifier")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *root == "" || *id == "" {
		return errors.New("invalid_arguments")
	}
	if err := trust.CreateInstallation(ctx, *root, *id); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Operation string `json:"operation"`
		State     string `json:"state"`
	}{"installation create", "done"})
}

func runTrustCommand(ctx context.Context, args []string, out io.Writer, clock trust.Clock) error {
	if len(args) < 2 {
		return errors.New("invalid_arguments")
	}
	group, action := args[0], args[1]
	if group == "installation" && action == "create" {
		return runInstallationCreate(ctx, args[2:], out)
	}
	if (group != "payload" || (action != "stage" && action != "activate" && action != "retire" && action != "discard" && action != "inspect")) &&
		(group != "channel" || (action != "receipt" && action != "inspect" && action != "preflight")) {
		return errors.New("invalid_arguments")
	}
	values, err := parseTrustCommand(args[2:])
	if err != nil {
		return err
	}
	if values.launchCheck && (group != "payload" || action != "activate") {
		return errors.New("invalid_arguments")
	}
	if group == "payload" && (values.channel != "" || values.identity != "" || values.revision != 0 || len(values.owned) != 0 || len(values.writes) != 0 || values.dataRoot != "" || values.pgdata != "") {
		return errors.New("invalid_arguments")
	}
	if group == "payload" && (action == "stage" || action == "inspect") && values.generation != "" {
		return errors.New("invalid_arguments")
	}
	if group == "channel" && (values.generation != "" || (action != "receipt" && (values.channel != "" || values.identity != "" || values.revision != 0 || len(values.owned) != 0))) {
		return errors.New("invalid_arguments")
	}
	if group == "channel" && ((action != "preflight" && len(values.writes) != 0) || (action == "preflight" && len(values.writes) == 0)) {
		return errors.New("invalid_arguments")
	}
	if group == "channel" && action == "receipt" && (values.channel == "" || values.identity == "" || values.revision == 0) {
		return errors.New("invalid_arguments")
	}
	if group == "payload" && (action == "activate" || action == "retire" || action == "discard") && values.generation == "" {
		return errors.New("invalid_arguments")
	}
	if group == "payload" && action == "discard" {
		if values.claim.Generation == "" || values.claim.Revision == 0 {
			return errors.New("invalid_arguments")
		}
	} else if values.claim != (trust.HandoffPredecessor{}) {
		return errors.New("invalid_arguments")
	}
	if err := ctx.Err(); err != nil {
		return errors.New("operation_canceled")
	}
	bundle, err := loadHarnessBundle(values, clock, group == "payload" && action == "stage")
	if err != nil {
		return err
	}
	if group == "channel" {
		return runChannelTrustCommand(ctx, action, values, bundle, out, clock)
	}
	return runPayloadTrustCommand(ctx, action, values, bundle, out, clock)
}

func runPayloadTrustCommand(ctx context.Context, action string, values trustCommandFlags, bundle harnessBundle, out io.Writer, clock trust.Clock) error {
	switch action {
	case "stage":
		if _, err := trust.StageGeneration(ctx, bundle.Verifier, bundle.State, bundle.Set, bundle.Platform.Components, bundle.Archives, values.root); err != nil {
			return err
		}
	case "activate":
		if err := checkHarnessGeneration(values, bundle, clock); err != nil {
			return err
		}
		payload, receipt, err := trust.Activate(ctx, values.root, values.generation, clock)
		if err != nil {
			return err
		}
		if values.launchCheck {
			if err := trust.VerifyPayloadIdentity(payload, receipt); err != nil {
				return err
			}
		}
	case "retire":
		if err := checkHarnessGeneration(values, bundle, clock); err != nil {
			return err
		}
		if err := trust.Retire(ctx, values.root, values.generation); err != nil {
			return err
		}
	case "discard":
		// Unlike activate and retire, this does not check the generation
		// against the bundle: one that no longer loads can be discarded too.
		if err := trust.DiscardPendingActivation(ctx, values.root, values.generation, values.claim); err != nil {
			return err
		}
	case "inspect":
		journal, err := trust.InspectHandoff(ctx, values.root)
		if err != nil {
			return err
		}
		counts := map[string]int{}
		for _, record := range journal.Generations {
			counts[record.State]++
		}
		return json.NewEncoder(out).Encode(struct {
			States map[string]int `json:"states"`
		}{counts})
	}
	return json.NewEncoder(out).Encode(struct {
		Operation string `json:"operation"`
		State     string `json:"state"`
	}{"payload " + action, "done"})
}

func checkHarnessGeneration(values trustCommandFlags, bundle harnessBundle, clock trust.Clock) error {
	generation, err := trust.LoadGeneration(values.root, values.generation)
	if err != nil {
		return err
	}
	if !bytes.Equal(generation.Document, bundle.Set.Document) || !bytes.Equal(generation.Envelope, bundle.Set.Envelope) {
		return trust.ReasonMixedSet
	}
	state := trust.NewMemoryState()
	if err := state.Update(func(s *trust.StateSnapshot) error { *s = generation.Trust; return nil }); err != nil {
		return err
	}
	v := trust.NewVerifier(trust.Options{Roots: []trust.PublicKey{bundle.rootKey}, State: state, Clock: clock, OS: values.os, Arch: values.arch})
	if outcome := v.AcceptForOfflineStart(generation.Document, generation.Envelope); !outcome.Accepted {
		return outcome.Reason
	}
	return nil
}

func runChannelTrustCommand(ctx context.Context, action string, values trustCommandFlags, bundle harnessBundle, out io.Writer, clock trust.Clock) error {
	if action == "receipt" {
		digest := sha256.Sum256(bundle.Set.Document)
		receipt := trust.ChannelReceipt{Channel: values.channel, OwnedPaths: values.owned, InstallingIdentity: values.identity, DeclaredAt: clock.Now, Revision: values.revision,
			ComponentSet: &trust.ComponentSetIdentity{ManifestDigest: hex.EncodeToString(digest[:]), Channel: bundle.Manifest.Channel, Sequence: bundle.Manifest.ReleaseSequence, Tag: bundle.Manifest.ReleaseTag}}
		if err := trust.WriteChannelReceipt(ctx, values.root, receipt); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(struct {
			Operation string `json:"operation"`
			State     string `json:"state"`
		}{"channel receipt", "done"})
	}
	receipt, err := trust.ReadChannelReceipt(values.root)
	if err != nil {
		return err
	}
	dataRoot, pgdata := values.dataRoot, values.pgdata
	if dataRoot == "" {
		dataRoot = values.root
	}
	if pgdata == "" {
		pgdata = filepath.Join(values.root, "pg")
	}
	adapter := trust.NewChannelAdapter(receipt.Channel, trust.ChannelLayout{DataRoot: dataRoot, PGDATA: pgdata, PayloadRoot: filepath.Join(values.root, "payload")})
	if action == "inspect" {
		observation, err := adapter.Inspect(ctx, receipt)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(observation)
	}
	decision, err := adapter.PreflightUpdate(ctx, receipt, trust.ChannelCandidate{WritePaths: values.writes})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(decision)
}

// Keep a single fixed output vocabulary even if an implementation later adds
// caller-valued error detail. Current trust reasons are already value-free.
func safeTrustError(err error) error {
	if err == nil {
		return nil
	}
	for _, character := range err.Error() {
		if character != '_' && (character < 'a' || character > 'z') {
			return errors.New("trust_operation_refused")
		}
	}
	return err
}
