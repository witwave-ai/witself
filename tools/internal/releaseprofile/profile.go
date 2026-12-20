// Package releaseprofile checks member selection for component releases.
package releaseprofile

import (
	"errors"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

// ErrReleaseProfile is returned for a selection outside the release profile.
var ErrReleaseProfile = errors.New("invalid release profile")

// Application requires a single nonempty root executable.
func Application(members []privatezip.Member) error {
	if len(members) != 1 || members[0].Name != "witself" || members[0].Mode != 0755 || len(members[0].Data) == 0 {
		return ErrReleaseProfile
	}
	return nil
}

// Private requires every member to be a descendant of the selected role.
func Private(role string, members []privatezip.Member) error {
	if len(members) == 0 {
		return ErrReleaseProfile
	}
	for _, member := range members {
		if !strings.HasPrefix(member.Name, role+"/") || !trust.ValidPath(member.Name) {
			return ErrReleaseProfile
		}
	}
	return nil
}
