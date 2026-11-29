package syncprotocol

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// wireObject checks the closed shape before any field is interpreted.
// Required keys are supplied in canonical order.
func wireObject(v Value, keys ...string) (map[string]Value, error) {
	data := v.open()
	if data.kind != '{' {
		return nil, CodecError{invalidType}
	}
	obj := data.object
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		if _, ok := slices.BinarySearch(keys, key); !ok {
			return nil, CodecError{unknownField}
		}
	}
	for _, key := range keys {
		if _, ok := obj[key]; !ok {
			return nil, CodecError{missingField}
		}
	}
	return obj, nil
}

// wireField keeps the first failure when fields are read in canonical order.
func wireField[T any](err *error, v Value, decode func(Value) (T, error)) T {
	var result T
	if *err == nil {
		result, *err = decode(v)
	}
	return result
}

func wireString(v Value) (string, error) {
	if d := v.open(); d.kind == '"' {
		return d.text, nil
	}
	return "", CodecError{invalidType}
}

func wireVersion(v Value) (uint32, error) {
	d := v.open()
	if d.kind != '0' {
		return 0, CodecError{invalidType}
	}
	if d.text != "1" {
		return 0, CodecError{unsupportedVersion}
	}
	return 1, nil
}

func objectValue(obj map[string]Value) Value { return Value{seal(valueData{kind: '{', object: obj})} }
func arrayValue(items []Value) Value         { return Value{seal(valueData{kind: '[', array: items})} }
func nullValue() Value                       { return Value{seal(valueData{kind: 'n'})} }
func stringValue(s string) Value             { return Value{seal(valueData{kind: '"', text: s})} }

func versionValue(version uint32) Value {
	text := strconv.FormatUint(uint64(version), 10)
	return Value{seal(valueData{kind: '0', text: text, decimal: decimalData{digits: text}})}
}

func textDecoder[T any](decode func(string) (T, error)) func(Value) (T, error) {
	return func(v Value) (T, error) {
		text, err := wireString(v)
		if err != nil {
			var zero T
			return zero, err
		}
		return decode(text)
	}
}

func idValue(id [16]byte) Value    { return stringValue(fixedIDText(id)) }
func counterValue(n Counter) Value { return stringValue(strconv.FormatUint(uint64(n), 10)) }

func optionalValue[T any](p *T, encode func(T) Value) Value {
	if p == nil {
		return nullValue()
	}
	return encode(*p)
}

func textValue[T ~string](s T) Value { return stringValue(string(s)) }

func incarnationValue(i Incarnation) Value {
	return objectValue(map[string]Value{"lifecycle_epoch": counterValue(i.LifecycleEpoch), "restore_marker": idValue(i.RestoreMarker)})
}

func contextValue(c Context) Value {
	actions := make([]Value, len(c.Actions))
	for i, a := range c.Actions {
		stamp := ""
		if a.OccurredAt.open != nil {
			stamp = a.OccurredAt.open()
		}
		actions[i] = objectValue(map[string]Value{
			"action_id": idValue(a.ActionID), "kind": stringValue(a.Kind), "occurred_at": stringValue(stamp),
		})
	}
	actor := c.Actor
	return objectValue(map[string]Value{
		"account_id": textValue(c.AccountID), "actions": arrayValue(actions),
		"actor": objectValue(map[string]Value{
			"access_profile": stringValue(actor.AccessProfile), "agent_id": optionalValue(actor.AgentID, textValue[AgentID]),
			"enrollment_generation_id": textValue(actor.EnrollmentGenerationID), "grant_id": textValue(actor.GrantID),
			"policy_revision_id": textValue(actor.PolicyRevisionID), "principal_id": textValue(actor.PrincipalID),
			"principal_kind": textValue(actor.PrincipalKind),
		}),
		"agent_id": textValue(c.AgentID), "capture_epoch": counterValue(c.CaptureEpoch), "incarnation": incarnationValue(c.Incarnation),
		"operation_id": idValue(c.OperationID), "origin": objectValue(map[string]Value{
			"installation_id": textValue(c.Origin.InstallationID), "origin_sequence": counterValue(c.Origin.OriginSequence),
			"replica_id": textValue(c.Origin.ReplicaID), "write_lineage_id": textValue(c.Origin.WriteLineageID),
		}), "realm_id": textValue(c.RealmID),
	})
}

func documentValue(d PreferenceDocument) Value {
	return objectValue(map[string]Value{"schema": stringValue(d.Schema), "theme": stringValue(d.Theme)})
}

func payloadValue(p PreferencePayload) Value {
	return objectValue(map[string]Value{"adapter_version": versionValue(p.AdapterVersion), "document": documentValue(p.Document)})
}

func priorValue(p Prior) Value {
	data := priorData{}
	if p.open != nil {
		data = p.open()
	}
	fields := map[string]Value{"kind": stringValue(data.kind)}
	switch data.kind {
	case "baseline":
		b := data.baseline
		fields["capture_epoch"] = counterValue(b.CaptureEpoch)
		fields["legacy_alias"] = optionalValue(b.LegacyAlias, aliasValue)
		fields["revision_id"] = idValue(b.RevisionID)
		fields["snapshot_id"] = idValue(b.SnapshotID)
	case "operation":
		fields["operation_id"] = idValue(data.operation)
	case "deleted":
		fields["deletion_generation"] = idValue(data.generation)
		fields["deletion_operation_id"] = idValue(data.operation)
	}
	return objectValue(fields)
}

func dependenciesValue(dependencies []Dependency) Value {
	members := make([]Value, len(dependencies))
	for i, d := range dependencies {
		members[i] = objectValue(map[string]Value{"id": idValue(d.ID), "kind": textValue(d.Kind)})
	}
	return arrayValue(members)
}

func envelopeValue(f EnvelopeFields) Value {
	return objectValue(map[string]Value{
		"basis": objectValue(map[string]Value{
			"dependencies": dependenciesValue(f.Basis.Dependencies), "object_generation": idValue(f.Basis.ObjectGeneration),
			"prior": priorValue(f.Basis.Prior),
		}),
		"context": contextValue(f.Context), "envelope_version": versionValue(f.EnvelopeVersion),
		"family": stringValue(f.Family), "kind": stringValue(f.Kind), "payload": payloadValue(f.Payload),
		"protocol_version": versionValue(f.ProtocolVersion), "schema_version": versionValue(f.SchemaVersion),
	})
}

func preferenceResultValue(r PreferenceResult) Value {
	return objectValue(map[string]Value{
		"context": contextValue(r.Context), "object_generation": idValue(r.ObjectGeneration), "payload": payloadValue(r.Payload),
	})
}

func validLabel(s string, maxBytes int, punctuation string) bool {
	if len(s) == 0 || len(s) > maxBytes {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if asciiDigit(b) || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' {
			continue
		}
		if i == 0 || !strings.ContainsRune(punctuation, rune(b)) {
			return false
		}
	}
	return true
}

func label[T ~string](v Value) (T, error) {
	s, err := wireString(v)
	if err == nil && !validLabel(s, 128, "_.:-") {
		err = CodecError{invalidIdentifier}
	}
	return T(s), err
}

func wireNullable[T any](v Value, read func(Value) (T, error)) (*T, error) {
	if v.open().kind == 'n' {
		return nil, nil
	}
	out, err := read(v)
	return &out, err
}

func counter(v Value, minValue, maxValue Counter) (Counter, error) {
	s, err := wireString(v)
	if err != nil {
		return 0, err
	}
	if !allDigits(s) || len(s) > 1 && s[0] == '0' {
		return 0, CodecError{invalidValue}
	}
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil || Counter(n) < minValue || Counter(n) > maxValue {
		return 0, CodecError{invalidValue}
	}
	return Counter(n), nil
}

func captureCounter(v Value) (Counter, error)   { return counter(v, 1, 1<<63-1) }
func sequenceCounter(v Value) (Counter, error)  { return counter(v, 0, 1<<63-1) }
func lifecycleCounter(v Value) (Counter, error) { return counter(v, 0, maxLifecycleEpoch) }

func literal(v Value, want string, code codecCode) (string, error) {
	s, err := wireString(v)
	if err == nil && s != want {
		err = CodecError{code}
	}
	return s, err
}

func unionKind(v Value) (string, error) {
	d := v.open()
	if d.kind != '{' {
		return "", CodecError{invalidType}
	}
	kind, ok := d.object["kind"]
	if !ok {
		return "", CodecError{missingField}
	}
	return wireString(kind)
}

func (v Value) hasKind(kind byte) bool { return v.open != nil && v.open().kind == kind }

// Preference wire readers keep closed field layouts and field ordering with the canonical tree.
func actorFromWire(v Value) (Actor, error) {
	obj, err := wireObject(v, "access_profile", "agent_id", "enrollment_generation_id", "grant_id", "policy_revision_id", "principal_id", "principal_kind")
	a := Actor{
		AccessProfile:          wireField(&err, obj["access_profile"], readFull),
		AgentID:                wireField(&err, obj["agent_id"], func(v Value) (*AgentID, error) { return wireNullable(v, label[AgentID]) }),
		EnrollmentGenerationID: wireField(&err, obj["enrollment_generation_id"], label[EnrollmentID]),
		GrantID:                wireField(&err, obj["grant_id"], label[GrantID]),
		PolicyRevisionID:       wireField(&err, obj["policy_revision_id"], label[PolicyRevisionID]),
		PrincipalID:            wireField(&err, obj["principal_id"], label[PrincipalID]),
		PrincipalKind:          PrincipalKind(wireField(&err, obj["principal_kind"], wireString)),
	}
	return a, err
}

func contextFromWire(v Value) (Context, error) {
	obj, err := wireObject(v, "account_id", "actions", "actor", "agent_id", "capture_epoch", "incarnation", "operation_id", "origin", "realm_id")
	c := Context{
		AccountID:    wireField(&err, obj["account_id"], label[AccountID]),
		Actions:      wireField(&err, obj["actions"], readActions),
		Actor:        wireField(&err, obj["actor"], readActor),
		AgentID:      wireField(&err, obj["agent_id"], label[AgentID]),
		CaptureEpoch: wireField(&err, obj["capture_epoch"], captureCounter),
		Incarnation:  wireField(&err, obj["incarnation"], readIncarnation),
		OperationID:  wireField(&err, obj["operation_id"], fixedID[OperationID]),
		Origin:       wireField(&err, obj["origin"], readOrigin),
		RealmID:      wireField(&err, obj["realm_id"], label[RealmID]),
	}
	return c, err
}

func envelopeFromWire(v Value) (EnvelopeFields, error) {
	obj, err := wireObject(v, "basis", "context", "envelope_version", "family", "kind", "payload", "protocol_version", "schema_version")
	f := EnvelopeFields{
		Basis:           wireField(&err, obj["basis"], readBasis),
		Context:         wireField(&err, obj["context"], readContext),
		EnvelopeVersion: wireField(&err, obj["envelope_version"], wireVersion),
		Family:          wireField(&err, obj["family"], readFamily),
		Kind:            wireField(&err, obj["kind"], readPut),
		Payload:         wireField(&err, obj["payload"], readPayload),
		ProtocolVersion: wireField(&err, obj["protocol_version"], wireVersion),
		SchemaVersion:   wireField(&err, obj["schema_version"], wireVersion),
	}
	return f, err
}

func readActions(v Value) ([]Action, error) {
	d := v.open()
	if d.kind != '[' {
		return nil, CodecError{invalidType}
	}
	if len(d.array) != 1 {
		return nil, CodecError{invalidValue}
	}
	obj, err := wireObject(d.array[0], "action_id", "kind", "occurred_at")
	a := Action{
		ActionID:   wireField(&err, obj["action_id"], fixedID[OperationID]),
		Kind:       wireField(&err, obj["kind"], readPut),
		OccurredAt: wireField(&err, obj["occurred_at"], textDecoder(ParseTimestamp)),
	}
	return []Action{a}, err
}

func readIncarnation(v Value) (Incarnation, error) {
	obj, err := wireObject(v, "lifecycle_epoch", "restore_marker")
	out := Incarnation{
		LifecycleEpoch: wireField(&err, obj["lifecycle_epoch"], lifecycleCounter),
		RestoreMarker:  wireField(&err, obj["restore_marker"], fixedID[RestoreMarker]),
	}
	return out, err
}

func readOrigin(v Value) (Origin, error) {
	obj, err := wireObject(v, "installation_id", "origin_sequence", "replica_id", "write_lineage_id")
	out := Origin{
		InstallationID: wireField(&err, obj["installation_id"], label[InstallationID]),
		OriginSequence: wireField(&err, obj["origin_sequence"], sequenceCounter),
		ReplicaID:      wireField(&err, obj["replica_id"], label[ReplicaID]),
		WriteLineageID: wireField(&err, obj["write_lineage_id"], label[LineageID]),
	}
	return out, err
}

func readDocument(v Value) (PreferenceDocument, error) {
	obj, err := wireObject(v, "schema", "theme")
	out := PreferenceDocument{Schema: wireField(&err, obj["schema"], readSchema), Theme: wireField(&err, obj["theme"], readTheme)}
	return out, err
}

func readPayload(v Value) (PreferencePayload, error) {
	obj, err := wireObject(v, "adapter_version", "document")
	out := PreferencePayload{AdapterVersion: wireField(&err, obj["adapter_version"], wireVersion), Document: wireField(&err, obj["document"], readDocument)}
	return out, err
}

func readPrior(v Value) (Prior, error) {
	kind, err := unionKind(v)
	if err != nil {
		return Prior{}, err
	}
	switch kind {
	case "absent":
		_, err = wireObject(v, "kind")
		return AbsentPrior(), err
	case "baseline":
		obj, err := wireObject(v, "capture_epoch", "kind", "legacy_alias", "revision_id", "snapshot_id")
		evidence := BaselineEvidence{
			CaptureEpoch: wireField(&err, obj["capture_epoch"], captureCounter),
			LegacyAlias:  wireField(&err, obj["legacy_alias"], func(v Value) (*LegacyBaselineAlias, error) { return wireNullable(v, readAlias) }),
			RevisionID:   wireField(&err, obj["revision_id"], fixedID[RevisionID]),
			SnapshotID:   wireField(&err, obj["snapshot_id"], fixedID[SnapshotID]),
		}
		return BaselinePrior(evidence), err
	case "operation":
		obj, err := wireObject(v, "kind", "operation_id")
		id := wireField(&err, obj["operation_id"], fixedID[OperationID])
		return OperationPrior(id), err
	case "deleted":
		obj, err := wireObject(v, "deletion_generation", "deletion_operation_id", "kind")
		g := wireField(&err, obj["deletion_generation"], fixedID[GenerationID])
		id := wireField(&err, obj["deletion_operation_id"], fixedID[OperationID])
		return DeletedPrior(g, id), err
	default:
		return Prior{}, CodecError{invalidValue}
	}
}

func readBasis(v Value) (PreferenceBasis, error) {
	obj, err := wireObject(v, "dependencies", "object_generation", "prior")
	out := PreferenceBasis{
		Dependencies:     wireField(&err, obj["dependencies"], readDependencies),
		ObjectGeneration: wireField(&err, obj["object_generation"], fixedID[GenerationID]),
		Prior:            wireField(&err, obj["prior"], readPrior),
	}
	return out, err
}

func dependenciesFromWire(v Value) ([]Dependency, error) {
	d := v.open()
	if d.kind != '[' {
		return nil, CodecError{invalidType}
	}
	out := make([]Dependency, len(d.array))
	for i, member := range d.array {
		obj, err := wireObject(member, "id", "kind")
		out[i] = Dependency{ID: wireField(&err, obj["id"], fixedID[[16]byte]), Kind: wireField(&err, obj["kind"], readDependencyKind)}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func compareDependencies(a, b Dependency) int {
	// "id" is the first canonical key, and fixed lowercase hex preserves byte order.
	if order := slices.Compare(a.ID[:], b.ID[:]); order != 0 {
		return order
	}
	return strings.Compare(string(a.Kind), string(b.Kind))
}

func readDependencies(v Value) ([]Dependency, error) {
	out, err := dependenciesFromWire(v)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, compareDependencies)
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			return nil, CodecError{duplicateField}
		}
	}
	return out, nil
}

func fixedID[T ~[16]byte](v Value) (T, error) {
	var id T
	s, err := wireString(v)
	if err != nil {
		return id, err
	}
	if len(s) != 32 || strings.ToLower(s) != s {
		return id, CodecError{invalidIdentifier}
	}
	if _, err := decodeFixedID(id[:], s); err != nil {
		return T{}, CodecError{invalidIdentifier}
	}
	return id, nil
}

func decodePreferenceDocument(document []byte, limits Limits) (PreferenceDocument, error) {
	rawLimits := limits
	if err := limits.validate(); err != nil {
		return PreferenceDocument{}, err
	}
	rawLimits.MaxInputBytes = min(limits.MaxInputBytes, 4096)
	v, err := ParseTypedJSON(document, rawLimits)
	if err != nil {
		return PreferenceDocument{}, err
	}
	d, err := readDocument(v)
	if err != nil {
		return PreferenceDocument{}, err
	}
	if _, err := CanonicalTypedJSON(v, limits); err != nil {
		return PreferenceDocument{}, err
	}
	return d, nil
}

func readDependencyKind(v Value) (DependencyKind, error) {
	s, err := wireString(v)
	if err == nil && s != "operation" && s != "baseline_revision" {
		err = CodecError{invalidValue}
	}
	return DependencyKind(s), err
}

func checkComparisonKey(id ComparisonKeyID) error {
	if id == "local-capture-v1" {
		return CodecError{legacyUnsupported}
	}
	if !validLabel(string(id), 128, "_.:-") {
		return CodecError{invalidIdentifier}
	}
	return nil
}
