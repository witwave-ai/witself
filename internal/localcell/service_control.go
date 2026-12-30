package localcell

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"
)

type serviceControlCommandKey struct{}
type serviceControlHealthBoundKey struct{}
type serviceControlHostContextKey struct{}

// errServiceHostEnded is the cause of a drain that the end of its host cut.
var errServiceHostEnded = errors.New("localcell: service_host_ended")

// The caller abandoned this command. Preserve its error identity and site for
// control responses, while keeping it out of the host's failure diagnostics.
type serviceControlClientCancellation struct{ cause error }

func (e *serviceControlClientCancellation) Error() string { return e.cause.Error() }
func (e *serviceControlClientCancellation) Unwrap() error { return e.cause }

var errServiceControlDeferred = errors.New("localcell: service_control_deferred")

func serviceControlCancellation(ctx context.Context) error {
	if control, _ := ctx.Value(serviceControlCommandKey{}).(bool); control && ctx.Err() != nil {
		err := serviceFailureAt(ctx.Err(), "control_cancelled")
		host, _ := ctx.Value(serviceControlHostContextKey{}).(context.Context)
		if host == nil || host.Err() == nil {
			return &serviceControlClientCancellation{cause: err}
		}
		return err
	}
	return nil
}

func serviceControlHealthBound(ctx context.Context, hostBound time.Duration) time.Duration {
	if callerBound, ok := ctx.Value(serviceControlHealthBoundKey{}).(time.Duration); ok && callerBound > 0 {
		return min(hostBound, callerBound)
	}
	return hostBound
}

// Reserve proportional room for a queued tick, the health decision and response
// delivery. Saturation prevents a caller's large duration from wrapping negative.
func serviceControlBudget(bound time.Duration, shares int) time.Duration {
	const maximum = time.Duration(1<<63 - 1)
	if bound > maximum/time.Duration(shares) {
		return maximum
	}
	return bound * time.Duration(shares)
}

// Windows app shutdown and its control command share the whole-tree budget.
// Other actions and Unix control retain their existing health-derived budgets.
func serviceControlActionBudget(bound time.Duration, shares int, action string) time.Duration {
	return serviceControlActionBudgetForPlatform(bound, shares, action, runtime.GOOS)
}

func serviceControlActionBudgetForPlatform(bound time.Duration, shares int, action, platform string) time.Duration {
	if platform == "windows" && (action == "stop" || action == "repair") {
		return ServiceShutdownTimeout
	}
	return serviceControlBudget(bound, shares)
}

func (c *Cell) readServiceControlSecret(ctx context.Context) (secretBytes []byte, result error) {
	defer func() { result = serviceFailureAt(result, "control_secret") }()
	if err := c.validateRoot(false); err != nil {
		return nil, ErrServiceControlRefused
	}
	secret, err := c.serviceControlSecretBy(ctx, openAdmissionRecord)
	if err != nil {
		return nil, serviceReadFailure(err, ErrServiceControlRefused)
	}
	return []byte(secret), nil
}

// Control reads the private installation token directly into the request. The
// token never appears in arguments, responses or diagnostic errors.
func (c *Cell) Control(ctx context.Context, action string) (ServiceStatus, error) {
	if action == "exit-host" {
		return c.controlExitHost(ctx)
	}
	if os.Getenv("WITSELF_RUNTIME") != "local" {
		return ServiceStatus{}, ErrServiceControlRefused
	}
	if err := serviceControlCapability(); err != nil {
		return ServiceStatus{}, err
	}
	secret, err := c.readServiceControlSecret(ctx)
	if err != nil {
		return ServiceStatus{}, err
	}
	if !validServiceAction(action) {
		return ServiceStatus{}, ErrServiceControlRefused
	}
	if err := c.validateServiceControlEndpoint(ctx); err != nil {
		return ServiceStatus{}, err
	}
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := c.dialServiceControl(ctx)
		if err != nil {
			return nil, &serviceControlDialError{err: err}
		}
		return conn, nil
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: serviceControlActionBudget(c.cfg.Timeout, 4, action), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localcell/"+action, nil)
	if err != nil {
		return ServiceStatus{}, ErrServiceControlRefused
	}
	request.Header.Set("Authorization", "Bearer "+string(secret))
	request.Header.Set("X-Localcell-Health-Bound", c.cfg.Timeout.String())
	response, err := client.Do(request)
	if err != nil {
		return ServiceStatus{}, serviceControlTransportError(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusUnauthorized {
		return ServiceStatus{}, ErrServiceControlRefused
	}
	if response.StatusCode == http.StatusAccepted {
		return ServiceStatus{}, errServiceControlDeferred
	}
	if serviceControlMaintenanceRefusal(action, response.StatusCode, response.Body) {
		return ServiceStatus{}, errMaintenanceFenceActive
	}
	if action == "health" && response.StatusCode == http.StatusServiceUnavailable {
		return ServiceStatus{}, errServiceUnhealthy
	}
	if response.StatusCode != http.StatusOK {
		return ServiceStatus{}, errors.New("localcell: service_control_action_failed")
	}
	var status ServiceStatus
	decoder := json.NewDecoder(io.LimitReader(response.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&status) != nil || decoder.Decode(new(any)) != io.EOF {
		return ServiceStatus{}, ErrServiceControlRefused
	}
	return status, nil
}

func serviceControlMaintenanceRefusal(action string, status int, body io.Reader) bool {
	if (action != "start" && action != "repair") || status != http.StatusConflict {
		return false
	}
	expected := errMaintenanceFenceActive.Error() + "\n"
	buffer := make([]byte, len(expected)+1)
	used := 0
	for reads := 0; reads < 64; reads++ {
		n, err := body.Read(buffer[used:])
		used += n
		if used > len(expected) {
			return false
		}
		if err != nil {
			return err == io.EOF && used == len(expected) && string(buffer[:used]) == expected
		}
	}
	return false
}

// Keep the dial boundary in the error chain without exposing its address or the
// platform error. Timeout and refusal causes retain precedence over this marker.
type serviceControlDialError struct{ err error }

func (e *serviceControlDialError) Error() string { return "service_control_dial_failed" }
func (e *serviceControlDialError) Unwrap() error { return e.err }

// net/http wraps transport failures in URL errors. Only this closed vocabulary
// crosses Control's public boundary; in particular pipe:io remains the original
// typed refusal. Do not append raw errors, URLs, endpoint names or timings.
func serviceControlTransportError(err error) error {
	var refusal *serviceControlRefusal
	if errors.As(err, &refusal) {
		var located *serviceFailure
		if errors.As(err, &located) {
			return serviceFailureAt(refusal, located.site)
		}
		return refusal
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		serviceControlTransportTimeout(err) {
		return errors.New("localcell: service_control_unavailable: transport:deadline")
	}
	var dial *serviceControlDialError
	if errors.As(err, &dial) {
		return errors.New("localcell: service_control_unavailable: transport:dial")
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("localcell: service_control_unavailable: transport:eof")
	}
	return errors.New("localcell: service_control_unavailable: transport:response")
}

func serviceControlTransportTimeout(err error) bool {
	if err == nil {
		return false
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		return true
	}
	// A URL error can itself implement net.Error yet report false when an
	// intermediate wrapper does not implement Timeout. Inspect every cause.
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if serviceControlTransportTimeout(cause) {
				return true
			}
		}
		return false
	}
	return serviceControlTransportTimeout(errors.Unwrap(err))
}

func validServiceAction(action string) bool {
	switch action {
	case "observe", "status", "health", "start", "stop", "repair", "exit-host":
		return true
	}
	return false
}

func (c *Cell) serveServiceControlForPlatform(ctx context.Context, commands chan<- serviceCommand, platform string, initial ServiceDescriptor) (func(), error) {
	secret, err := c.readServiceControlSecret(ctx)
	if err != nil {
		return nil, err
	}
	listener, err := c.listenRunServiceControl(ctx, initial)
	if err != nil {
		return nil, err
	}
	closed := make(chan struct{})
	exitRequests := &serviceHostExitRequests{seen: make(map[string]bool)}
	server := &http.Server{ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: serviceControlBudget(c.cfg.Timeout, 4), IdleTimeout: time.Second, MaxHeaderBytes: 4096}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), append([]byte("Bearer "), secret...)) != 1 {
			http.Error(w, "service_control_refused", http.StatusUnauthorized)
			return
		}
		action := r.URL.Path[1:]
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || !validServiceAction(action) {
			http.Error(w, "service_control_refused", http.StatusBadRequest)
			return
		}
		if action == "exit-host" {
			c.serveHostExit(w, r, commands, closed, exitRequests, listener)
			return
		}
		bound := c.cfg.Timeout
		if callerBound, err := time.ParseDuration(r.Header.Get("X-Localcell-Health-Bound")); err == nil && callerBound > 0 {
			bound = min(bound, callerBound)
		}
		// A Windows drain can outlive the health-derived server write timeout.
		// Use the same selected whole-tree budget as the command and client.
		if platform == "windows" && (action == "stop" || action == "repair") {
			budget := serviceControlActionBudgetForPlatform(bound, 4, action, platform)
			if http.NewResponseController(w).SetWriteDeadline(time.Now().Add(budget)) != nil {
				http.Error(w, "service_control_action_failed", http.StatusConflict)
				return
			}
		}
		// This bounds waiting for a queue/decision, not the host's health
		// verdict. A tighter caller bound also cancels the accepted command.
		commandCtx, cancel := context.WithTimeout(r.Context(), serviceControlActionBudgetForPlatform(bound, 3, action, platform))
		defer cancel()
		commandCtx = context.WithValue(commandCtx, serviceControlHealthBoundKey{}, bound)
		refuse := func(err error) {
			if errors.Is(err, errServiceControlDeferred) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				http.Error(w, "service_control_deferred", http.StatusAccepted)
			} else if action == "health" && errors.Is(err, errServiceUnhealthy) {
				http.Error(w, "service_unhealthy", http.StatusServiceUnavailable)
			} else if (action == "start" || action == "repair") && serviceMaintenanceOnly(err) {
				http.Error(w, errMaintenanceFenceActive.Error(), http.StatusConflict)
			} else {
				http.Error(w, "service_control_action_failed", http.StatusConflict)
			}
		}
		command := serviceCommand{ctx: commandCtx, action: action, reply: make(chan serviceReply, 1)}
		select {
		case commands <- command:
		case <-commandCtx.Done():
			refuse(commandCtx.Err())
			return
		case <-closed:
			return
		}
		select {
		case reply := <-command.reply:
			if reply.err != nil {
				refuse(reply.err)
				return
			}
			writeServiceControlResponse(w, action, reply.status, os.Stderr)
		case <-commandCtx.Done():
			refuse(commandCtx.Err())
		case <-closed:
		}
	})
	stop := startServiceControlServer(server, listener, closed, server.WriteTimeout)
	return func() {
		stop()
		WriteServiceHostFailure(os.Stderr, c.removeServiceControlEndpoint(context.WithoutCancel(ctx)), "endpoint_remove")
	}, nil
}

// startServiceControlServer owns the connection lifetime as well as Serve's.
// Close alone does not join handlers that are still writing their response.
func startServiceControlServer(server *http.Server, listener net.Listener, closed chan struct{}, joinBudget time.Duration) func() {
	var mu sync.Mutex
	connections := 0
	accepting := true
	joined := make(chan struct{})
	server.ConnState = func(_ net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		switch state {
		case http.StateNew:
			connections++
		case http.StateClosed, http.StateHijacked:
			connections--
			if !accepting && connections == 0 {
				close(joined)
			}
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	return func() {
		close(closed)
		_ = server.Close()
		<-done
		// StateNew runs synchronously in Serve before it starts a connection
		// goroutine. Serve's return fences all increments, including accepts
		// concurrent with Close. Terminal states release after handler cleanup
		// (or ownership transfer on hijack); no waiter goroutine can leak when
		// a handler outlives the join budget.
		mu.Lock()
		accepting = false
		if connections == 0 {
			close(joined)
		}
		mu.Unlock()
		timer := time.NewTimer(joinBudget)
		defer timer.Stop()
		select {
		case <-joined:
		case <-timer.C:
			// A completed join wins even if both channels became ready while
			// this goroutine was descheduled.
			select {
			case <-joined:
			default:
				writeServiceControlDiagnostic(os.Stderr, "service_control stop=handlers_unjoined")
			}
		}
	}
}

// This closed vocabulary is shared by accept, stop-response and shutdown failures.
// Never forward error text, process identities or paths to stderr.
func writeServiceControlDiagnostic(output io.Writer, line string) {
	switch line {
	case "service_control accept=rejected step=peer:pid",
		"service_control accept=rejected step=peer:identity",
		"service_control accept=rejected step=peer:sid",
		"service_control accept=rejected step=duplicate",
		"service_control accept=rejected step=conn",
		"service_control action=stop response=unflushed",
		"service_control stop=handlers_unjoined":
		_, _ = fmt.Fprintln(output, line)
	}
}

func serviceControlAcceptRejected(output io.Writer, step string) {
	writeServiceControlDiagnostic(output, "service_control accept=rejected step="+step)
}

func writeServiceControlResponse(w http.ResponseWriter, action string, status ServiceStatus, diagnostic io.Writer) {
	body, err := json.Marshal(status)
	if err != nil {
		return
	}
	body = append(body, '\n')
	w.Header().Set("Content-Type", "application/json")
	// A fixed length makes the flushed bytes a complete HTTP response; chunked
	// encoding would defer its terminal chunk until after the handler returns.
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if written, err := w.Write(body); err != nil || written != len(body) {
		if action == "stop" {
			writeServiceControlDiagnostic(diagnostic, "service_control action=stop response=unflushed")
		}
		return
	}
	if action == "stop" && http.NewResponseController(w).Flush() != nil {
		writeServiceControlDiagnostic(diagnostic, "service_control action=stop response=unflushed")
	}
}
