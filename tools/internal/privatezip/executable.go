package privatezip

import "errors"

var (
	errInvalidExecutable = errors.New("invalid private executable")
	errWriteExecutable   = errors.New("could not write private executable ZIP")
)

// Executable writes one preselected server or worker executable.
func Executable(role, name string, payload []byte) ([]byte, error) {
	if (role != "server" && role != "worker") || len(payload) == 0 {
		return nil, errInvalidExecutable
	}

	raw, err := Archive(role, []Member{{Name: name, Mode: 0755, Data: payload}})
	switch err {
	case nil:
		return raw, nil
	case errInvalidArchive:
		return nil, errInvalidExecutable
	default:
		return nil, errWriteExecutable
	}
}
