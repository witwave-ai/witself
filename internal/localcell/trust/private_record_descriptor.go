package trust

import "github.com/witwave-ai/witself/internal/localcell/lockfile"

// Descriptor control flags used by the trust descriptor fixtures.
const (
	privateRecordSelfRelative  uint16 = 0x8000 // SE_SELF_RELATIVE
	privateRecordDACLProtected uint16 = 0x1000 // SE_DACL_PROTECTED
	privateRecordDACLPresent   uint16 = 0x0004 // SE_DACL_PRESENT
)

func privateRecordPolicyFromSecurity(b, userBytes, systemBytes []byte) (privateRecordPolicy, error) {
	portable, err := lockfile.DecodePolicy(b, userBytes, systemBytes)
	p := privateRecordPolicy{
		valid:            portable.Valid,
		ownerUser:        portable.OwnerUser,
		protected:        portable.Protected,
		daclPresent:      portable.DACLPresent,
		userIsSystem:     portable.UserIsSystem,
		reparse:          portable.Reparse,
		ancestorReparse:  portable.AncestorReparse,
		directory:        portable.Directory,
		wantDirectory:    portable.WantDirectory,
		identity:         portable.Identity,
		observedIdentity: portable.ObservedIdentity,
	}
	if portable.ACEs != nil {
		p.aces = make([]privateRecordACE, len(portable.ACEs))
		for i, ace := range portable.ACEs {
			p.aces[i] = privateRecordACE{
				principal: privateRecordPrincipal(ace.Principal),
				rights:    ace.Rights,
				flags:     ace.Flags,
				kind:      ace.Kind,
			}
		}
	}
	if err != nil {
		return p, ReasonStateIO
	}
	return p, nil
}
