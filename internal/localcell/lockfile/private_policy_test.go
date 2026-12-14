package lockfile

import (
	"encoding/binary"
	"reflect"
	"testing"
)

const (
	fixtureOrdinaryAccess uint32 = 0x1f01ff
	fixtureSealAccess     uint32 = 0x1200a9
)

func portablePolicyFixture() Policy {
	return Policy{
		Valid: true, OwnerUser: true, Protected: true, DACLPresent: true,
		ACEs: []ACE{{Principal: UserPrincipal, Rights: fixtureOrdinaryAccess}, {Principal: SystemPrincipal, Rights: fixtureOrdinaryAccess}},
	}
}

func TestPortableRecordPolicy(t *testing.T) {
	cases := []struct {
		name    string
		change  func(*Policy)
		allowed bool
	}{
		{"owner-and-system", func(_ *Policy) {}, true},
		{"reversed-order", func(p *Policy) { p.ACEs[0], p.ACEs[1] = p.ACEs[1], p.ACEs[0] }, true},
		{"user-is-system", func(p *Policy) { p.UserIsSystem = true; p.ACEs = p.ACEs[:1] }, true},
		{"wrong-owner", func(p *Policy) { p.OwnerUser = false }, false},
		{"missing-owner", func(p *Policy) { p.OwnerUser = false; p.Valid = false }, false},
		{"null-dacl", func(p *Policy) { p.DACLPresent = false }, false},
		{"unprotected-dacl", func(p *Policy) { p.Protected = false }, false},
		{"missing-user", func(p *Policy) { p.ACEs = p.ACEs[1:] }, false},
		{"missing-system", func(p *Policy) { p.ACEs = p.ACEs[:1] }, false},
		{"duplicate-trustee", func(p *Policy) { p.ACEs[1] = p.ACEs[0] }, false},
		{"extra-trustee", func(p *Policy) {
			p.ACEs = append(p.ACEs, ACE{Principal: UnknownPrincipal, Rights: fixtureOrdinaryAccess})
		}, false},
		{"unknown-trustee", func(p *Policy) { p.ACEs[1].Principal = UnknownPrincipal }, false},
		{"inherited-ace", func(p *Policy) { p.ACEs[0].Flags = 0x10 }, false},
		{"inherit-only-ace", func(p *Policy) { p.ACEs[0].Flags = 0x08 }, false},
		{"inheritance-flags", func(p *Policy) { p.ACEs[0].Flags = 0x03 }, false},
		{"unknown-ace", func(p *Policy) { p.ACEs[0].Kind = 0x7f }, false},
		{"deny-ace", func(p *Policy) { p.ACEs[0].Kind = 1 }, false},
		{"wrong-rights", func(p *Policy) { p.ACEs[0].Rights-- }, false},
		{"seal-only-rights", func(p *Policy) {
			for i := range p.ACEs {
				p.ACEs[i].Rights = fixtureSealAccess
			}
		}, false},
		{"malformed-projection", func(p *Policy) { p.Valid = false }, false},
		{"reparse-leaf", func(p *Policy) { p.Reparse = true }, false},
		{"reparse-ancestor", func(p *Policy) { p.AncestorReparse = true }, false},
		{"wrong-object-type", func(p *Policy) { p.Directory = true }, false},
		{"changed-handle-identity", func(p *Policy) { p.ObservedIdentity[2]++ }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := portablePolicyFixture()
			p.Identity = [3]uint64{1, 2, 3}
			p.ObservedIdentity = p.Identity
			tc.change(&p)
			err := p.CheckFullAccess()
			if tc.allowed {
				if err != nil {
					t.Fatal("ordinary policy returned the wrong result")
				}
			} else if err != errPrivatePolicy {
				t.Fatal("ordinary policy returned the wrong result")
			}
		})
	}
}

const (
	fixtureSelfRelative  = 0x8000
	fixtureDACLProtected = 0x1000
	fixtureDACLPresent   = 0x0004
)

func portableDescriptorFixture() (descriptor, user, system []byte) {
	user = []byte{1, 1, 0, 0, 0, 0, 0, 5, 21, 0, 0, 0}
	system = []byte{1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0}
	descriptor = make([]byte, 80)
	descriptor[0] = 1
	binary.LittleEndian.PutUint16(descriptor[2:4], fixtureSelfRelative|fixtureDACLProtected|fixtureDACLPresent)
	binary.LittleEndian.PutUint32(descriptor[4:8], 20)
	binary.LittleEndian.PutUint32(descriptor[16:20], 32)
	copy(descriptor[20:32], user)
	descriptor[32] = 2
	binary.LittleEndian.PutUint16(descriptor[34:36], 48)
	binary.LittleEndian.PutUint16(descriptor[36:38], 2)
	for i, sid := range [][]byte{user, system} {
		pos := 40 + i*20
		binary.LittleEndian.PutUint16(descriptor[pos+2:pos+4], 20)
		binary.LittleEndian.PutUint32(descriptor[pos+4:pos+8], fixtureOrdinaryAccess)
		copy(descriptor[pos+8:pos+20], sid)
	}
	return descriptor, user, system
}

func TestPortableRecordDescriptor(t *testing.T) {
	decoded := []struct {
		name    string
		change  func(b, user, system []byte) ([]byte, []byte, []byte)
		project func(*Policy)
		allowed bool
	}{
		{"owner-and-system", nil, nil, true},
		{"reversed-trustees", func(b, u, s []byte) ([]byte, []byte, []byte) {
			copy(b[48:60], s)
			copy(b[68:80], u)
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[0], p.ACEs[1] = p.ACEs[1], p.ACEs[0]
		}, true},
		{"user-is-system", func(b, _, s []byte) ([]byte, []byte, []byte) {
			copy(b[20:32], s)
			copy(b[48:60], s)
			binary.LittleEndian.PutUint16(b[34:36], 28)
			binary.LittleEndian.PutUint16(b[36:38], 1)
			return b[:60], s, s
		}, func(p *Policy) {
			p.UserIsSystem = true
			p.ACEs = p.ACEs[:1]
		}, true},
		{"unprotected-dacl", func(b, u, s []byte) ([]byte, []byte, []byte) {
			binary.LittleEndian.PutUint16(b[2:4], fixtureSelfRelative|fixtureDACLPresent)
			return b, u, s
		}, func(p *Policy) {
			p.Protected = false
		}, false},
		{"absent-dacl", func(b, u, s []byte) ([]byte, []byte, []byte) {
			binary.LittleEndian.PutUint16(b[2:4], fixtureSelfRelative|fixtureDACLProtected)
			return b, u, s
		}, func(p *Policy) {
			p.DACLPresent = false
		}, false},
		{"wrong-owner", func(b, u, s []byte) ([]byte, []byte, []byte) {
			copy(b[20:32], s)
			return b, u, s
		}, func(p *Policy) {
			p.OwnerUser = false
		}, false},
		{"extra-trustee", func(b, u, s []byte) ([]byte, []byte, []byte) {
			b = append(b, b[40:60]...)
			b[96]++
			binary.LittleEndian.PutUint16(b[34:36], 68)
			binary.LittleEndian.PutUint16(b[36:38], 3)
			return b, u, s
		}, func(p *Policy) {
			p.ACEs = append(p.ACEs, ACE{Principal: UnknownPrincipal, Rights: fixtureOrdinaryAccess})
		}, false},
		{"unknown-trustee", func(b, u, s []byte) ([]byte, []byte, []byte) {
			b[76]++
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[1].Principal = UnknownPrincipal
		}, false},
		{"duplicate-trustee", func(b, u, s []byte) ([]byte, []byte, []byte) {
			copy(b[68:80], u)
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[1].Principal = UserPrincipal
		}, false},
		{"invalid-rights", func(b, u, s []byte) ([]byte, []byte, []byte) {
			binary.LittleEndian.PutUint32(b[44:48], fixtureOrdinaryAccess-1)
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[0].Rights = fixtureOrdinaryAccess - 1
		}, false},
		{"inherited-ace", func(b, u, s []byte) ([]byte, []byte, []byte) {
			b[41] = 0x10 // INHERITED_ACE, even with SE_DACL_PROTECTED.
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[0].Flags = 0x10
		}, false},
		{"inherit-only-ace", func(b, u, s []byte) ([]byte, []byte, []byte) {
			b[41] = 0x08 // INHERIT_ONLY_ACE.
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[0].Flags = 0x08
		}, false},
		{"unknown-ace", func(b, u, s []byte) ([]byte, []byte, []byte) {
			b[40] = 0x7f
			return b, u, s
		}, func(p *Policy) {
			p.ACEs[0].Kind = 0x7f
			p.ACEs[0].Principal = UnknownPrincipal
		}, false},
		{"empty-dacl", func(b, u, s []byte) ([]byte, []byte, []byte) {
			binary.LittleEndian.PutUint16(b[34:36], 8)
			binary.LittleEndian.PutUint16(b[36:38], 0)
			return b, u, s
		}, func(p *Policy) { p.ACEs = nil }, false},
	}
	for _, tc := range decoded {
		t.Run(tc.name, func(t *testing.T) {
			b, user, system := portableDescriptorFixture()
			if tc.change != nil {
				b, user, system = tc.change(b, user, system)
			}
			want := portablePolicyFixture()
			if tc.project != nil {
				tc.project(&want)
			}
			p, err := DecodePolicy(b, user, system)
			if err != nil {
				t.Fatal("synthetic descriptor failed to decode")
			}
			if !reflect.DeepEqual(p, want) {
				t.Fatal("descriptor projection differs from the expected policy")
			}
			var wantErr error
			if !tc.allowed {
				wantErr = errPrivatePolicy
			}
			if p.CheckFullAccess() != wantErr {
				t.Fatal("decoded policy returned the wrong ordinary access result")
			}
		})
	}

	malformed := []struct {
		name   string
		change func([]byte) []byte
	}{
		{"short-header", func(b []byte) []byte { return b[:19] }},
		{"revision", func(b []byte) []byte { b[0] = 2; return b }},
		{"absolute-descriptor", func(b []byte) []byte { b[3] &^= 0x80; return b }},
		{"missing-owner", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:8], 0); return b }},
		{"owner-in-header", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:8], 4); return b }},
		{"owner-unaligned", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:8], 21); return b }},
		{"owner-out-of-bounds", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:8], ^uint32(0)); return b }},
		{"sid-revision", func(b []byte) []byte { b[20] = 2; return b }},
		{"sid-count", func(b []byte) []byte { b[21] = 16; return b }},
		{"null-dacl", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[16:20], 0); return b }},
		{"acl-out-of-bounds", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[16:20], 80); return b }},
		{"acl-revision", func(b []byte) []byte { b[32] = 1; return b }},
		{"acl-short", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[34:36], 4); return b }},
		{"acl-overrun", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[34:36], 52); return b }},
		{"owner-acl-overlap", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:8], 48); return b }},
		{"unexpected-sacl", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[12:16], 32); return b }},
		{"group-in-header", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[8:12], 4); return b }},
		{"group-out-of-bounds", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[8:12], 80); return b }},
		{"excessive-aces", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[36:38], 1025); return b }},
		{"ace-count-overrun", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[36:38], 3); return b }},
		{"ace-short", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[42:44], 4); return b }},
		{"ace-unaligned", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[42:44], 19); return b }},
		{"ace-overrun", func(b []byte) []byte { binary.LittleEndian.PutUint16(b[42:44], 44); return b }},
		{"ace-sid-truncated", func(b []byte) []byte { b[49] = 2; return b }},
		{"ace-sid-trailing-data", func(b []byte) []byte { b[49] = 0; return b }},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			b, user, system := portableDescriptorFixture()
			p, err := DecodePolicy(tc.change(b), user, system)
			if err != errPrivatePolicy {
				t.Fatal("malformed descriptor returned the wrong error")
			}
			if !reflect.DeepEqual(p, Policy{}) {
				t.Fatal("malformed descriptor did not return the zero policy")
			}
		})
	}
}
