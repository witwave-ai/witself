package install

import "github.com/witwave-ai/witself/internal/localcell"

// ServiceResult contains only public installation information. MayHaveChanged
// includes partial preparation and unsuccessful manager writes.
type ServiceResult struct {
	DirectoryAdvice                localcell.ServiceDirectoryAdvice `json:"-"`
	InstallationID, Endpoint       string
	AlreadyHealthy, MayHaveChanged bool
}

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
