package lockfile

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// Principal classifies an entry relative to the supplied user and system.
type Principal uint8

// The Principal constants classify access entries as user, system, or unknown.
const (
	UnknownPrincipal Principal = iota
	UserPrincipal
	SystemPrincipal
)

// ACE is an access-control entry projected from a descriptor.
type ACE struct {
	Principal Principal
	Rights    uint32
	Flags     uint8
	Kind      uint8
}

// Policy holds the descriptor projection and the object metadata for an ordinary full access check.
type Policy struct {
	Valid            bool
	OwnerUser        bool
	Protected        bool
	DACLPresent      bool
	UserIsSystem     bool
	ACEs             []ACE
	Reparse          bool
	AncestorReparse  bool
	Directory        bool
	WantDirectory    bool
	Identity         [3]uint64
	ObservedIdentity [3]uint64
}

// FullAccess is the exact access mask required by the ordinary policy.
const FullAccess uint32 = 0x1f01ff

var errPrivatePolicy = errors.New("invalid private record policy")

// CheckFullAccess requires ordinary full access for the user and system.
func (p Policy) CheckFullAccess() error {
	if !p.Valid || !p.OwnerUser || !p.Protected || !p.DACLPresent || p.Reparse || p.AncestorReparse || p.Directory != p.WantDirectory || p.Identity != p.ObservedIdentity {
		return errPrivatePolicy
	}
	want := 2
	if p.UserIsSystem {
		want = 1
	}
	if len(p.ACEs) != want {
		return errPrivatePolicy
	}
	seen := map[Principal]bool{}
	for _, ace := range p.ACEs {
		if ace.Kind != 0 || ace.Flags != 0 || ace.Rights != FullAccess || (ace.Principal != UserPrincipal && ace.Principal != SystemPrincipal) || seen[ace.Principal] {
			return errPrivatePolicy
		}
		seen[ace.Principal] = true
	}
	if !seen[UserPrincipal] || (!p.UserIsSystem && !seen[SystemPrincipal]) {
		return errPrivatePolicy
	}
	return nil
}

// Serialized SECURITY_DESCRIPTOR_CONTROL flags and ACCESS_ALLOWED_ACE_TYPE.
const (
	descriptorSelfRelative     uint16 = 0x8000 // SE_SELF_RELATIVE
	descriptorDACLProtected    uint16 = 0x1000 // SE_DACL_PROTECTED
	descriptorDACLPresent      uint16 = 0x0004 // SE_DACL_PRESENT
	descriptorAccessAllowedACE byte   = 0
)

func descriptorSID(b []byte, offset int) ([]byte, bool) {
	if offset < 0 || offset > len(b)-8 || b[offset] != 1 || b[offset+1] > 15 {
		return nil, false
	}
	length := 8 + int(b[offset+1])*4
	if length > len(b)-offset {
		return nil, false
	}
	return b[offset : offset+length], true
}

// DecodePolicy projects a bounded self-relative security descriptor using the
// supplied user and system SID bytes. It retains no native descriptor or SID.
func DecodePolicy(b, userBytes, systemBytes []byte) (Policy, error) {
	p := Policy{}
	if len(b) < 20 || b[0] != 1 {
		return p, errPrivatePolicy
	}
	control := binary.LittleEndian.Uint16(b[2:4])
	if control&descriptorSelfRelative == 0 {
		return p, errPrivatePolicy
	}
	ownerOffset := int(binary.LittleEndian.Uint32(b[4:8]))
	aclOffset := int(binary.LittleEndian.Uint32(b[16:20]))
	if ownerOffset < 20 || ownerOffset%4 != 0 || aclOffset < 20 || aclOffset%4 != 0 || aclOffset > len(b)-8 {
		return p, errPrivatePolicy
	}
	owner, ok := descriptorSID(b, ownerOffset)
	if !ok {
		return p, errPrivatePolicy
	}
	// Validate all optional offsets too, even though this query requests only
	// owner and DACL. No offset may point into the descriptor's fixed header.
	groupOffset := int(binary.LittleEndian.Uint32(b[8:12]))
	if groupOffset != 0 {
		if groupOffset < 20 || groupOffset%4 != 0 {
			return p, errPrivatePolicy
		}
		if _, ok := descriptorSID(b, groupOffset); !ok {
			return p, errPrivatePolicy
		}
	}
	if binary.LittleEndian.Uint32(b[12:16]) != 0 {
		return p, errPrivatePolicy
	}
	aclSize := int(binary.LittleEndian.Uint16(b[aclOffset+2 : aclOffset+4]))
	count := int(binary.LittleEndian.Uint16(b[aclOffset+4 : aclOffset+6]))
	if (b[aclOffset] != 2 && b[aclOffset] != 4) || aclSize < 8 || aclSize > len(b)-aclOffset || count > 1024 {
		return p, errPrivatePolicy
	}
	if ownerOffset < aclOffset+aclSize && ownerOffset+len(owner) > aclOffset {
		return p, errPrivatePolicy
	}
	p.OwnerUser = bytes.Equal(owner, userBytes)
	p.UserIsSystem = bytes.Equal(userBytes, systemBytes)
	p.Protected = control&descriptorDACLProtected != 0
	p.DACLPresent = control&descriptorDACLPresent != 0
	end, pos := aclOffset+aclSize, aclOffset+8
	for range count {
		if pos > end-8 {
			return Policy{}, errPrivatePolicy
		}
		size := int(binary.LittleEndian.Uint16(b[pos+2 : pos+4]))
		if size < 8 || size%4 != 0 || size > end-pos {
			return Policy{}, errPrivatePolicy
		}
		ace := ACE{Kind: b[pos], Flags: b[pos+1], Rights: binary.LittleEndian.Uint32(b[pos+4 : pos+8])}
		if ace.Kind == descriptorAccessAllowedACE {
			sid, ok := descriptorSID(b[pos:pos+size], 8)
			if !ok || len(sid)+8 != size {
				return Policy{}, errPrivatePolicy
			}
			switch {
			case bytes.Equal(sid, userBytes):
				ace.Principal = UserPrincipal
			case bytes.Equal(sid, systemBytes):
				ace.Principal = SystemPrincipal
			}
		}
		p.ACEs = append(p.ACEs, ace)
		pos += size
	}
	if pos > end {
		return Policy{}, errPrivatePolicy
	}
	p.Valid = true
	return p, nil
}
