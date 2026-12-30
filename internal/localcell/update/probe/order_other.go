//go:build !linux

package probe

func readProgramOrder(programOrder) *Request { return nil }
