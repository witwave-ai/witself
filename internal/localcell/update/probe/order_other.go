//go:build !linux

package probe

func readProgramOrder(programOrder) (*Request, *MigrationRequest) { return nil, nil }
