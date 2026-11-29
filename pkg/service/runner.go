package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hurricanehrndz/sofcat/pkg/catalog"
	"github.com/hurricanehrndz/sofcat/pkg/config"
	"github.com/hurricanehrndz/sofcat/pkg/installer"
	"github.com/hurricanehrndz/sofcat/pkg/placement/policy"
	"github.com/hurricanehrndz/sofcat/pkg/report"
	"github.com/hurricanehrndz/sofcat/pkg/sofcatlog"
	"github.com/hurricanehrndz/sofcat/pkg/version"
)

// listener is the per-platform transport: a named pipe on Windows
// (transport_windows.go), a Unix domain socket elsewhere (transport_unix.go).
// Everything else in the service is portable.
type listener interface {
	// Accept waits for the next client connection.
	Accept() (clientConn, error)
	// Close makes a blocked Accept return. Connections already accepted stay
	// open.
	Close() error
}

// clientConn is one accepted client connection.
type clientConn interface {
	io.ReadWriteCloser
	// Peer resolves the user on the other end from the operating system, not
	// from anything the client sent.
	Peer() (peer, error)
	// Abort makes a Read or Write blocked on the connection return an error,
	// and so do later ones. Unlike Close it also works while I/O is in flight
	// on a synchronous Windows pipe handle.
	Abort()
}

// peer is a connected client's user: Name is DOMAIN\user on Windows and the
// user name elsewhere, ID the SID or the uid. Either is "" when unresolved.
// Admin is the transport's verdict that the user is a local administrator:
// BUILTIN\Administrators enabled in the client's token on Windows (a
// UAC-filtered token is not), uid 0 or a member of group admin on macOS, uid 0
// elsewhere.
type peer struct {
	Name, ID string
	Admin    bool
}

type queuedCommand struct {
	cmd    Command
	result chan queuedResult
}

type queuedResult struct {
	resp CommandResponse
	err  error
}

type serviceRunner struct {
	// cfg is the configuration as the last run's start read it (refresh);
	// read it through config().
	cfg          config.Configuration
	cfgMu        sync.RWMutex
	managedRun   func(config.Configuration, installer.ProgressFn, *installer.Cancels) (*report.Report, error)
	queue        chan queuedCommand
	handlerSem   chan struct{}
	streamSem    chan struct{}
	runSem       chan struct{}
	wg           sync.WaitGroup
	execMutex    sync.Mutex
	startedAt    time.Time
	ln           listener
	activeConnMu sync.Mutex
	activeConns  map[clientConn]struct{}
	operationsMu sync.Mutex
	operations   map[string]*trackedOperation
	// busyAction is the command the queue worker is executing, "" when idle;
	// stop logs it when it gives up waiting.
	busyAction atomic.Value
	// cancels lets cancelOperation withdraw an item from the run under way.
	cancels *installer.Cancels
	// reportWatches are the operations collecting their requester's helper
	// reports (awaitUserHelper).
	reportWatchMu sync.Mutex
	reportWatches map[*userReportWatch]struct{}
}

// CEILING: streams poll their operation's records every streamPollSleep
// rather than waiting on a signal. That costs little at one UI per machine;
// switch to a per-operation notify channel if many watchers appear.
var streamPollSleep = 20 * time.Millisecond

// A client gets requestReadTimeout to send its request and writeTimeout to
// take each message the service writes, so one that sends half a request or
// stops reading a stream does not hold a handler slot for ever. Tests
// shorten them.
var (
	requestReadTimeout = 5 * time.Second
	writeTimeout       = 30 * time.Second
)

const (
	maxConcurrentHandlers = 32
	// maxConcurrentStreams is below maxConcurrentHandlers, so watchers can
	// never take every slot from mutations.
	maxConcurrentStreams = 16
	// maxConcurrentRunWaiters caps the run requests waiting for their run, so
	// they too leave the storefront its slots.
	maxConcurrentRunWaiters = 4
	// maxRequestBytes caps one request line; no request comes near it.
	maxRequestBytes              = 64 << 10
	trackedOperationsMaxCount    = 512
	trackedCompletedOperationTTL = 24 * time.Hour
)

type trackedOperation struct {
	// events are the operation's status records, with OperationID, Seq and
	// TimestampUTC filled in as they were recorded.
	events               []OperationStatus
	requestedItemName    string
	requestedDisplayName string
	// requestedBy is the user who made the request, "" when unresolved; every
	// record of the operation carries it.
	requestedBy string
	// requestedByID is that user's ID as authorization saw it, "" when
	// unresolved: only they or an administrator may cancel (R32).
	requestedByID string
	done          bool
	// awaitingHelper is set once the operation's run has ended and it waits
	// for the requester's helper; it can no longer be canceled.
	awaitingHelper bool
	lastUpdated    time.Time
	completedAt    time.Time

	// prior and requested are the self-serve selections before and after the
	// request, for cancelOperation to revert.
	prior, requested selection
}

func newServiceRunner(cfg config.Configuration, managedRun func(config.Configuration, installer.ProgressFn, *installer.Cancels) (*report.Report, error)) *serviceRunner {
	sr := &serviceRunner{
		cfg:         cfg,
		managedRun:  managedRun,
		queue:       make(chan queuedCommand),
		handlerSem:  make(chan struct{}, maxConcurrentHandlers),
		streamSem:   make(chan struct{}, maxConcurrentStreams),
		runSem:      make(chan struct{}, maxConcurrentRunWaiters),
		startedAt:   time.Now(),
		activeConns: make(map[clientConn]struct{}),
		operations:  make(map[string]*trackedOperation),
		cancels:     installer.NewCancels(),
	}
	sr.busyAction.Store("")
	return sr
}

func (sr *serviceRunner) start(ctx context.Context) error {
	if err := sofcatlog.NewLog(sr.cfg); err != nil {
		return fmt.Errorf("initialize logger: %w", err)
	}
	for _, w := range sr.cfg.ManagedWarnings {
		slog.Warn(w)
	}

	interval, err := time.ParseDuration(sr.cfg.ServiceInterval)
	if err != nil || interval <= 0 {
		return fmt.Errorf("invalid service interval %q: %w", sr.cfg.ServiceInterval, err)
	}

	ln, err := listen(sr.cfg.ServicePipeName)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	sr.ln = ln

	sr.wg.Add(1)
	go func() {
		defer sr.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case queued := <-sr.queue:
				sr.busyAction.Store(queued.cmd.Action)
				sr.execMutex.Lock()
				resp, err := sr.executeCommandSafe(queued.cmd)
				sr.execMutex.Unlock()
				sr.busyAction.Store("")
				queued.result <- queuedResult{resp: resp, err: err}
			}
		}
	}()

	sr.wg.Add(1)
	go func() {
		defer sr.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		// A managed service_interval that the runs have read since the
		// ticker was set applies after each scheduled run.
		scheduledRun := func() {
			sr.scheduledRun(ctx)
			next, err := time.ParseDuration(sr.config().ServiceInterval)
			if err == nil && next > 0 && next != interval {
				slog.Info("service interval changed", "from", interval.String(), "to", next.String())
				interval = next
				ticker.Reset(interval)
			}
		}
		scheduledRun()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				scheduledRun()
			}
		}
	}()

	sr.wg.Add(1)
	go func() {
		defer sr.wg.Done()
		err := sr.serve(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("service endpoint failed", "err", err)
		}
	}()

	return nil
}

func (sr *serviceRunner) executeCommandSafe(cmd Command) (resp CommandResponse, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Warn(
				"panic during service command execution",
				"operation", cmd.Action,
				"recovered", recovered,
				"stack", string(debug.Stack()),
			)
			resp = CommandResponse{}
			err = fmt.Errorf("internal service panic while executing action %q", cmd.Action)
		}
	}()

	cmd.cancels = sr.cancels
	if cmd.Action == actionRun {
		sr.refresh()
	}
	return executeCommand(sr.config(), cmd, sr.managedRun)
}

// refreshConfig and refreshRoots read managed policy again; tests swap them.
var (
	refreshConfig = config.Refresh
	refreshRoots  = policy.Refresh
)

// config returns the configuration as the last run's start read it.
func (sr *serviceRunner) config() config.Configuration {
	sr.cfgMu.RLock()
	defer sr.cfgMu.RUnlock()
	return sr.cfg
}

// refresh reads the managed settings and the write roots policy again at the
// start of a run, so a profile or GPO that arrives, changes or goes away
// while the service runs needs no restart. The run uses that snapshot
// throughout, and so does every request until the next run. The pipe and the
// data directory, already in use, are not managed settings and stay.
func (sr *serviceRunner) refresh() {
	prev := sr.config()
	next := refreshConfig(prev)
	// start logged the first ones; a warning that stays is not repeated.
	if !slices.Equal(next.ManagedWarnings, prev.ManagedWarnings) {
		for _, w := range next.ManagedWarnings {
			slog.Warn(w)
		}
	}
	if d, err := time.ParseDuration(next.ServiceInterval); err != nil || d <= 0 {
		slog.Warn("invalid service interval; keeping the last one", "interval", next.ServiceInterval, "kept", prev.ServiceInterval)
		next.ServiceInterval = prev.ServiceInterval
	}
	sr.cfgMu.Lock()
	sr.cfg = next
	sr.cfgMu.Unlock()
	// Logs the roots at the first read and whenever they change.
	refreshRoots()
}

// scheduledRun runs the managed run on the service's own schedule. No client
// waits on it, so its failure goes to the log.
func (sr *serviceRunner) scheduledRun(ctx context.Context) {
	if _, err := sr.submit(ctx, Command{Action: actionRun}); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("scheduled managed run failed", "err", err)
	}
}

// stop closes the listener and waits for in-flight work until ctx is done.
// The caller has already cancelled the service context, so the queue worker
// starts no new command and the listener accepts no new request.
//
// A managed run already under way cannot be interrupted (it may be inside
// msiexec), and on Windows closing the listener connects to the service's own
// pipe, which can also wait. Every step therefore runs inside the wait, and
// stop gives up at ctx's deadline and lets the process exit. An installer
// child process outlives the service and finishes on its own; the next
// start's run converges the state.
func (sr *serviceRunner) stop(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		if sr.ln != nil {
			_ = sr.ln.Close()
		}
		sr.closeActiveConnections()
		sr.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		busy, _ := sr.busyAction.Load().(string)
		slog.Warn(
			"service stop deadline reached; abandoning in-progress work",
			"busyAction", busy,
			"openOperations", sr.openOperationCount(),
		)
	}
	sofcatlog.Close()
}

// openOperationCount is how many tracked operations have no terminal record.
func (sr *serviceRunner) openOperationCount() int {
	sr.operationsMu.Lock()
	defer sr.operationsMu.Unlock()
	open := 0
	for _, op := range sr.operations {
		if !op.done {
			open++
		}
	}
	return open
}

func (sr *serviceRunner) submit(ctx context.Context, cmd Command) (CommandResponse, error) {
	result := make(chan queuedResult, 1)
	select {
	case <-ctx.Done():
		return CommandResponse{}, ctx.Err()
	case sr.queue <- queuedCommand{cmd: cmd, result: result}:
	}

	select {
	case <-ctx.Done():
		return CommandResponse{}, ctx.Err()
	case out := <-result:
		return out.resp, out.err
	}
}

// serve accepts connections until the listener closes, handling each on its
// own goroutine. A client beyond the handler limit gets server_busy at once.
func (sr *serviceRunner) serve(ctx context.Context) error {
	for {
		conn, err := sr.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if ctx.Err() != nil {
			_ = conn.Close()
			return ctx.Err()
		}

		select {
		case sr.handlerSem <- struct{}{}:
			sr.trackActiveConnection(conn)
			sr.wg.Add(1)
			go func() {
				defer sr.wg.Done()
				defer func() {
					sr.untrackActiveConnection(conn)
					<-sr.handlerSem
				}()
				sr.handleConn(ctx, conn)
				// On Windows Close flushes, which waits until the client has read
				// everything; one that never reads must not keep the slot.
				_ = within(conn, writeTimeout, conn.Close)
			}()
		default:
			// The request is not read, so its id is unknown: JSON-RPC answers
			// with a null id, which clients accept for an error.
			writeError(conn, nil, newError(codeServerBusy, "service is busy; retry shortly", ""))
			_ = conn.Close()
		}
	}
}

var (
	errTimedOut        = errors.New("client did not keep up")
	errRequestTooLarge = fmt.Errorf("request exceeds %d bytes", maxRequestBytes)
)

// within runs fn, which does I/O on conn, and aborts that I/O if fn takes
// longer than d. Abort can land just before a Windows read starts and miss
// it, so it repeats until fn returns.
func within(conn clientConn, d time.Duration, fn func() error) error {
	stop := make(chan struct{})
	var expired atomic.Bool
	go func() {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-stop:
			return
		case <-timer.C:
		}
		expired.Store(true)
		for {
			conn.Abort()
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}()
	err := fn()
	close(stop)
	if expired.Load() {
		return fmt.Errorf("%w after %s: %v", errTimedOut, d, err) //nolint:errorlint // %v on purpose: classifying checks io.EOF before errTimedOut, so the aborted I/O error must not match
	}
	return err
}

// boundedConn gives every message the service writes writeTimeout to go out.
// json.Encoder writes each message with one Write.
type boundedConn struct {
	clientConn
}

func (c boundedConn) Write(p []byte) (n int, err error) {
	err = within(c.clientConn, writeTimeout, func() error {
		n, err = c.clientConn.Write(p)
		return err
	})
	return n, err
}

// cappedReader reads at most n bytes from r, then fails with
// errRequestTooLarge, which tells an oversized request from a short one.
type cappedReader struct {
	r io.Reader
	n int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, errRequestTooLarge
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	return n, err
}

func writeMessage(w io.Writer, msg any) error {
	return json.NewEncoder(w).Encode(msg)
}

func writeResult(w io.Writer, id json.RawMessage, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return writeMessage(w, rpcResponse{JSONRPC: jsonrpcVersion, ID: id, Result: raw})
}

func writeError(w io.Writer, id json.RawMessage, rpcErr *Error) {
	if err := writeMessage(w, rpcResponse{JSONRPC: jsonrpcVersion, ID: id, Error: rpcErr}); err != nil {
		slog.Warn("failed to write error response", "id", string(id), "code", rpcErr.Data.Code, "err", err)
	}
}

// validRequestID is whether id is a JSON-RPC request id: a string, a number
// or null. An absent id makes the request a notification.
func validRequestID(id json.RawMessage) bool {
	if len(id) == 0 || string(id) == "null" {
		return true
	}
	switch c := id[0]; {
	case c == '"', c == '-', c >= '0' && c <= '9':
		return true
	default:
		return false
	}
}

func decodeParams[T any](raw json.RawMessage) (T, error) {
	var params T
	if len(raw) == 0 || string(raw) == "null" {
		return params, nil
	}
	err := json.Unmarshal(raw, &params)
	return params, err
}

// handleConn reads one request from conn and answers it.
func (sr *serviceRunner) handleConn(ctx context.Context, conn clientConn) {
	// Every response and notification below must go out within writeTimeout.
	conn = boundedConn{conn}
	startedAt := time.Now()
	result := "error"
	var req rpcRequest
	defer func() {
		if recovered := recover(); recovered != nil {
			result = "error"
			slog.Warn(
				"panic while handling service request",
				"method", req.Method,
				"id", string(req.ID),
				"recovered", recovered,
				"stack", string(debug.Stack()),
			)
			writeError(conn, req.ID, newError(codeInternalError, "internal service error", ""))
		}
		slog.Debug(
			"service request lifecycle",
			"method", req.Method,
			"id", string(req.ID),
			"state", "completed",
			"result", result,
			"durationMs", time.Since(startedAt).Milliseconds(),
		)
	}()

	var raw json.RawMessage
	err := within(conn, requestReadTimeout, func() error {
		return json.NewDecoder(&cappedReader{r: conn, n: maxRequestBytes}).Decode(&raw)
	})
	switch {
	case err == nil:
	case errors.Is(err, io.EOF):
		// The client hung up without a request.
		result = "empty"
		return
	case errors.Is(err, errTimedOut):
		// Half a request, or none: hang up so the slot is free again.
		slog.Debug("no complete service request in time", "err", err)
		result = "timeout"
		return
	case errors.Is(err, errRequestTooLarge):
		slog.Warn("service request too large", "limitBytes", maxRequestBytes)
		writeError(conn, nil, newError(codeInvalidRequest, err.Error(), ""))
		return
	default:
		slog.Warn("failed to decode service request", "err", err)
		writeError(conn, nil, newError(codeParseError, "invalid JSON", ""))
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil || req.JSONRPC != jsonrpcVersion || strings.TrimSpace(req.Method) == "" || !validRequestID(req.ID) {
		id := req.ID
		if !validRequestID(id) || len(id) == 0 {
			id = nil
		}
		req = rpcRequest{}
		writeError(conn, id, newError(codeInvalidRequest, "not a JSON-RPC 2.0 request", ""))
		return
	}
	if len(req.ID) == 0 {
		// A notification asks for no response, and the service has no method
		// that is useful without one, so it is not acted on.
		slog.Debug("ignoring JSON-RPC notification", "method", req.Method)
		result = "ignored"
		return
	}

	logger := slog.With("method", req.Method, "id", string(req.ID))
	logger.Debug("service request", "state", "received")

	value, rpcErr := sr.dispatch(ctx, conn, req, logger)
	switch {
	case rpcErr != nil:
		result = rpcErr.Data.Code
		logger.Warn("service request failed", "code", rpcErr.Data.Code, "err", rpcErr.Message)
		writeError(conn, req.ID, rpcErr)
	case value == nil:
		// dispatch wrote the response itself (a stream).
		result = "ok"
	default:
		if err := writeResult(conn, req.ID, value); err != nil {
			logger.Warn("failed to write response", "err", err)
			return
		}
		result = "ok"
		logger.Debug("service response sent", "state", "responded")
	}
}

// dispatch runs one request. It returns the result to send, or the error to
// send, or neither when it has written the response itself.
func (sr *serviceRunner) dispatch(ctx context.Context, conn clientConn, req rpcRequest, logger *slog.Logger) (any, *Error) {
	switch req.Method {
	case methodGetServiceInfo:
		busy, _ := sr.busyAction.Load().(string)
		return ServiceInfo{
			Version:         version.Version().Version,
			ProtocolVersion: jsonrpcVersion,
			APIVersion:      apiVersion,
			Capabilities:    capabilities,
			Busy:            busy != "",
			UptimeSeconds:   int64(time.Since(sr.startedAt).Seconds()),
		}, nil

	case methodListOptionalInstalls:
		// What the caller's user agent last reported gives their user-scope
		// items' status.
		_, caller := requester(conn, logger)
		resp, err := sr.submit(ctx, Command{Action: actionListOptionalInstalls, caller: caller})
		if err != nil {
			return nil, commandError(err, "")
		}
		return listOptionalInstallsResponse{Items: resp.OptionalItems}, nil

	case methodGetBranding:
		// Branding is a read-only lookup the UI makes before opening its window,
		// so it skips the command queue rather than wait behind a managed run.
		resp, err := sr.executeCommandSafe(Command{Action: actionGetBranding})
		if err != nil {
			return nil, commandError(err, "")
		}
		return resp.Branding, nil

	case methodGetItemIcon:
		// A read of the icon cache the list call filled, so it skips the
		// command queue like getBranding.
		params, err := decodeParams[iconParams](req.Params)
		if err != nil || strings.TrimSpace(params.IconName) == "" {
			return nil, newError(codeInvalidParams, req.Method+" requires params.iconName", "")
		}
		return readIcon(sr.config(), params.IconName), nil

	case methodInstallItem, methodRemoveItem:
		return sr.dispatchMutation(ctx, conn, req, logger)

	case methodCancelOperation:
		params, err := decodeParams[operationParams](req.Params)
		operationID := strings.TrimSpace(params.OperationID)
		if err != nil || operationID == "" {
			return nil, newError(codeInvalidParams, req.Method+" requires params.operationId", "")
		}
		// A cancel must not wait in the queue behind the run it is meant to stop.
		_, caller := requester(conn, logger)
		if err := sr.cancelOperation(operationID, caller); err != nil {
			return nil, commandError(err, operationID)
		}
		return cancelOperationResponse{Canceled: true}, nil

	case methodStreamOperationStatus:
		params, err := decodeParams[operationParams](req.Params)
		operationID := strings.TrimSpace(params.OperationID)
		if err != nil || operationID == "" {
			return nil, newError(codeInvalidParams, req.Method+" requires params.operationId", "")
		}
		if !sr.hasTrackedOperation(operationID) {
			return nil, newError(codeUnknownOperation, "unknown operationId", operationID)
		}
		select {
		case sr.streamSem <- struct{}{}:
			defer func() { <-sr.streamSem }()
		default:
			return nil, newError(codeServerBusy, "too many operation streams; retry shortly", operationID)
		}
		if err := sr.streamOperationStatus(conn, req.ID, operationID); err != nil {
			logger.Warn("operation stream ended early", "operationId", operationID, "err", err)
		}
		return nil, nil

	case methodRun:
		return sr.dispatchRun(ctx, conn, req, logger)

	case methodListUserPlacements, methodReportUserPlacements:
		return sr.dispatchUserPlacements(conn, req, logger)

	default:
		return nil, newError(codeMethodNotFound, fmt.Sprintf("method %q not found", req.Method), "")
	}
}

// dispatchMutation runs an installItem or removeItem request and writes its
// AcceptedOperation itself, before scheduling the run that carries it out.
func (sr *serviceRunner) dispatchMutation(ctx context.Context, conn clientConn, req rpcRequest, logger *slog.Logger) (any, *Error) {
	params, err := decodeParams[itemParams](req.Params)
	itemName := strings.TrimSpace(params.ItemName)
	if err != nil || itemName == "" {
		return nil, newError(codeInvalidParams, req.Method+" requires params.itemName", "")
	}
	action := actionInstallItem
	if req.Method == methodRemoveItem {
		action = actionRemoveItem
	}
	// A mutation only writes the self-serve selection, under
	// manifest.UpdateSelfServe's lock, so it answers at once instead of
	// waiting behind a busy run; only the run it schedules below goes
	// through the queue. A mutation that lands mid-run does not change that
	// run: it keeps the plan it loaded, and the queued run reconciles the
	// newer selection afterwards. The run's own self-serve writes reload
	// under the same lock, so neither side loses the other's change.
	//
	// The caller is resolved first: the command checks it before it changes
	// anything (R32).
	requestedBy, caller := requester(conn, logger)
	resp, err := sr.executeCommandSafe(Command{Action: action, Items: []string{itemName}, Placement: strings.TrimSpace(params.Placement), caller: caller})
	if err != nil {
		if errors.Is(err, errNotAuthorized) {
			logger.Info("self-service request refused: not authorized", "item", itemName,
				"requestedBy", requestedBy.Name, "requestedByID", requestedBy.ID)
		}
		return nil, commandError(err, "")
	}
	logger.Info("self-service request accepted", "operationId", resp.OperationID, "item", itemName, "placement", params.Placement,
		"requestedBy", requestedBy.Name, "requestedByID", requestedBy.ID, "requestedByAdmin", caller.Admin)
	sr.registerTrackedOperation(itemName, requestedBy.Name, caller.ID, resp)
	accepted := AcceptedOperation{OperationID: resp.OperationID, Accepted: true, QueuedAtUTC: nowRFC3339UTC(), RequestedBy: requestedBy.Name}
	if err := writeResult(conn, req.ID, accepted); err != nil {
		logger.Warn("failed to write response", "err", err)
	}
	sr.scheduleRunAfterMutation(ctx, action, itemName, requestedBy.Name, caller.ID, resp.OperationID)
	return nil, nil
}

// dispatchRun runs a run request, an administrator's request for a managed
// run. It writes an AcceptedOperation at once, queues the run behind any under
// way, and writes a runResult notification when it has ended. A client that
// hangs up meanwhile does not stop the run; the write then fails and is
// logged.
func (sr *serviceRunner) dispatchRun(ctx context.Context, conn clientConn, req rpcRequest, logger *slog.Logger) (any, *Error) {
	requestedBy, caller := requester(conn, logger)
	if !caller.Admin {
		logger.Info("run request refused: not authorized", "requestedBy", requestedBy.Name, "requestedByID", requestedBy.ID)
		return nil, newError(codeNotAuthorized, "only an administrator can start a managed run", "")
	}
	select {
	case sr.runSem <- struct{}{}:
		defer func() { <-sr.runSem }()
	default:
		return nil, newError(codeServerBusy, "too many run requests waiting; retry shortly", "")
	}
	logger.Info("run request accepted", "requestedBy", requestedBy.Name, "requestedByID", requestedBy.ID)
	accepted := AcceptedOperation{Accepted: true, QueuedAtUTC: nowRFC3339UTC(), RequestedBy: requestedBy.Name}
	if err := writeResult(conn, req.ID, accepted); err != nil {
		logger.Warn("failed to write response", "err", err)
		return nil, nil
	}

	// The run reports progress to any open operation whose item it reaches,
	// as the run a mutation schedules does.
	resp, err := sr.submit(ctx, Command{Action: actionRun, progress: sr.operationProgressCallback()})
	result := RunResult{Completed: err == nil, FailedItems: []string{}, DeferredItems: []string{}}
	switch {
	case errors.Is(err, context.Canceled):
		result.ErrorCode = "canceled"
	case err != nil:
		// The run's error can name repository URLs and local paths, so the
		// client is told to see the log, as for a mutation's run.
		logger.Warn("requested managed run failed", "err", err)
		result.ErrorCode = "managed_run_failed"
	}
	if resp.report != nil {
		for _, failed := range resp.report.FailedItems {
			result.FailedItems = append(result.FailedItems, failed.Name)
		}
		for _, deferred := range resp.report.DeferredItems {
			result.DeferredItems = append(result.DeferredItems, deferred.Name)
		}
	}
	logger.Info("requested managed run ended", "completed", result.Completed, "errorCode", result.ErrorCode,
		"failedItems", result.FailedItems, "deferredItems", result.DeferredItems)
	params, err := json.Marshal(result)
	if err == nil {
		err = writeMessage(conn, rpcNotification{JSONRPC: jsonrpcVersion, Method: notificationRunResult, Params: params})
	}
	if err != nil {
		logger.Warn("failed to write run result", "err", err)
	}
	return nil, nil
}

// requester is the user on the other end of conn. who is the record of who
// asked for a mutation: a user whose name did not resolve is logged at debug
// and recorded as "" (with whatever ID was resolved). caller is the user
// authorization sees: resolved whenever the transport read an ID, even if the
// name lookup failed, and otherwise the zero peer, which is never an
// administrator and matches no recorded selector or requester (R32).
func requester(conn clientConn, logger *slog.Logger) (who, caller peer) {
	who, err := conn.Peer()
	if err != nil {
		logger.Debug("could not resolve the caller's identity", "id", who.ID, "err", err)
		if who.ID == "" {
			return peer{}, peer{}
		}
		return peer{ID: who.ID}, peer{ID: who.ID, Admin: who.Admin}
	}
	return who, who
}

// commandError maps a command's failure to its JSON-RPC error.
func commandError(err error, operationID string) *Error {
	switch {
	case errors.Is(err, errNotCancelable):
		return newError(codeOperationNotCancelable, err.Error(), operationID)
	case errors.Is(err, errItemNotAvailable):
		return newError(codeItemNotAvailable, err.Error(), operationID)
	case errors.Is(err, errItemNotRemovable):
		return newError(codeItemNotRemovable, err.Error(), operationID)
	case errors.Is(err, errNotAuthorized):
		return newError(codeNotAuthorized, err.Error(), operationID)
	case errors.Is(err, errInvalidPlacement):
		return newError(codeInvalidParams, err.Error(), operationID)
	default:
		// Any local user reads this message, and a fetch or file error can
		// name repository URLs and local paths, so it stays in the log.
		slog.Warn("service command failed", "operationId", operationID, "err", err)
		return newError(codeCommandFailed, "the service could not complete the request; see the SofCat service log", operationID)
	}
}

// scheduleRunAfterMutation queues the run that carries out a mutation and ends
// its operation with the outcome. The run records requestedBy against the item
// in the inventory. A run that changed the requester's user-scope placements
// (requestedByID) ends the operation only once their helper has reported, or
// its wait has run out (awaitUserHelper).
func (sr *serviceRunner) scheduleRunAfterMutation(ctx context.Context, action, itemName, requestedBy, requestedByID, operationID string) {
	if action != actionInstallItem && action != actionRemoveItem {
		return
	}

	sr.wg.Add(1)
	go func() {
		defer sr.wg.Done()
		run := Command{Action: actionRun, progress: sr.operationProgressCallback()}
		if requestedBy != "" {
			run.requestedBy = map[string]string{itemName: requestedBy}
		}
		// Read before the run, and watching from then on: the helper the run
		// starts can report before the run returns.
		base := sr.newUserHelperBaseline(itemName, requestedByID)
		defer sr.unwatchUserReports(base.watch)
		resp, err := sr.submit(ctx, run)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				sr.appendOperationEvent(operationID, OperationStatus{
					State:      "Canceled",
					Message:    "Operation canceled",
					CanceledBy: "service",
				})
				return
			}
			slog.Warn(
				"failed to run managed action after service mutation",
				"operation", action,
				"operationId", operationID,
				"err", err,
			)
			sr.appendOperationEvent(operationID, OperationStatus{
				State:           "Failed",
				ProgressPercent: new(100),
				Message:         "Operation failed",
				ErrorCode:       "managed_run_failed",
				// The run's error can name repository URLs and local paths;
				// the log above has it.
				ErrorMessage: "the managed run failed; see the SofCat service log",
			})
			return
		}
		sr.appendOperationEvent(operationID, sr.awaitUserHelper(ctx, operationID, itemName, base, resolveTerminalEvent(itemName, resp.report)))
	}()
}

// operationProgressCallback records a run's progress on the open operations it
// concerns. A run reconciles every item, so a record goes to each open
// operation whose item it is, or whose install or removal brings it along as a
// dependency or updater: the operation that scheduled the run, and any other
// still waiting for its own. Records no open operation asked for, such as a
// failed install retried every run, go only to the service log; on another
// item's card they would read as that item's progress.
func (sr *serviceRunner) operationProgressCallback() installer.ProgressFn {
	return func(item catalog.Item, pulledBy []string, state string, percent int, message string) {
		mappedState := ""
		switch state {
		case "downloading":
			mappedState = "Downloading"
		case "installing":
			mappedState = "Installing"
		case "removing":
			mappedState = "Removing"
		case "done":
			mappedState = "ItemCompleted"
		case "failed":
			mappedState = "ItemFailed"
		default:
			return
		}
		sr.operationsMu.Lock()
		defer sr.operationsMu.Unlock()
		for operationID, op := range sr.operations {
			name := op.requestedItemName
			if op.done || item.Name != name && !slices.Contains(pulledBy, name) && !slices.Contains(item.UpdateFor, name) {
				continue
			}
			sr.appendOperationEventLocked(operationID, OperationStatus{
				ItemName:        item.Name,
				DisplayName:     orDefault(item.DisplayName, item.Name),
				State:           mappedState,
				ProgressPercent: measured(percent),
				Message:         message,
			})
		}
	}
}

// resolveTerminalEvent reads the mutated item's real outcome from the run report
// (keyed by catalog name, R13) and returns the honest terminal event (R10). A
// nil report (unexpected, but a nil error means the run succeeded) resolves to
// Succeeded. ItemName and DisplayName stay empty: appendOperationEvent fills both
// from the operation, which by then knows the item's catalog display name.
func resolveTerminalEvent(itemName string, rep *report.Report) OperationStatus {
	if rep != nil {
		for _, failed := range rep.FailedItems {
			if failed.Name == itemName {
				return OperationStatus{
					State:           "Failed",
					ProgressPercent: new(100),
					Message:         "Operation failed",
					ErrorCode:       orDefault(failed.Code, "item_failed"),
					ErrorMessage:    failed.Error,
				}
			}
		}
		for _, deferred := range rep.DeferredItems {
			if deferred.Name == itemName {
				return OperationStatus{
					State:           "Deferred",
					ProgressPercent: new(100),
					Message:         deferred.Reason,
					ErrorCode:       orDefault(deferred.Code, "blocked_by_running_app"),
					ErrorMessage:    deferred.Reason,
					BlockingApps:    deferred.BlockingApps,
				}
			}
		}
	}
	return OperationStatus{
		State:           "Succeeded",
		ProgressPercent: new(100),
		Message:         "Operation completed",
	}
}

// streamOperationStatus acknowledges the stream, then sends every record of
// operationID as an operationStatus notification, from the first, until the
// terminal one.
func (sr *serviceRunner) streamOperationStatus(w io.Writer, id json.RawMessage, operationID string) error {
	if err := writeResult(w, id, streamOperationStatusAckResponse{StreamAccepted: true}); err != nil {
		return err
	}
	slog.Debug("stream ack sent", "operationId", operationID)

	sent := 0
	for {
		events, done, ok := sr.snapshotTrackedOperation(operationID)
		if !ok {
			// Only finished operations are pruned, and their terminal record
			// has gone out already, so this is not expected.
			return errors.New("operation is no longer tracked")
		}
		for ; sent < len(events); sent++ {
			params, err := json.Marshal(events[sent])
			if err != nil {
				return err
			}
			if err := writeMessage(w, rpcNotification{JSONRPC: jsonrpcVersion, Method: notificationOperationStatus, Params: params}); err != nil {
				return err
			}
		}
		if done {
			return nil
		}
		time.Sleep(streamPollSleep)
	}
}

// registerTrackedOperation starts the record of the installItem or removeItem
// operation resp accepted for itemName. resp.displayName is the catalog display
// name when the mutation knew it; otherwise the item name stands in until a
// progress event for the item carries the catalog name.
func (sr *serviceRunner) registerTrackedOperation(itemName, requestedBy, requestedByID string, resp CommandResponse) {
	operationID := resp.OperationID
	if strings.TrimSpace(operationID) == "" || strings.TrimSpace(itemName) == "" {
		return
	}
	displayName := orDefault(strings.TrimSpace(resp.displayName), itemName)
	sr.operationsMu.Lock()
	defer sr.operationsMu.Unlock()
	sr.pruneTrackedOperationsLocked(time.Now())
	sr.operations[operationID] = &trackedOperation{
		requestedItemName:    itemName,
		requestedBy:          requestedBy,
		requestedByID:        requestedByID,
		requestedDisplayName: displayName,
		prior:                resp.prior,
		requested:            resp.requested,
	}
	sr.appendOperationEventLocked(operationID, OperationStatus{
		State:   "Queued",
		Message: "Operation queued",
	})
}

func (sr *serviceRunner) appendOperationEvent(operationID string, event OperationStatus) {
	if strings.TrimSpace(operationID) == "" {
		return
	}
	sr.operationsMu.Lock()
	defer sr.operationsMu.Unlock()
	sr.appendOperationEventLocked(operationID, event)
}

// appendOperationEventLocked is appendOperationEvent with operationsMu held. It
// stamps the record with the operation, its sequence number and the time. An
// operation that already has its terminal record takes no more: a user cancel
// ends it while the run it was waiting for still reports.
func (sr *serviceRunner) appendOperationEventLocked(operationID string, event OperationStatus) {
	op, ok := sr.operations[operationID]
	if !ok || op.done {
		return
	}
	if strings.TrimSpace(event.ItemName) == "" {
		event.ItemName = op.requestedItemName
	}
	// Progress events carry the catalog display name. Remember it for the
	// requested item so the records filled in below (the terminal one from the
	// run report, a service cancel or failure) name the item the same way.
	if event.ItemName == op.requestedItemName && strings.TrimSpace(event.DisplayName) != "" {
		op.requestedDisplayName = event.DisplayName
	}
	if strings.TrimSpace(event.DisplayName) == "" {
		event.DisplayName = op.requestedDisplayName
	}
	now := time.Now()
	event.OperationID = operationID
	event.RequestedBy = op.requestedBy
	event.Seq = len(op.events) + 1
	event.TimestampUTC = now.UTC().Format(timestampLayout)
	op.events = append(op.events, event)
	op.lastUpdated = now
	// Single choke point for tracked-operation transitions; log the state with
	// the operationId the service already has in hand.
	slog.Debug(
		"operation status event",
		"operationId", operationID,
		"seq", event.Seq,
		"state", event.State,
		"progressPercent", event.ProgressPercent,
	)
	if IsTerminalOperationState(event.State) {
		op.done = true
		op.completedAt = now
	}
	sr.pruneTrackedOperationsLocked(now)
}

// cancelOperation is cancelOperation. It accepts only while the operation is
// open and no run has started its item's install or uninstall command; it then
// reverts the request's self-serve selection, withdraws the item from the run
// under way (aborting its download), and ends the operation with a Canceled
// record from the user. Every refusal wraps errNotCancelable, except that a
// caller other than the operation's requester or an administrator gets
// errNotAuthorized (R32).
func (sr *serviceRunner) cancelOperation(operationID string, caller peer) error {
	sr.operationsMu.Lock()
	defer sr.operationsMu.Unlock()
	op, ok := sr.operations[operationID]
	switch {
	case !ok:
		return fmt.Errorf("%w: unknown operationId", errNotCancelable)
	case op.done:
		return fmt.Errorf("%w: it has already finished", errNotCancelable)
	case !authorized(op.requestedByID, caller):
		return fmt.Errorf("%w: %s", errNotAuthorized, op.requestedDisplayName)
	case op.awaitingHelper:
		return fmt.Errorf("%w: work on %s has already started", errNotCancelable, op.requestedDisplayName)
	}
	err := withdrawItem(sr.config(), sr.cancels, op.requestedItemName, op.prior, op.requested)
	if errors.Is(err, errNotCancelable) {
		return fmt.Errorf("%w: work on %s has already started", errNotCancelable, op.requestedDisplayName)
	}
	if err != nil {
		return err
	}
	sr.appendOperationEventLocked(operationID, OperationStatus{
		State:      "Canceled",
		Message:    "Canceled by user",
		CanceledBy: "user",
	})
	return nil
}

func (sr *serviceRunner) hasTrackedOperation(operationID string) bool {
	sr.operationsMu.Lock()
	defer sr.operationsMu.Unlock()
	_, ok := sr.operations[operationID]
	return ok
}

func (sr *serviceRunner) snapshotTrackedOperation(operationID string) ([]OperationStatus, bool, bool) {
	sr.operationsMu.Lock()
	defer sr.operationsMu.Unlock()
	op, ok := sr.operations[operationID]
	if !ok {
		return nil, false, false
	}
	out := make([]OperationStatus, len(op.events))
	copy(out, op.events)
	return out, op.done, true
}

func (sr *serviceRunner) pruneTrackedOperationsLocked(now time.Time) {
	for id, op := range sr.operations {
		if op.done && !op.completedAt.IsZero() && now.Sub(op.completedAt) > trackedCompletedOperationTTL {
			delete(sr.operations, id)
		}
	}

	if len(sr.operations) <= trackedOperationsMaxCount {
		return
	}

	type doneOp struct {
		id          string
		completedAt time.Time
	}
	done := make([]doneOp, 0, len(sr.operations))
	for id, op := range sr.operations {
		if !op.done {
			continue
		}
		done = append(done, doneOp{id: id, completedAt: op.completedAt})
	}
	sort.Slice(done, func(i, j int) bool {
		return done[i].completedAt.Before(done[j].completedAt)
	})
	for _, candidate := range done {
		if len(sr.operations) <= trackedOperationsMaxCount {
			return
		}
		delete(sr.operations, candidate.id)
	}
}

func (sr *serviceRunner) trackActiveConnection(conn clientConn) {
	sr.activeConnMu.Lock()
	defer sr.activeConnMu.Unlock()
	sr.activeConns[conn] = struct{}{}
}

func (sr *serviceRunner) untrackActiveConnection(conn clientConn) {
	sr.activeConnMu.Lock()
	defer sr.activeConnMu.Unlock()
	delete(sr.activeConns, conn)
}

// closeActiveConnections aborts and closes every connection still being
// handled, so a handler blocked reading a request or writing a stream returns
// (closing alone does not interrupt a synchronous Windows pipe read).
func (sr *serviceRunner) closeActiveConnections() {
	sr.activeConnMu.Lock()
	conns := make([]clientConn, 0, len(sr.activeConns))
	for conn := range sr.activeConns {
		conns = append(conns, conn)
	}
	sr.activeConnMu.Unlock()
	for _, conn := range conns {
		conn.Abort()
		_ = conn.Close()
	}
}

// measured is a progress event's percent on the wire: nil, so the field is
// left out, when the installer measured nothing (installer.NoPercent).
func measured(percent int) *int {
	if percent < 0 {
		return nil
	}
	return &percent
}
