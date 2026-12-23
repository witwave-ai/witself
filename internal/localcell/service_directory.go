package localcell

import (
	"errors"
	"fmt"
)

// ServiceDirectory identifies a position in the user manager's directory walk.
// The zero value carries no advice.
type ServiceDirectory uint8

// Positions are relative to the home or to the effective config directory.
const (
	ServiceHome ServiceDirectory = iota + 1
	ServiceConfigParent
	ServiceConfig
	ServiceSystemd
	ServiceUserUnits
	ServiceEnablement
)

// ServiceDirectoryAdvice retains no paths or error text. Owned is true only
// when the same directory observation established ownership and unsafe mode.
type ServiceDirectoryAdvice struct {
	Directory ServiceDirectory
	Custom    bool // Positions start at XDG_CONFIG_HOME instead of HOME.
	Levels    int  // For ServiceConfigParent, levels above the effective config directory.
	Owned     bool
	Uncertain bool // The variable does not hold the exact path checked. Suggest no command.
}

// ServiceDirectoryError keeps the original step, detail and sentinel intact.
type ServiceDirectoryError struct {
	Cause  error
	Advice ServiceDirectoryAdvice
}

func (e *ServiceDirectoryError) Error() string { return e.Cause.Error() }
func (e *ServiceDirectoryError) Unwrap() error { return e.Cause }

// ServiceDirectoryFailure accepts wrappers, including the registration step's
// additional ownership sentinel. Don't pick a repair from competing failures.
func ServiceDirectoryFailure(err error) ServiceDirectoryAdvice {
	for err != nil {
		switch e := err.(type) {
		case *ServiceDirectoryError:
			return e.Advice
		case interface{ Unwrap() []error }:
			causes := e.Unwrap()
			if len(causes) == 2 && causes[0] == ErrServiceOwnershipConflict {
				causes = causes[1:]
			}
			if len(causes) != 1 {
				return ServiceDirectoryAdvice{}
			}
			err = causes[0]
		default:
			err = errors.Unwrap(err)
		}
	}
	return ServiceDirectoryAdvice{}
}

// Message uses only fixed shell expressions, even for a custom config tree.
// Require a nonempty variable so a missing home cannot target a system path.
// An uncertain position is described in words, without a command or a variable
// expansion that could lead to another directory.
func (a ServiceDirectoryAdvice) Message() string {
	variable, root, suffix := "HOME", "login home", "/.config"
	if a.Custom {
		variable, root, suffix = "XDG_CONFIG_HOME", "configuration directory", ""
	}
	var location, setup string
	target := variable
	switch a.Directory {
	case ServiceHome:
		variable, root, suffix = "HOME", "login home", ""
		target = variable
	case ServiceConfigParent:
		if a.Levels < 1 || !a.Custom {
			return ""
		}
		base := variable
		if a.Uncertain {
			base = "your effective " + root
		}
		location = "the parent of " + base
		if a.Levels > 1 {
			location = fmt.Sprintf("the directory %d levels above %s", a.Levels, base)
		}
		setup = "Set DIR to that directory’s absolute path. "
		target, suffix = "DIR", ""
	case ServiceConfig:
	case ServiceSystemd:
		suffix += "/systemd"
	case ServiceUserUnits:
		suffix += "/systemd/user"
	case ServiceEnablement:
		suffix += "/systemd/user/default.target.wants"
	default:
		return ""
	}
	if location == "" {
		location = "$" + variable + suffix
		if a.Uncertain {
			location = "your effective " + root
			if suffix != "" {
				location = suffix[1:] + " in " + location
			}
		}
	}
	if !a.Owned {
		return "You do not own " + location + ". Check that you are using the right login and configuration directory. Ask the owner for help."
	}
	if a.Uncertain {
		return "The group or others can write to " + location + ". " + variable + " does not hold the exact path that was checked, so there is no safe command to suggest. " +
			"Check which " + root + " is meant and set " + variable + " to its full path in the shortest form. Then try again."
	}
	return "The group or others can write to " + location + ". " + setup +
		`After checking the path, run chmod go-w -- "${` + target + `:?}` + suffix + `" then try again.`
}
