package install

import "github.com/witwave-ai/witself/internal/localcell"

// ServiceResult contains only public installation information. MayHaveChanged
// includes partial preparation and unsuccessful manager writes. Faulted is set
// only when this call ended because it matched a current fault to this
// installation. It tells a fault from maintenance, which has the same reason.
type ServiceResult struct {
	DirectoryAdvice                localcell.ServiceDirectoryAdvice `json:"-"`
	Faulted                        bool                             `json:"-"`
	DescriptorKind                 ServiceDescriptorKind            `json:"-"`
	InstallationID, Endpoint       string
	AlreadyHealthy, MayHaveChanged bool

	// UpdateOpen says that an update of this installation stands open at the
	// end of this call. UpdateHeld says that this call found it held between
	// its last two steps. UpdateProgram is the release tag of the program that
	// can read what this one cannot.
	UpdateOpen, UpdateHeld bool   `json:"-"`
	UpdateProgram          string `json:"-"`
}

// ServiceDescriptorKind describes the descriptor found before preparation.
type ServiceDescriptorKind uint8

// Descriptor kinds recorded by the initial launch inspection.
const (
	ServiceDescriptorUnknown ServiceDescriptorKind = iota
	ServiceDescriptorNone
	ServiceDescriptorCut
)

// ServiceReason never includes host, filesystem or manager diagnostics.
type ServiceReason string

func (r ServiceReason) Error() string { return "service: " + string(r) }

// Fixed launch and registration outcomes.
const (
	ServiceUnsupported         ServiceReason = "unsupported"
	ServiceRequestInvalid      ServiceReason = "request_invalid"
	ServiceNotInstalled        ServiceReason = "not_installed"
	ServiceUnreadable          ServiceReason = "unreadable"
	ServiceCancelled           ServiceReason = "cancelled"
	ServiceUnfinished          ServiceReason = "unfinished"
	ServiceBusy                ServiceReason = "busy"
	ServiceConflict            ServiceReason = "service_conflict"
	ServiceStateRefused        ServiceReason = "state_refused"
	ServiceManagerUnavailable  ServiceReason = "manager_unavailable"
	ServiceRegistrationFailed  ServiceReason = "registration_failed"
	ServiceExecFailed          ServiceReason = "exec_failed"
	ServiceRegisteredUnhealthy ServiceReason = "registered_unhealthy"
	ServiceStatusUnavailable   ServiceReason = "status_unavailable"
	ServiceFailed              ServiceReason = "failed"
)
