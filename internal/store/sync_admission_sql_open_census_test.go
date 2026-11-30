package store

import (
	"encoding/json"
	"fmt"
)

type syncDOpenShapeField struct {
	name, key string
	value     any
}

const (
	syncDOpenShapePriorID = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	syncDOpenShapeOtherID = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
)

type syncDOpenShapeOmission struct{}

var syncDOpenShapeOmit = syncDOpenShapeOmission{}

func syncDOpenShapeBasis(input *syncDOpenInput, kind string) (syncDOpenObject, syncDOpenObject, syncDOpenObject) {
	prior := syncDOpenObject{"kind": kind}
	dependency := syncDOpenObject{"kind": "operation", "id": syncDOpenShapePriorID}
	dependencies := []syncDOpenObject{dependency}
	switch kind {
	case "optional":
		prior["kind"] = "absent"
	case "absent":
		dependencies = []syncDOpenObject{}
	case "baseline":
		prior["capture_epoch"] = input.incoming["original_capture_epoch"]
		prior["revision_id"] = syncDOpenShapePriorID
		prior["snapshot_id"] = syncDOpenShapeOtherID
		prior["legacy_alias"] = nil
		dependency["kind"] = "baseline_revision"
	case "operation":
		prior["operation_id"] = syncDOpenShapePriorID
	}
	basis := syncDOpenObject{
		"object_generation": syncDOpenSubmitted, "prior": prior, "dependencies": dependencies,
	}
	input.expected["basis"] = basis
	input.expected["submitted_generation"] = syncDOpenSubmitted
	return basis, prior, dependency
}

var syncDOpenShapeFieldGroups = []struct {
	prefix     string
	projection func(*syncDOpenInput) syncDOpenObject
	fields     []syncDOpenShapeField
}{
	{"Incoming", func(in *syncDOpenInput) syncDOpenObject {
		*in = newSyncDOpenInput(in.account, in.realm, in.agent, in.op, "source")
		return in.incoming
	}, []syncDOpenShapeField{
		{"MissingLifecycleEpoch", "original_lifecycle_epoch", syncDOpenShapeOmit},
		{"MissingRestoreMarker", "original_restore_marker", syncDOpenShapeOmit},
		{"MissingCaptureEpoch", "original_capture_epoch", syncDOpenShapeOmit},
		{"MissingInstallation", "original_installation", syncDOpenShapeOmit},
		{"MissingReplica", "original_replica", syncDOpenShapeOmit},
		{"MissingWriteLineage", "original_write_lineage", syncDOpenShapeOmit},
		{"MissingSequence", "original_sequence", syncDOpenShapeOmit},
		{"Extra", "extra", "unexpected"},
		{"NonStringLabel", "original_installation", 1},
		{"BadLabel", "original_installation", " bad"},
		{"BadMarker", "original_restore_marker", "abc"},
		{"LifecycleSyntax", "original_lifecycle_epoch", "01"},
		{"LifecycleRange", "original_lifecycle_epoch", "9007199254740992"},
		{"CaptureSyntax", "original_capture_epoch", "01"},
		{"CaptureZero", "original_capture_epoch", "0"},
		{"CaptureRange", "original_capture_epoch", "9223372036854775808"},
	}},
	{"Expected", func(in *syncDOpenInput) syncDOpenObject { return in.expected }, []syncDOpenShapeField{
		{"MissingTarget", "target_generation", syncDOpenShapeOmit},
		{"TargetNonString", "target_generation", json.Number("11111111111111111111111111111111")},
		{"TargetHex", "target_generation", "abc"},
		{"MissingSubmitted", "submitted_generation", syncDOpenShapeOmit},
		{"MissingSubject", "subject", syncDOpenShapeOmit},
		{"Extra", "extra", true},
	}},
	{"Source", func(in *syncDOpenInput) syncDOpenObject {
		*in = newSyncDOpenInput(in.account, in.realm, in.agent, in.op, "source")
		return in.expected
	}, []syncDOpenShapeField{
		{"KindNonString", "kind", 7},
		{"KindLabel", "kind", " bad"},
	}},
	{"Subject", func(in *syncDOpenInput) syncDOpenObject { return in.subject() }, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"Envelope", "envelope_version", 2},
		{"Protocol", "protocol_version", 2},
		{"Schema", "schema_version", 2},
		{"EnvelopeDecimal", "envelope_version", json.Number("1.0")},
		{"EnvelopeString", "envelope_version", "1"},
		{"ProtocolDecimal", "protocol_version", json.Number("1.0")},
		{"ProtocolString", "protocol_version", "1"},
		{"SchemaDecimal", "schema_version", json.Number("1.0")},
		{"SchemaString", "schema_version", "1"},
		{"FamilyNonString", "family", 1},
		{"FamilyLabel", "family", " bad"},
		{"ContextNonObject", "context", []any{}},
	}},
	{"Context", func(in *syncDOpenInput) syncDOpenObject { return in.subjectContext() }, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"Account", "account_id", "other"},
		{"Realm", "realm_id", "other"},
		{"Agent", "agent_id", "other"},
		{"Capture", "capture_epoch", "2"},
		{"Incarnation", "incarnation", syncDOpenObject{}},
		{"Origin", "origin", syncDOpenObject{}},
		{"ActionsObject", "actions", syncDOpenObject{}},
		{"ActionsMissing", "actions", syncDOpenShapeOmit},
		{"ActionElement", "actions", []any{"scalar"}},
	}},
	{"Action", func(in *syncDOpenInput) syncDOpenObject { return in.action() }, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"DateNonString", "occurred_at", 111},
		{"DateSyntax", "occurred_at", "2026-01-01T00:00:00Z"},
		{"DateZero", "occurred_at", "0001-01-01T00:00:00.000000000Z"},
		{"DateCalendar", "occurred_at", "2026-02-31T00:00:00.000000000Z"},
	}},
	{"Issuer", func(in *syncDOpenInput) syncDOpenObject { return in.issuer }, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"LifecycleNonString", "issuer_lifecycle_epoch", 0},
		{"RestoreNonString", "issuer_restore_marker", json.Number("11111111111111111111111111111111")},
		{"RestoreHex", "issuer_restore_marker", "abc"},
		{"IdentifierNonString", "issuer_id", 111},
		{"IdentifierLabel", "issuer_id", " bad"},
		{"MissingIdentifier", "issuer_id", syncDOpenShapeOmit},
		{"MissingAuthorityStream", "authority_stream", syncDOpenShapeOmit},
		{"AuthorityStreamLabel", "authority_stream", " bad"},
		{"MissingSigningKey", "signing_key_id", syncDOpenShapeOmit},
		{"SigningKeyLabel", "signing_key_id", " bad"},
		{"MissingAuthorityEpoch", "issuer_authority_epoch", syncDOpenShapeOmit},
	}},
	{"Actor", func(in *syncDOpenInput) syncDOpenObject { return in.actor() }, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"PrincipalKind", "principal_kind", "unknown"},
		{"PrincipalNull", "principal_kind", nil},
		{"Agent", "agent_id", "unbound"},
		{"Profile", "access_profile", "restricted"},
		{"PrincipalAgent", "principal_id", "wrong"},
		{"PolicyType", "policy_revision_id", 111},
		{"PolicyLabel", "policy_revision_id", " bad"},
		{"EnrollmentType", "enrollment_generation_id", 111},
		{"EnrollmentLabel", "enrollment_generation_id", " bad"},
		{"GrantType", "grant_id", 111},
		{"GrantLabel", "grant_id", " bad"},
	}},
	{"Basis", func(in *syncDOpenInput) syncDOpenObject {
		basis, _, _ := syncDOpenShapeBasis(in, "absent")
		return basis
	}, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"GenerationNonString", "object_generation", 111},
		{"GenerationMissing", "object_generation", syncDOpenShapeOmit},
		{"DependenciesMissing", "dependencies", syncDOpenShapeOmit},
		{"DependenciesWrongType", "dependencies", syncDOpenObject{}},
		{"PriorNonObject", "prior", 111},
	}},
	{"PriorAbsent", func(in *syncDOpenInput) syncDOpenObject {
		_, prior, _ := syncDOpenShapeBasis(in, "absent")
		return prior
	}, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"MissingKind", "kind", syncDOpenShapeOmit},
		{"UnknownKind", "kind", "unknown"},
	}},
	{"PriorBaseline", func(in *syncDOpenInput) syncDOpenObject {
		_, prior, _ := syncDOpenShapeBasis(in, "baseline")
		return prior
	}, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"Capture", "capture_epoch", "2"},
		{"RevisionNonString", "revision_id", 111},
		{"RevisionHex", "revision_id", "abc"},
		{"SnapshotNonString", "snapshot_id", json.Number("11111111111111111111111111111111")},
		{"SnapshotHex", "snapshot_id", "abc"},
		{"AliasMissing", "legacy_alias", syncDOpenShapeOmit},
		{"AliasNonString", "legacy_alias", json.Number("1111111111111111111111111111111111111111110")},
		{"AliasMalformed", "legacy_alias", "abc"},
	}},
	{"PriorOperation", func(in *syncDOpenInput) syncDOpenObject {
		_, prior, _ := syncDOpenShapeBasis(in, "operation")
		return prior
	}, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"IDNonString", "operation_id", 111},
		{"IDHex", "operation_id", "abc"},
	}},
	{"Dependency", func(in *syncDOpenInput) syncDOpenObject {
		_, _, dependency := syncDOpenShapeBasis(in, "optional")
		return dependency
	}, []syncDOpenShapeField{
		{"Extra", "extra", true},
		{"IDNonString", "id", json.Number("11111111111111111111111111111111")},
		{"IDHex", "id", "abc"},
		{"KindMissing", "kind", syncDOpenShapeOmit},
		{"KindUnknown", "kind", "wrong"},
		{"Self", "id", syncDOp},
		{"BaselineWithoutBaseline", "kind", "baseline_revision"},
	}},
}

func syncDOpenShapeCensus(f syncDBindingFixture, name string) string {
	input := f.openInput("inbound")
	for _, group := range syncDOpenShapeFieldGroups {
		for _, field := range group.fields {
			if name != group.prefix+field.name {
				continue
			}
			object := group.projection(&input)
			if _, omitted := field.value.(syncDOpenShapeOmission); omitted {
				delete(object, field.key)
			} else {
				object[field.key] = field.value
			}
			f.openRefused(input, "D0003", "opening shape census field did not return D0003")
			f.controlCount(0, "opening shape census field left a control row")
			return ""
		}
	}
	return syncDOpenShapeCombinations(f, input, name)
}

func syncDOpenShapeCombinations(f syncDBindingFixture, input syncDOpenInput, name string) string {
	switch name {
	case "IncomingArray", "ExpectedArray", "IssuerArray":
		args := input.args()
		argument := map[string]int{"IncomingArray": 5, "ExpectedArray": 6, "IssuerArray": 7}[name]
		args[argument] = json.RawMessage(`[]`)
		f.openRefusedArgs(args, "D0003", "opening shape census projection array did not return D0003")
		f.controlCount(0, "opening shape census projection array left a control row")
		return ""
	case "InboundUnsupportedFamily", "InboundUnsupportedKind":
		if name == "InboundUnsupportedFamily" {
			input.subject()["family"] = "policy"
		} else {
			input.subject()["kind"] = "preferences.delete"
			input.action()["kind"] = "preferences.delete"
		}
		f.openRejectedTopLevel(input.args(), "D0001", "opening shape census unsupported inbound dispatch did not return D0001")
		return ""
	case "IncomingSequenceSyntax", "IncomingSequenceRange":
		value := map[string]string{"IncomingSequenceSyntax": "00", "IncomingSequenceRange": "9223372036854775808"}[name]
		input.incoming["original_sequence"] = value
		input.subjectContext()["origin"].(syncDOpenObject)["origin_sequence"] = value
	case "SubjectKindNonString", "SubjectKindLabel":
		value := map[string]any{"SubjectKindNonString": 1, "SubjectKindLabel": " bad"}[name]
		input.subject()["kind"] = value
		input.action()["kind"] = value
	case "ContextOperation":
		input.subjectContext()["operation_id"] = syncDOpenShapeOtherID
		input.action()["action_id"] = syncDOpenShapeOtherID
	case "SubmittedNonString", "SubmittedHex":
		input.expected["basis"] = nil
		input.expected["submitted_generation"] = map[string]any{"SubmittedNonString": json.Number("11111111111111111111111111111111"), "SubmittedHex": "abc"}[name]
	case "SubmittedMissingWithNullBasis":
		input.expected["basis"] = nil
		delete(input.expected, "submitted_generation")
	case "ContextActionsLength":
		input.subjectContext()["actions"] = []syncDOpenObject{input.action(), input.action()}
	case "IssuerLifecycleSyntax", "IssuerLifecycleRange":
		value := map[string]string{"IssuerLifecycleSyntax": "01", "IssuerLifecycleRange": "9007199254740992"}[name]
		input.issuer["issuer_lifecycle_epoch"] = value
		input.issuer["issuer_authority_epoch"] = fmt.Sprintf(`{"epoch":"%s","scope":"account"}`, value)
	case "ActorPrincipalLabel", "ActorPrincipalType":
		input.actor()["principal_kind"] = "operator"
		input.actor()["principal_id"] = map[string]any{"ActorPrincipalLabel": " bad", "ActorPrincipalType": 111}[name]
	case "ActorPrincipalOperator", "ActorPrincipalService":
		input.actor()["principal_kind"] = map[string]string{"ActorPrincipalOperator": "operator", "ActorPrincipalService": "service"}[name]
		input.actor()["principal_id"] = "different"
	case "ActorBoundOtherAgent":
		input.actor()["agent_id"] = "fixture-other-agent"
		input.actor()["principal_id"] = "fixture-other-agent"
	case "ActorServiceWrongAgent":
		input.actor()["principal_kind"] = "service"
		input.actor()["principal_id"] = "separate-service"
		input.actor()["agent_id"] = "different-agent"
	case "BasisWrongType":
		input.expected["basis"] = "scalar"
	case "BasisGenerationBothNull":
		basis, _, _ := syncDOpenShapeBasis(&input, "absent")
		basis["object_generation"] = nil
		input.expected["submitted_generation"] = nil
	case "BasisDependenciesRange":
		basis, _, _ := syncDOpenShapeBasis(&input, "absent")
		dependencies := make([]syncDOpenObject, 1025)
		for index := range dependencies {
			dependencies[index] = syncDOpenObject{"kind": "operation", "id": fmt.Sprintf("%032x", index+65536)}
		}
		basis["dependencies"] = dependencies
	case "DependencyNonObject":
		basis, _, _ := syncDOpenShapeBasis(&input, "absent")
		basis["dependencies"] = []any{"scalar"}
	case "DependencyDuplicate":
		basis, _, dependency := syncDOpenShapeBasis(&input, "optional")
		basis["dependencies"] = []syncDOpenObject{dependency, dependency}
	case "DependencyBaselineWrongRevision":
		_, _, dependency := syncDOpenShapeBasis(&input, "baseline")
		dependency["id"] = syncDOpenShapeOtherID
	case "DependencyOperationUnmatched":
		_, _, dependency := syncDOpenShapeBasis(&input, "operation")
		dependency["id"] = syncDOpenShapeOtherID
	case "DependencyWrongTypeForBaseline":
		_, _, dependency := syncDOpenShapeBasis(&input, "baseline")
		dependency["kind"] = "operation"
	default:
		return syncDOpenShapeHealthyCombinations(f, input, name)
	}
	f.openRefused(input, "D0003", "opening shape census combination did not return D0003")
	f.controlCount(0, "opening shape census combination left a control row")
	return ""
}

func syncDOpenShapeHealthyCombinations(f syncDBindingFixture, input syncDOpenInput, name string) string {
	switch name {
	case "DependencyBaselineHealthy":
		syncDOpenShapeBasis(&input, "baseline")
	case "DependencyOperationHealthy":
		syncDOpenShapeBasis(&input, "operation")
	case "DependencyAbsentHealthy":
		syncDOpenShapeBasis(&input, "optional")
	case "ActorAgentHealthy":
		// Preserve the input's canonical agent principal projection.
	case "PriorBaselineAliasHealthy":
		_, prior, _ := syncDOpenShapeBasis(&input, "baseline")
		prior["legacy_alias"] = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	default:
		return "unknown opening shape census leaf"
	}
	got := f.openAccepted(input, "opening shape census healthy control")
	f.assertOpenProjection(got, "absent", nil, 0, "opening shape census healthy control")
	f.assertOpenCapsule(input, got, false, "opening shape census healthy control")
	return ""
}

const syncDOpenShapeCensusNames = `
IncomingArray
ExpectedArray
IssuerArray
InboundUnsupportedFamily
InboundUnsupportedKind
IncomingMissingLifecycleEpoch
IncomingMissingRestoreMarker
IncomingMissingCaptureEpoch
IncomingMissingInstallation
IncomingMissingReplica
IncomingMissingWriteLineage
IncomingMissingSequence
IncomingExtra
IncomingNonStringLabel
IncomingBadLabel
IncomingBadMarker
IncomingLifecycleSyntax
IncomingLifecycleRange
IncomingCaptureSyntax
IncomingCaptureZero
IncomingCaptureRange
ExpectedMissingTarget
ExpectedTargetNonString
ExpectedTargetHex
ExpectedMissingSubmitted
ExpectedMissingSubject
ExpectedExtra
SourceKindNonString
SourceKindLabel
SubjectExtra
SubjectEnvelope
SubjectProtocol
SubjectSchema
SubjectEnvelopeDecimal
SubjectEnvelopeString
SubjectProtocolDecimal
SubjectProtocolString
SubjectSchemaDecimal
SubjectSchemaString
SubjectFamilyNonString
SubjectFamilyLabel
SubjectContextNonObject
ContextExtra
ContextAccount
ContextRealm
ContextAgent
ContextCapture
ContextIncarnation
ContextOrigin
ContextActionsObject
ContextActionsMissing
ContextActionElement
ActionExtra
ActionDateNonString
ActionDateSyntax
ActionDateZero
ActionDateCalendar
IssuerExtra
IssuerLifecycleNonString
IssuerRestoreNonString
IssuerRestoreHex
IssuerIdentifierNonString
IssuerIdentifierLabel
IssuerMissingIdentifier
IssuerMissingAuthorityStream
IssuerAuthorityStreamLabel
IssuerMissingSigningKey
IssuerSigningKeyLabel
IssuerMissingAuthorityEpoch
ActorExtra
ActorPrincipalKind
ActorPrincipalNull
ActorAgent
ActorProfile
ActorPrincipalAgent
ActorPolicyType
ActorPolicyLabel
ActorEnrollmentType
ActorEnrollmentLabel
ActorGrantType
ActorGrantLabel
BasisExtra
BasisGenerationNonString
BasisGenerationMissing
BasisDependenciesMissing
BasisDependenciesWrongType
BasisPriorNonObject
PriorAbsentExtra
PriorAbsentMissingKind
PriorAbsentUnknownKind
PriorBaselineExtra
PriorBaselineCapture
PriorBaselineRevisionNonString
PriorBaselineRevisionHex
PriorBaselineSnapshotNonString
PriorBaselineSnapshotHex
PriorBaselineAliasMissing
PriorBaselineAliasNonString
PriorBaselineAliasMalformed
PriorOperationExtra
PriorOperationIDNonString
PriorOperationIDHex
DependencyExtra
DependencyIDNonString
DependencyIDHex
DependencyKindMissing
DependencyKindUnknown
DependencySelf
DependencyBaselineWithoutBaseline
IncomingSequenceSyntax
IncomingSequenceRange
SubjectKindNonString
SubjectKindLabel
ContextOperation
SubmittedNonString
SubmittedMissingWithNullBasis
SubmittedHex
ContextActionsLength
IssuerLifecycleSyntax
IssuerLifecycleRange
ActorPrincipalLabel
ActorPrincipalType
ActorServiceWrongAgent
ActorPrincipalOperator
ActorPrincipalService
ActorBoundOtherAgent
BasisWrongType
BasisGenerationBothNull
BasisDependenciesRange
DependencyNonObject
DependencyDuplicate
DependencyBaselineWrongRevision
DependencyOperationUnmatched
DependencyWrongTypeForBaseline
DependencyBaselineHealthy
DependencyOperationHealthy
DependencyAbsentHealthy
ActorAgentHealthy
PriorBaselineAliasHealthy
`

const syncDOpenShapeCensusPaths = `
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingArray
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedArray
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerArray
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/InboundUnsupportedFamily
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/InboundUnsupportedKind
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingLifecycleEpoch
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingRestoreMarker
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingCaptureEpoch
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingInstallation
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingReplica
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingWriteLineage
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingMissingSequence
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingNonStringLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingBadLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingBadMarker
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingLifecycleSyntax
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingLifecycleRange
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingCaptureSyntax
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingCaptureZero
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingCaptureRange
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedMissingTarget
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedTargetNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedTargetHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedMissingSubmitted
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedMissingSubject
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ExpectedExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SourceKindNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SourceKindLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectEnvelope
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectProtocol
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectSchema
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectEnvelopeDecimal
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectEnvelopeString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectProtocolDecimal
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectProtocolString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectSchemaDecimal
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectSchemaString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectFamilyNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectFamilyLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectContextNonObject
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextAccount
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextRealm
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextAgent
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextCapture
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextIncarnation
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextOrigin
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextActionsObject
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextActionsMissing
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextActionElement
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActionExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActionDateNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActionDateSyntax
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActionDateZero
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActionDateCalendar
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerLifecycleNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerRestoreNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerRestoreHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerIdentifierNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerIdentifierLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerMissingIdentifier
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerMissingAuthorityStream
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerAuthorityStreamLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerMissingSigningKey
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerSigningKeyLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerMissingAuthorityEpoch
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalKind
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalNull
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorAgent
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorProfile
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalAgent
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPolicyType
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPolicyLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorEnrollmentType
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorEnrollmentLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorGrantType
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorGrantLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisGenerationNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisGenerationMissing
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisDependenciesMissing
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisDependenciesWrongType
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisPriorNonObject
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorAbsentExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorAbsentMissingKind
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorAbsentUnknownKind
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineCapture
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineRevisionNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineRevisionHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineSnapshotNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineSnapshotHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineAliasMissing
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineAliasNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineAliasMalformed
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorOperationExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorOperationIDNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorOperationIDHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyExtra
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyIDNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyIDHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyKindMissing
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyKindUnknown
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencySelf
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyBaselineWithoutBaseline
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingSequenceSyntax
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IncomingSequenceRange
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectKindNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubjectKindLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextOperation
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubmittedNonString
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubmittedMissingWithNullBasis
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/SubmittedHex
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ContextActionsLength
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerLifecycleSyntax
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/IssuerLifecycleRange
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalLabel
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalType
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorServiceWrongAgent
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalOperator
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorPrincipalService
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorBoundOtherAgent
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisWrongType
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisGenerationBothNull
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/BasisDependenciesRange
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyNonObject
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyDuplicate
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyBaselineWrongRevision
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyOperationUnmatched
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyWrongTypeForBaseline
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyBaselineHealthy
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyOperationHealthy
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/DependencyAbsentHealthy
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/ActorAgentHealthy
TestSyncDAdmissionSQL/Bind/OpenShapeCensus/PriorBaselineAliasHealthy
`
