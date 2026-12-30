package localcell

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
)

var syncFile = func(f *os.File) error { return f.Sync() }

// syncJournalDirectory publishes the directory entries for operations.jsonl
// and journal/ at the first append. Tests replace it to observe their order.
var syncJournalDirectory = syncDirectory

// syncPrivateDirParent persists a newly created directory's parent entry after
// privacy checks pass. Tests replace it; production always uses syncDirectory.
var syncPrivateDirParent = syncDirectory

// beforePasswordWrite observes the opened password temporary immediately before
// its first data write. It is nil outside tests.
var beforePasswordWrite func(f *os.File)

var errLocalDirectory = errors.New("local cell directory is missing or not a real directory")
var errLocalDirectoryPrivate = errors.New("local cell directory must be private and owned by the current user")
var errLocalParentUnavailable = errors.New("local cell parent directory is unavailable")
var errLocalParentChanged = errors.New("local cell parent directory identity changed")

func privateDir(path string, create bool) error {
	created := false
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && create {
		if err = makePrivateDir(path); err != nil {
			return errors.New("cannot create private local cell directory")
		}
		created = true
		info, err = os.Lstat(path)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errLocalDirectory
	}
	if !privateOwnedDir(path, info) {
		return errLocalDirectoryPrivate
	}
	if created {
		if err := syncPrivateDirParent(filepath.Dir(path)); err != nil {
			return errors.New("cannot sync local cell parent directory")
		}
	}
	return nil
}

func (c *Cell) validateRoot(create bool) error {
	if c.observeRootWalk != nil {
		c.observeRootWalk(true)
	}
	if err := validatePrivateTreeRetried(c.cfg.Root); err != nil {
		return err
	}
	if c.observeRootWalk != nil {
		c.observeRootWalk(false)
	}
	// Resolve parent aliases once at the trust boundary; never follow a root or
	// layout symlink. Callers must supply an existing parent directory.
	parent, err := filepath.EvalSymlinks(filepath.Dir(c.cfg.Root))
	if err != nil {
		return errLocalParentUnavailable
	}
	if filepath.Join(parent, filepath.Base(c.cfg.Root)) != c.cfg.Root {
		return errLocalParentChanged
	}
	if err := privateDir(c.cfg.Root, create); err != nil {
		return err
	}
	for _, name := range []string{"pg", "spool", "run", "journal", "logs", "tmp", "home", "recovery"} {
		if _, err := os.Lstat(c.path(name)); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if name == "pg" {
			if err := c.validatePostgresDirectory(); err != nil {
				return err
			}
			continue
		}
		if err := privateDir(c.path(name), false); err != nil {
			return err
		}
	}
	return nil
}

// validateRootTree runs validate(root), one complete read-only private-tree
// walk, as an attempt of the shared bounded retry: on Windows a concurrent
// private creation, publication or removal can meet a transient native
// failure (slice FLAKE-63). A walk that
// met a vanished object (os.ErrNotExist) is an incomplete pass, never an absence:
// it is walked again with the same backoff inside the same budget, and still
// incomplete when the budget ends it is errPrivateLayout (LC-TREEWALK-F1); an
// absent root is a passing walk. Any other failure returns the last walk's
// error. A lasting cause costs one budget per crossing.
func validateRootTree(root string, validate func(string) error, transient func(error) bool, h leasePublishHooks) error {
	retryable := func(err error) bool { return transient(err) || errors.Is(err, os.ErrNotExist) }
	_, err := retryPublish(func() error { return validate(root) }, retryable, h)
	if errors.Is(err, os.ErrNotExist) {
		return errPrivateLayout
	}
	return err
}

// Every private-tree walker's one retry boundary, never retried again (FLAKE-63B).
var validatePrivateTreeRetried = func(root string) error {
	return validateRootTree(root, validatePrivateTree, runtimeconfig.WindowsPrivateTransient, leasePublishHooks{})
}

func (c *Cell) layout() error {
	for _, name := range []string{"spool", "run", "journal", "logs", "tmp", "home"} {
		if err := privateDir(c.path(name), true); err != nil {
			return err
		}
	}
	return nil
}

// openRegular opens path through openPrivateReader, which never waits on what
// it opens and never follows a link at the last element, and returns the handle
// only once the handle's own stat shows a regular file, before any byte is read.
// A failed stat of the handle examined nothing: inspect, never irregular.
// A failed open is classified by Lstat as the check before the open used to be:
// os.ErrNotExist when absent below a directory, else inspect, irregular (a
// refused link too) or open. Nothing is read on that path.
func openRegular(ctx context.Context, path string, inspect, irregular, open error) (*os.File, error) {
	return openRegularBy(ctx, openPrivateReader, nil, path, inspect, irregular, open)
}

// leaseWaitCut is a lease wait ended by its context: it unwraps to the
// context's own error, never to would-block or not-exist, so it is never
// read as a lease refusal or as an absent file.
type leaseWaitCut struct{ cause error }

func (e *leaseWaitCut) Error() string { return "local cell lease wait ended: " + e.cause.Error() }
func (e *leaseWaitCut) Unwrap() error { return e.cause }

// leaseWaitDetachedKey marks a context whose lease waits never end early.
type leaseWaitDetachedKey struct{}

// leaseWaitDetached keeps the released commands' documented wait (Checkpoint,
// DeleteCheckpoint, Inspect): neither --timeout nor a first signal ends a lease
// wait below it. Every other use of ctx (its deadline, its cancellation) is
// unchanged.
func leaseWaitDetached(ctx context.Context) context.Context {
	return context.WithValue(ctx, leaseWaitDetachedKey{}, true)
}

// openRegularBy is openRegular through openReader, a per-OS open that never
// waits either (openPostgresReader below pg/). A reader whose check before the
// open also bounded the size or required privacy passes it as accept, which
// judges the same stat on both paths: a regular file it refuses is irregular.
// A lease wait that ctx ended returns its cut as it is, before any Lstat, so
// it never reads as absent, inspect, irregular or open.
func openRegularBy(ctx context.Context, openReader func(context.Context, string) (*os.File, error), accept func(os.FileInfo) bool, path string, inspect, irregular, open error) (*os.File, error) {
	f, err := openReader(ctx, path)
	if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
		return nil, cut
	}
	if err != nil {
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, os.ErrNotExist) && absentBelowDirectory(path):
			return nil, os.ErrNotExist
		case err != nil:
			return nil, inspect
		case !regularFile(info, accept):
			return nil, irregular
		}
		return nil, open
	}
	switch info, err := f.Stat(); {
	case err != nil:
		_ = f.Close()
		return nil, inspect
	case !regularFile(info, accept):
		_ = f.Close()
		return nil, irregular
	}
	return f, nil
}

func regularFile(info os.FileInfo, accept func(os.FileInfo) bool) bool {
	return info.Mode().IsRegular() && (accept == nil || accept(info))
}

// absentBelowDirectory says whether a not-exist Lstat of path may read as
// absent. On Windows a file where a directory is expected reports path not
// found, a not-exist error (ENOTDIR is ERROR_PATH_NOT_FOUND there); on Unix it
// is ENOTDIR, never not-exist, so Unix keeps the error's own answer.
func absentBelowDirectory(path string) bool {
	return runtime.GOOS != "windows" || nearestAncestorIsDirectory(path)
}

// nearestAncestorIsDirectory stats path's ancestors upward, following links
// as path resolution does, and reports whether the first that exists is a
// directory; an ancestor that cannot be examined, or none, is not.
func nearestAncestorIsDirectory(path string) bool {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err == nil {
			return info.IsDir()
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			return false
		}
	}
}

// openRegularWriter opens path through openPrivateWriter, which never waits on
// what it opens and refuses a link at the last element, and returns a regular
// file checked on its handle before any byte is written, in blocking mode. A
// failed open is irregular when Lstat shows what is not a regular file at the
// name, else failed: an absent name too is a refusal, never success.
// A wait that ctx ended returns its cut as it is, before any Lstat.
func openRegularWriter(ctx context.Context, path string, flags int, mode os.FileMode, irregular, failed error) (*os.File, error) {
	f, err := openPrivateWriter(ctx, path, flags, mode)
	if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
		return nil, cut
	}
	if err != nil {
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
			return nil, irregular
		}
		return nil, failed
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, irregular
	}
	if err := blockingWriter(f); err != nil {
		_ = f.Close()
		return nil, failed
	}
	return f, nil
}

// readRegular reads all of what openRegularBy opened; a failed read is open.
func readRegular(ctx context.Context, openReader func(context.Context, string) (*os.File, error), accept func(os.FileInfo) bool, path string, inspect, irregular, open error) ([]byte, error) {
	f, err := openRegularBy(ctx, openReader, accept, path, inspect, irregular, open)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, open
	}
	return data, nil
}

func readJSON(ctx context.Context, path string, dst any) error {
	f, err := openRegular(ctx, path, errors.New("cannot inspect local cell record"),
		errors.New("local cell record must be a regular file"), errors.New("cannot open local cell record"))
	if err != nil {
		return err
	}
	return decodeLocalRecord(f, dst)
}

func decodeLocalRecord(f *os.File, dst any) error {
	defer func() { _ = f.Close() }()
	decoder := json.NewDecoder(io.LimitReader(f, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return errors.New("invalid local cell record")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid trailing local cell record")
	}
	return nil
}

func readManifest(ctx context.Context, root string) (*Manifest, error) {
	return readManifestBy(ctx, root, readJSON)
}

func readManifestBy(ctx context.Context, root string, read func(context.Context, string, any) error) (*Manifest, error) {
	var m Manifest
	if err := read(ctx, filepath.Join(root, "manifest.json"), &m); err != nil {
		return nil, err
	}
	if m.LayoutVersion != LayoutVersion {
		return nil, errors.New("unsupported local cell layout version")
	}
	if err := validatePrincipalLayout(&m); err != nil {
		return nil, err
	}
	if m.InstallationID == "" || m.Database != localDatabaseName || m.Role != "localcell" {
		return nil, errors.New("invalid local cell manifest identity")
	}
	if err := validateRuntimeSettings(m.MigrationWait, m.JobRestartPolicy); err != nil {
		return nil, err
	}
	if m.Cleanup != nil && (m.Cleanup.Operation != "remove" || m.Cleanup.Step != "runtime_cleanup" || m.Cleanup.State != "started" || m.Cleanup.At.IsZero()) {
		return nil, errors.New("invalid local cell cleanup journal checkpoint")
	}
	seen := map[int]bool{}
	for _, port := range m.Ports.all() {
		if port < 1 || port > 65535 || seen[port] {
			return nil, errors.New("invalid local cell manifest ports")
		}
		seen[port] = true
	}
	return &m, nil
}

// writeAtomic publishes value as indented JSON with the same shared bounded
// publication retry as writeAtomicBytes.
func writeAtomic(path string, value any, beforeRename func() error) error {
	_, err := publishAtomic(func() error { return writeAtomicOnce(path, value, beforeRename) }, leasePublishHooks{})
	return err
}

// writeAtomicOnce is one complete attempt of writeAtomic: the record encoding
// and one atomic publication. Only the shared retry may repeat it.
func writeAtomicOnce(path string, value any, beforeRename func() error) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return errors.New("cannot encode local cell record")
	}
	return writeAtomicBytesOnce(path, append(data, '\n'), beforeRename)
}

// writeAtomicBytes publishes data as one private atomic record replacement. On
// Windows a concurrent private-tree validation holds each object it checks
// without delete sharing, so replacing the target or its pending source can be
// refused for a moment. Only that private sharing or access refusal is retried,
// within the lease publisher's bounds; every other failure, like every failure
// off Windows, is a single attempt that returns its unchanged error. Each
// attempt is a complete atomic publication with a fresh pending source.
func writeAtomicBytes(path string, data []byte, beforeRename func() error) error {
	_, err := publishAtomic(func() error { return writeAtomicBytesOnce(path, data, beforeRename) }, leasePublishHooks{})
	return err
}

// publishAtomic is the one bounded retry of a private atomic publication. Each
// attempt must be one complete publication; no caller may retry it again, so
// the lease budget can never compound.
func publishAtomic(attempt func() error, h leasePublishHooks) (int, error) {
	return retryPublish(attempt, func(err error) bool { return runtimeconfig.WindowsPrivateTransient(err) }, h)
}

// These recognisers describe createPrivateTemp's two platform generators.
// Keep both available everywhere so each platform tests the complete contract.
func unixPrivateTempName(name string) bool {
	suffix, ok := strings.CutPrefix(name, ".pending-")
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

func windowsPrivateTempName(name string) bool {
	suffix, ok := strings.CutPrefix(name, ".pending-")
	return ok && len(suffix) == 24 && strings.Trim(suffix, "0123456789abcdef") == ""
}

type atomicRecordPolicy struct {
	invalid, create, persist error
	beforeWrite              func(*os.File)
	syncRecordDirectory      func(string) error
}

func writeAtomicBytesOnce(path string, data []byte, beforeRename func() error) error {
	policy := atomicRecordPolicy{
		invalid: errors.New("local cell record must be a regular file"),
		create:  errors.New("cannot create local cell record"),
		beforeWrite: func(f *os.File) {
			if (filepath.Base(path) == "postgres.password" || filepath.Base(filepath.Dir(path)) == "credentials") && beforePasswordWrite != nil {
				beforePasswordWrite(f)
			}
		},
		persist: errors.New("cannot persist local cell record"),
	}
	return writeAtomicRecord(path, data, beforeRename, nil, policy)
}

// An update record supplies a hold check that also governs temporary cleanup.
func writeAtomicRecord(path string, data []byte, beforeRename, check func() error, policy atomicRecordPolicy) error {
	if check == nil {
		check = func() error { return nil }
	}
	if err := validateWriteTarget(path); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return policy.invalid
	}
	if err := check(); err != nil {
		return err
	}
	f, err := createPrivateTemp(filepath.Dir(path))
	if err != nil {
		return policy.create
	}
	defer func() {
		if check() == nil {
			_ = removePrivateFile(f.Name())
		}
	}()
	if policy.beforeWrite != nil {
		policy.beforeWrite(f)
	}
	if err = check(); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = check()
	}
	if err == nil {
		err = syncFile(f)
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return policy.persist
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := validateWriteTarget(path); err != nil {
		return err
	}
	if err := validateWriteTarget(f.Name()); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if err := publishPrivateFile(f.Name(), path); err != nil {
		return &publishError{cause: err}
	}
	if err := check(); err != nil {
		return err
	}
	if policy.syncRecordDirectory != nil {
		return policy.syncRecordDirectory(filepath.Dir(path))
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil // File data is flushed; directory fsync has no portable Windows API.
	}
	// The name, a separator and a dot resolve only a directory; anything else fails unopened, so nothing waits.
	d, err := os.Open(path + string(filepath.Separator) + ".")
	if err != nil {
		return errors.New("cannot open local cell directory for sync")
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return errors.New("cannot sync local cell directory")
	}
	return nil
}

type journalEntry struct {
	Operation string    `json:"operation"`
	Step      string    `json:"step"`
	State     string    `json:"state"`
	At        time.Time `json:"at"`
	Cause     string    `json:"cause,omitempty"`
}

// journal appends each value plus its newline in ONE write, then fsyncs before
// acknowledging success. An unterminated final line was never acknowledged;
// readJournal identifies the crash signatures that Repair may discard.
func (c *Cell) journal(ctx context.Context, operation, step, state string) error {
	return c.journalCause(ctx, operation, step, state, "")
}

// journalCause is journal with an optional fixed cause. When the append creates
// operations.jsonl, sync journal/ and then the cell root to publish both names.
// Existing-file appends sync only the file. A failed directory sync leaves
// the complete, file-synced record in place for Repair.
func (c *Cell) journalCause(ctx context.Context, operation, step, state, cause string) error {
	path := c.path("journal", "operations.jsonl")
	irregular := errors.New("local cell journal must be a regular file")
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return irregular
	}
	// Only an absent pathname can be created by the open below; an existing one
	// never reports not-exist. Journal writers hold the root operation lock, so
	// nothing else creates or unlinks the file between this Lstat and the open.
	created := errors.Is(err, os.ErrNotExist)
	f, err := openRegularWriter(ctx, path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600, irregular, errors.New("cannot open local cell journal"))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	data, err := json.Marshal(journalEntry{Operation: operation, Step: step, State: state, At: time.Now().UTC(), Cause: cause})
	if err != nil {
		return errors.New("cannot encode local cell journal")
	}
	data = append(data, '\n')
	if n, err := f.Write(data); err != nil || n != len(data) {
		return errors.New("cannot append local cell journal")
	}
	if err := syncFile(f); err != nil {
		return errors.New("cannot sync local cell journal")
	}
	if created {
		if err := syncJournalDirectory(c.path("journal")); err != nil {
			return errors.New("cannot sync local cell journal directory")
		}
		if runtime.GOOS != "windows" {
			if err := syncJournalDirectory(c.cfg.Root); err != nil {
				return errors.New("cannot sync local cell journal directory")
			}
		}
	}
	return nil
}

// journalProgress contains only validated, newline-terminated records. The
// durable prefix may be empty when the first append tears.
type journalProgress struct {
	pending        *Interruption
	cleanupOnly    bool // pending came from the manifest, not an open journal operation
	done           map[string]bool
	durableBytes   int64
	contentOK      bool // the parsed prefix and suffix meet checkpoint journal repair's content checks
	tornTail       bool
	readFile       os.FileInfo // the read handle's stat; nil (matching no file) when absent or unstatable
	absent         bool        // openRegular positively observed the name missing
	updateID       string
	updateState    updateState
	updateMaxState updateState
	updateComplete bool
}

func (p journalProgress) installComplete(manifests ...*Manifest) bool {
	complete := p.pending != nil && p.pending.Operation == "install" &&
		p.done["initdb"] && p.done["configure"] && p.done["postgres"] && p.done["database"]
	if len(manifests) != 0 && manifests[0] != nil && manifests[0].PrincipalLayoutVersion != 0 {
		for _, step := range selectedInstallSteps {
			complete = complete && p.done[step]
		}
	}
	return complete
}

// readJournal relies on journal writing each value plus newline in ONE write
// followed by fsync. A final line without its newline was never acknowledged.
// After trimming trailing crash zero-fill, only an empty tail, a JSON prefix, or
// exactly one complete JSON value may be discarded, even at byte zero. Committed
// records and all other corruption remain fail-closed.
func (c *Cell) readJournal(ctx context.Context, evidence ...*journalUpdateEvidence) (journalProgress, error) {
	var progress journalProgress
	invalid := errors.New("invalid local cell journal")
	f, err := openRegular(ctx, c.path("journal", "operations.jsonl"), invalid, invalid, errors.New("cannot read local cell journal"))
	if errors.Is(err, os.ErrNotExist) {
		progress.pending, err = c.cleanupInterruption(ctx)
		progress.cleanupOnly = progress.pending != nil
		progress.absent = err == nil
		return progress, err
	}
	if err != nil {
		return progress, err
	}
	defer func() { _ = f.Close() }()
	observed, _ := f.Stat()
	progress, err = parseJournalFile(f, evidence...)
	progress.readFile = observed
	if err == nil && progress.pending == nil {
		progress.pending, err = c.cleanupInterruption(ctx)
		progress.cleanupOnly = progress.pending != nil
		progress.contentOK = err == nil && progress.contentOK
	}
	if err == nil && progress.pending != nil && progress.pending.Operation == "update" {
		var cleanup *Interruption
		cleanup, err = c.cleanupInterruption(ctx)
		if err == nil && cleanup != nil {
			err = errors.New("mismatched local cell journal operation")
		}
	}
	return progress, err
}

type journalUpdateEvidence struct {
	ctx         context.Context
	history     map[string]bool // ID to closed, including earlier operations
	lines       []string        // exact LF-terminated progress lines of the last update
	closureID   string          // operation that wrote the most recent update closing line
	closureLine string
	closureEnd  int64  // position immediately after that line's LF
	tail        string // bytes before trailing crash zero-fill
	padding     int64
	prefix      hash.Hash
	compat      bool // historical private record helpers only
}

const journalUpdateProgressLimit = 18

// parseJournalFile validates committed records and classifies repair eligibility
// from the same bytes. Incompatible content need not be a parse error.
func parseJournalFile(r io.Reader, evidence ...*journalUpdateEvidence) (journalProgress, error) {
	var progress journalProgress
	var detail *journalUpdateEvidence
	if len(evidence) != 0 {
		detail = evidence[0]
	}
	var matchedHeader bool
	var lastUpdateStep string
	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		if detail != nil && detail.ctx != nil && detail.ctx.Err() != nil {
			return progress, detail.ctx.Err()
		}
		line, readErr := reader.ReadSlice('\n')
		if len(line) == 0 && errors.Is(readErr, io.EOF) {
			break
		}
		tailBytes := int64(len(line))
		if errors.Is(readErr, bufio.ErrBufferFull) && line[len(line)-1] == 0 {
			// Keep the record-size bound, but consume arbitrary crash zero-fill
			// without retaining it. A newline or non-NUL after it is corruption.
			line = bytes.Clone(bytes.TrimRight(line, "\x00"))
			for errors.Is(readErr, bufio.ErrBufferFull) {
				if detail != nil && detail.ctx != nil && detail.ctx.Err() != nil {
					return progress, detail.ctx.Err()
				}
				var padding []byte
				padding, readErr = reader.ReadSlice('\n')
				tailBytes += int64(len(padding))
				if len(bytes.TrimRight(padding, "\x00")) != 0 {
					return progress, errors.New("invalid local cell journal; manual recovery required")
				}
			}
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return progress, errors.New("cannot read local cell journal; manual recovery required")
		}
		if errors.Is(readErr, io.EOF) {
			tail := bytes.TrimRight(line, "\x00")
			decoder := json.NewDecoder(bytes.NewReader(tail))
			decodeErr := decoder.Decode(new(any))
			if len(tail) != 0 && !errors.Is(decodeErr, io.ErrUnexpectedEOF) &&
				(decodeErr != nil || decoder.Decode(new(any)) != io.EOF) {
				return progress, errors.New("invalid local cell journal; manual recovery required")
			}
			matchedHeader = checkpointTailCompatible(progress.pending, tail)
			progress.tornTail = true
			if detail != nil {
				detail.tail = string(tail)
				detail.padding = tailBytes - int64(len(tail))
			}
			break
		}
		entry, id, updateWire := decodeJournalUpdate(line)
		compat := detail != nil && detail.compat
		if updateWire && compat {
			var legacy updateJournalEntry
			decoder := json.NewDecoder(bytes.NewReader(line))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&legacy) != nil || decoder.Decode(new(any)) != io.EOF {
				return progress, errors.New("invalid local cell journal; manual recovery required")
			}
			entry = journalEntry{Operation: legacy.Operation, Step: legacy.Step, State: legacy.State, At: legacy.At}
			id = legacy.UpdateID
			needsID := entry.Operation == "update" && entry.Step == "operation" && entry.State == "started"
			if needsID && !journalUpdateID(id) || !needsID && id != "" {
				return progress, errUpdatePartialState
			}
		} else if !updateWire {
			decoder := json.NewDecoder(bytes.NewReader(line))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&entry) != nil || decoder.Decode(new(any)) != io.EOF {
				return progress, errors.New("invalid local cell journal; manual recovery required")
			}
		}
		update := entry.Operation == "update"
		stage := -1
		stepAllowed := validJournalStep(entry.Operation, entry.Step)
		if update {
			stage = journalUpdateStage(entry.Step)
			stepAllowed = entry.Step == "operation" || entry.Step == "revert_stop" || stage >= 0
		}
		if (entry.State != "started" && entry.State != "done" && entry.State != "failed") || !stepAllowed || entry.At.IsZero() {
			return progress, errors.New("invalid local cell journal; manual recovery required")
		}
		opener := entry.Step == "operation" && entry.State == "started"
		if update && (progress.pending == nil && !opener || progress.pending != nil && progress.pending.Operation != "update") {
			return progress, errors.New("invalid local cell journal; manual recovery required")
		}
		if opener {
			if progress.pending != nil {
				return progress, errors.New("overlapping local cell journal operations")
			}
			progress.pending = &Interruption{Operation: entry.Operation, Step: entry.Step}
			progress.done = make(map[string]bool)
			lastUpdateStep = ""
			if detail != nil && update {
				if !compat {
					if detail.history == nil {
						detail.history = make(map[string]bool)
					}
					if _, opened := detail.history[id]; opened {
						return progress, errors.New("invalid local cell journal; manual recovery required")
					}
					detail.history[id] = false
					detail.lines = nil
				}
				progress.updateID, progress.updateState, progress.updateMaxState, progress.updateComplete = id, "", "", false
			}
		} else if progress.pending != nil {
			if entry.Operation != progress.pending.Operation {
				return progress, errors.New("mismatched local cell journal operation")
			}
			end := entry.Step == "operation" && entry.State == "done"
			if detail != nil && update && !compat && !end {
				number := len(detail.lines)
				if number >= journalUpdateProgressLimit {
					return progress, errors.New("too many local cell update progress lines")
				}
				if stage != number/2 || entry.State != [...]string{"started", "done"}[number%2] {
					return progress, errors.New("invalid local cell update progress pair")
				}
			}
			if update && stage >= 0 {
				prior := journalUpdateStage(lastUpdateStep)
				if stage != prior && stage != prior+1 &&
					(lastUpdateStep != "acknowledged" || entry.Step != "maintenance_requested") {
					if compat {
						return progress, errUpdatePartialState
					}
					return progress, errors.New("invalid local cell journal; manual recovery required")
				}
				lastUpdateStep = entry.Step
				if detail != nil {
					progress.updateState = updateState(entry.Step)
					if stage > journalUpdateStage(string(progress.updateMaxState)) {
						progress.updateMaxState = progress.updateState
					}
				}
			}
			if detail != nil && update {
				if end {
					if !compat {
						if len(detail.lines) == journalUpdateProgressLimit-1 {
							return progress, errors.New("invalid local cell update closing line")
						}
						detail.history[progress.updateID] = true
						detail.closureID, detail.closureLine = progress.updateID, string(line)
						detail.closureEnd = progress.durableBytes + int64(len(line))
					}
					progress.updateComplete = true
				} else if !compat {
					detail.lines = append(detail.lines, string(line))
				}
			}
			progress.pending.Step = entry.Step
			progress.done[entry.Step] = entry.State == "done"
			if end {
				progress.pending = nil
				progress.done = nil
			}
		} else {
			return progress, errors.New("unfenced local cell journal step")
		}
		progress.durableBytes += int64(len(line))
		if detail != nil && detail.prefix != nil {
			_, _ = detail.prefix.Write(line)
		}
	}
	progress.contentOK = (progress.pending == nil || checkpointLeftover(journalProgress{pending: progress.pending})) &&
		(!progress.tornTail || matchedHeader)
	return progress, nil
}

// decodeJournalUpdate inspects the original keys before decoding can hide a
// duplicate. Legacy lines keep the ordinary decoder and its historical grammar.
// A malformed update line returns a zero entry with updateWire set.
func decodeJournalUpdate(line []byte) (journalEntry, string, bool) {
	var empty journalEntry
	decoder := json.NewDecoder(bytes.NewReader(line))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return empty, "", false
	}
	fields := make(map[string]json.RawMessage, 5)
	var updateWire, duplicate bool
	for decoder.More() {
		keyValue, err := decoder.Token()
		key, isString := keyValue.(string)
		if err != nil || !isString {
			return empty, "", updateWire
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return empty, "", updateWire
		}
		if strings.EqualFold(key, "update_id") {
			updateWire = true
		}
		if strings.EqualFold(key, "operation") {
			var operation string
			if json.Unmarshal(value, &operation) == nil && operation == "update" {
				updateWire = true
			}
		}
		if _, seen := fields[key]; seen {
			duplicate = true
		}
		fields[key] = value
	}
	if !updateWire {
		return empty, "", false
	}
	closeBrace, err := decoder.Token()
	if err != nil || closeBrace != json.Delim('}') || duplicate || decoder.Decode(new(any)) != io.EOF {
		return empty, "", true
	}
	var entry journalEntry
	if json.Unmarshal(fields["operation"], &entry.Operation) != nil || entry.Operation != "update" ||
		json.Unmarshal(fields["step"], &entry.Step) != nil ||
		json.Unmarshal(fields["state"], &entry.State) != nil ||
		json.Unmarshal(fields["at"], &entry.At) != nil {
		return empty, "", true
	}
	var id string
	if entry.Step == "operation" && entry.State == "started" {
		if len(fields) != 5 || json.Unmarshal(fields["update_id"], &id) != nil || !journalUpdateID(id) {
			return empty, "", true
		}
	} else if len(fields) != 4 {
		return empty, "", true
	}
	return entry, id, true
}

func journalUpdateID(id string) bool {
	if len(id) < 1 || len(id) > 128 {
		return false
	}
	for _, ch := range id {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '-', ch == '_':
		default:
			return false
		}
	}
	return true
}

func journalUpdateStage(step string) int {
	for i, stage := range [...]string{
		"prepared", "maintenance_requested", "acknowledged", "quiesced", "recovery_verified",
		"migrating", "activated", "health_verified", "committed",
	} {
		if step == stage {
			return i
		}
	}
	return -1
}

// discardJournalTail requires the operation lock. Sync the truncation before
// any recovery append so a second crash cannot turn the tail into an interior
// record. Whole-cell Repair uses this path. RepairCheckpointJournal checks the
// writer header and truncates through the same handle it parsed.
// The opened handle must be the file readJournal measured: another file put at
// the name since (during a lease wait, say) is refused, never truncated.
// An optional result records a successful truncate even if the following sync fails.
func (c *Cell) discardJournalTail(ctx context.Context, progress journalProgress, truncated ...*bool) error {
	if !progress.tornTail {
		return nil
	}
	torn := errors.New("cannot open torn local cell journal")
	f, err := openRegularWriter(ctx, c.path("journal", "operations.jsonl"), os.O_WRONLY, 0, torn, torn)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !os.SameFile(progress.readFile, info) {
		return torn
	}
	if err := f.Truncate(progress.durableBytes); err != nil {
		return errors.New("cannot truncate torn local cell journal")
	}
	if len(truncated) != 0 {
		*truncated[0] = true
	}
	if err := syncFile(f); err != nil {
		return errors.New("cannot sync repaired local cell journal")
	}
	return nil
}

func (c *Cell) cleanupInterruption(ctx context.Context) (*Interruption, error) {
	m, err := readManifest(ctx, c.cfg.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if m.Cleanup != nil {
		return &Interruption{Operation: m.Cleanup.Operation, Step: m.Cleanup.Step}, nil
	}
	return nil, nil
}

func validJournalStep(operation, step string) bool {
	steps := map[string]map[string]bool{
		"install": {"manifest": true, "password": true, "initdb": true, "configure": true, "postgres": true, "database": true, "stop": true, "principal_credentials": true, "principals": true, "principal_migrations": true, "principal_grants": true, "principal_verified": true, "first_owner": true},
		"start":   {"ports": true, "postgres": true, "server": true, "server_ready": true, "account": true, "worker": true, "worker_ready": true, "principal_verified": true},
		"stop":    {"stop": true},
		"remove":  {"stop": true, "spool": true, "tmp": true, "logs": true, "purge": true, "runtime_cleanup": true},

		"reinstall": {"postgres": true, "verified": true, "stop": true, "readmitted": true},

		"checkpoint":        {"copy": true, "inventory": true, "witness": true},
		"checkpoint_delete": {"unseal": true, "remove": true},
	}
	allowed, ok := steps[operation]
	return ok && (step == "operation" || step == "revert_stop" || allowed[step])
}

var errInterrupted = errors.New("injected local cell interruption; repair required")

func (c *Cell) step(ctx context.Context, operation, step string, fn func() error) error {
	if err := c.journal(ctx, operation, step, "started"); err != nil {
		return err
	}
	if err := fn(); err != nil {
		var exit *readinessExitError
		if errors.As(err, &exit) {
			if journalErr := c.journalCause(ctx, operation, step, "failed", exit.Error()); journalErr != nil {
				return journalErr
			}
			return fmt.Errorf("local cell %s: %s failed: %w", operation, step, exit)
		}
		var cause fixedCause
		if errors.As(err, &cause) {
			if journalErr := c.journalCause(ctx, operation, step, "failed", cause.Error()); journalErr != nil {
				return journalErr
			}
			// Only the fixed cause crosses this boundary, never its wrappers.
			return fmt.Errorf("local cell %s: %s failed: %w", operation, step, cause)
		}
		_ = c.journal(ctx, operation, step, "failed")
		var readiness *readinessError
		if errors.As(err, &readiness) {
			// Unwrap only our fixed-message failure. A wrapper around it may
			// contain command output, paths, or other private values.
			return fmt.Errorf("local cell %s: %s failed: %w", operation, step, readiness)
		}
		if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
			// A wait that ctx ended crosses as the value-free cut only.
			return fmt.Errorf("local cell %s: %s failed: %w", operation, step, cut)
		}
		return fmt.Errorf("local cell %s: %s failed", operation, step)
	}
	if c.cfg.Failpoint != nil && c.cfg.Failpoint(operation, step) != nil {
		return errInterrupted
	}
	return c.journal(ctx, operation, step, "done")
}

type updateJournalEntry struct {
	Operation string    `json:"operation"`
	Step      string    `json:"step"`
	State     string    `json:"state"`
	At        time.Time `json:"at"`
	Cause     string    `json:"cause,omitempty"`
	UpdateID  string    `json:"update_id,omitempty"`
}

// readUpdateJournal preserves the view used by the older dark record helpers.
func (c *Cell) readUpdateJournal() (journalProgress, error) {
	return c.readJournal(context.Background(), &journalUpdateEvidence{compat: true})
}

func validUpdateJournalStep(operation, step string) bool {
	if operation == "update" {
		return step == "operation" || step == "revert_stop" || updateState(step).valid()
	}
	return validJournalStep(operation, step)
}
