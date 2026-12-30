package update

import (
	"strconv"
	"strings"
)

// StableOwner retains the evidence for each installation owner projection.
type StableOwner struct {
	InstallationID, UID, Root, Host, CreatedAt string
	LayoutVersion, PrincipalLayoutVersion      int
	PrincipalRoles                             []string
	Database, Role                             string
}

// OwnerEvidence holds the digests of the four independent owner projections.
type OwnerEvidence struct{ Identity, Directory, Host, Configuration string }

// Evidence encodes byte lengths and preserves the order of principal roles.
func (o StableOwner) Evidence() OwnerEvidence {
	configuration := []string{o.CreatedAt, strconv.Itoa(o.LayoutVersion), strconv.Itoa(o.PrincipalLayoutVersion),
		o.Database, o.Role, strconv.Itoa(len(o.PrincipalRoles))}
	return OwnerEvidence{
		Identity:      Digest([]byte(ownerMember("identity", o.InstallationID, o.UID))),
		Directory:     Digest([]byte(ownerMember("directory", o.Root))),
		Host:          Digest([]byte(ownerMember("host", o.UID, o.Host))),
		Configuration: Digest([]byte(ownerMember("configuration", append(configuration, o.PrincipalRoles...)...))),
	}
}

func ownerMember(member string, values ...string) string {
	var b strings.Builder
	b.WriteString("witself-localcell-update-owner-v1-" + member + "\x00")
	for _, value := range values {
		b.WriteString(strconv.Itoa(len(value)))
		b.WriteByte(':')
		b.WriteString(value)
	}
	return b.String()
}

// PreparationWitness identifies the original preparer's boot and process.
type PreparationWitness struct {
	BootID, StartIdentity string
	PID                   int
}

// EvaluatorIdentity identifies the observer's own process independently.
type EvaluatorIdentity PreparationWitness

// PreparationWitnessFromLinuxLease converts the existing colon-delimited records.
func PreparationWitnessFromLinuxLease(boot, start string, pid int) (PreparationWitness, bool) {
	uuid, bootOK := strings.CutPrefix(boot, "linux:")
	ticks, startOK := strings.CutPrefix(start, boot+":")
	witness := PreparationWitness{BootID: "linux-" + uuid, PID: pid, StartIdentity: "linux-" + uuid + "-" + ticks}
	if !bootOK || !startOK || !witness.Valid() {
		return PreparationWitness{}, false
	}
	return witness, true
}

// Valid requires a matching Linux boot UUID and a positive, canonical tick count.
func (w PreparationWitness) Valid() bool {
	uuid, bootOK := strings.CutPrefix(w.BootID, "linux-")
	ticks, startOK := strings.CutPrefix(w.StartIdentity, w.BootID+"-")
	start, err := strconv.ParseUint(ticks, 10, 64)
	return w.PID > 0 && bootOK && startOK && err == nil && start > 0 && strconv.FormatUint(start, 10) == ticks &&
		len(uuid) == 36 && uuid[8] == '-' && uuid[13] == '-' && uuid[18] == '-' && uuid[23] == '-' &&
		strings.Count(uuid, "-") == 4 && strings.Trim(uuid, "0123456789abcdef-") == ""
}
