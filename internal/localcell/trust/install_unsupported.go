//go:build !linux || !amd64

package trust

import "context"

// GenerationMetadata refuses targets without managed installation.
func (SetBundle) GenerationMetadata() (Generation, error) { return Generation{}, ReasonWrongPlatform }

// InstallGeneration refuses targets without managed installation.
func InstallGeneration(context.Context, string, string, SetBundle, func(Generation) error) error {
	return ReasonWrongPlatform
}
