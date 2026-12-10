package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"wefthq.dev/weft/internal/storepaths"

	"wefthq.dev/weft/core/jsonstrict"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"
)

var collectorOrdinaryGrace = time.Second
var collectorOrdinaryBudget = 60 * time.Second
var collectorOrdinarySync = func(s *logsink.Sink) error { return s.SyncCaptured() }
var collectorCrashBudget = 60 * time.Second
var collectorPostExitBudget = 60 * time.Second
var collectorReleaseGrace = 5 * time.Second
var collectorBeforeRead func(int) int
var collectorReadObserved func(int)
var collectorDiskWriteObserved func(string, []byte)
var collectorReceiptSync = func(f *os.File) error { return f.Sync() }
var collectorCrashSync = func(f *os.File) error { return f.Sync() }
var collectorOrdinaryEnded func()
var collectorLossObserved func(string)
var collectorManagedFailed func()

type captureEvent struct {
	id    uint64
	data  []byte
	frame *logsink.CaptureFrame
	end   bool
	err   error
}
type captureSourceState struct {
	label     string
	mode      redaction.Mode
	pending   []byte
	sanitizer *redaction.Stream
}
type captureReceipt struct {
	Format         int    `json:"format"`
	Crash          string `json:"crash"`
	Reason         string `json:"reason"`
	CaptureFailure string `json:"capture_failure,omitempty"`
}

// Only fixed templates enter this writer. Never store an underlying error.
func writeCaptureReceipt(path string, r captureReceipt, observer ...func(string, []byte)) error {
	checked, err := storepaths.RefuseProtectedDestination(path+logsink.CaptureReceiptSuffix, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	temporary, err := storepaths.RefuseProtectedDestination(path+logsink.CaptureReceiptSuffix+".tmp", nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = temporary.Close() }()

	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := path + logsink.CaptureReceiptSuffix + ".tmp"
	flags := os.O_RDWR
	if temporary.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := temporary.Root.OpenFile(temporary.Name, flags, 0600)
	if err != nil {
		return err
	}
	if err = temporary.VerifyFile(f); err == nil {
		err = f.Truncate(0)
	}
	if err != nil {
		_ = f.Close()
		return err
	}
	if len(observer) > 0 && observer[0] != nil {
		observer[0](tmp, data)
	}
	_, werr := f.Write(data)
	serr := collectorReceiptSync(f)
	cerr := f.Close()
	if err = errors.Join(werr, serr, cerr); err != nil {
		return err
	}
	if err = checked.VerifyPath(); err != nil {
		return err
	}
	if checked.Fresh() {
		err = checked.Root.Link(filepath.Base(tmp), checked.Name)
		if err == nil {
			err = temporary.Root.Remove(temporary.Name)
		}
	} else {
		err = checked.Root.Rename(filepath.Base(tmp), checked.Name)
	}
	if err != nil {
		return err
	}
	dir, err := checked.Root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

// captureFatalState never owns disk or managed-frame locks. Loss releases both
// fatal readers before attempting receipt I/O, even if persistence is stalled.
type captureFatalState struct {
	mu              sync.Mutex
	observed        bool
	departed        bool
	liveDeadline    time.Time
	departedAt      time.Time
	postDeadline    time.Time
	outcome         atomic.Int32 // 0 pending, 1 lost, 2 complete
	lost            chan struct{}
	timer, backstop *time.Timer
	persistenceFuse *time.Timer
	done            <-chan struct{}
	path            string
	observe         func(string, []byte)
	fatalFiles      []*os.File
	receiptMu       sync.Mutex
	refine          sync.WaitGroup
	reason          string
}

func (s *captureFatalState) lose(reason string, closeReaders bool) {
	s.mu.Lock()
	if reason == "fatal_write_deadline" && s.departed && s.departedAt.Before(s.liveDeadline) {
		s.mu.Unlock()
		return
	}
	if !s.outcome.CompareAndSwap(0, 1) {
		s.mu.Unlock()
		return
	}
	s.reason = reason
	s.refine.Add(1)
	close(s.lost)
	s.mu.Unlock()
	if closeReaders {
		for _, f := range s.fatalFiles {
			_ = f.Close()
		}
	}
	if collectorLossObserved != nil {
		collectorLossObserved(reason)
	}
	go func() {
		defer s.refine.Done()
		s.receiptMu.Lock()
		defer s.receiptMu.Unlock()
		_ = writeCaptureReceipt(s.path, captureReceipt{Format: 2, Crash: "lost", Reason: reason}, s.observe)
	}()
}
func (s *captureFatalState) cue() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.observed || s.departed {
		return
	}
	s.observed = true
	s.liveDeadline = time.Now().Add(collectorCrashBudget)
	s.timer = time.AfterFunc(collectorCrashBudget, func() { s.lose("fatal_write_deadline", false) })
	s.backstop = time.AfterFunc(collectorCrashBudget+collectorReleaseGrace, func() {
		if s.outcome.Load() == 1 {
			for _, f := range s.fatalFiles {
				_ = f.Close()
			}
		}
	})
}
func (s *captureFatalState) departure() {
	s.mu.Lock()
	if s.departed {
		s.mu.Unlock()
		return
	}
	s.departed = true
	s.departedAt = time.Now()
	s.persistenceFuse = time.AfterFunc(collectorPostExitBudget+collectorReleaseGrace, func() {
		select {
		case <-s.done:
			return
		default:
		}
		s.lose("crash_deadline", true)
		exitCLIProcess(2, true)
	})
	s.postDeadline = s.departedAt.Add(collectorPostExitBudget)
	overdue := s.observed && !s.departedAt.Before(s.liveDeadline)
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.outcome.Load() != 1 && s.backstop != nil {
		s.backstop.Stop()
	}
	if s.outcome.Load() == 0 && !overdue {
		s.timer = time.AfterFunc(collectorPostExitBudget, func() { s.lose("crash_deadline", true) })
	}
	s.mu.Unlock()
	if overdue {
		s.lose("fatal_write_deadline", false)
	}
}

// Completion and expiry share temporal precedence even if a timer callback is
// scheduled late. Worker departure cannot renew an already-expired live budget.
func (s *captureFatalState) complete() bool {
	s.mu.Lock()
	if s.outcome.Load() != 0 {
		s.mu.Unlock()
		return false
	}
	reason := ""
	if s.departed {
		if s.observed && !s.departedAt.Before(s.liveDeadline) {
			reason = "fatal_write_deadline"
		} else if !time.Now().Before(s.postDeadline) {
			reason = "crash_deadline"
		}
	} else if s.observed && !time.Now().Before(s.liveDeadline) {
		reason = "fatal_write_deadline"
	}
	if reason != "" {
		s.mu.Unlock()
		s.lose(reason, true)
		return false
	}
	ok := s.outcome.CompareAndSwap(0, 2)
	s.mu.Unlock()
	return ok
}
func (s *captureFatalState) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.backstop != nil {
		s.backstop.Stop()
	}
	if s.persistenceFuse != nil {
		s.persistenceFuse.Stop()
	}
}

// Worst-case charge includes one record node for every retained input byte,
// expanded safe output, matcher scratch, both dictionary epochs, and final guards.
func captureStateFits(values []string, sources int) bool {
	longest, total := 0, 0
	var fragmentBytes int64
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		total += len(v)
		fragmentBytes += redaction.SharedFragmentBytes(len(v))
		longest = max(longest, len(v))
	}
	perSource := int64(longest+65536)*80 + int64(longest+32768)*8 + (640 << 10)
	final := int64(longest)*128 + (1 << 20)
	return int64(total)*48+2*fragmentBytes+int64(sources)*perSource+final+(2<<20) <= 64<<20
}

func decodeCaptureFrame(data []byte) (logsink.CaptureFrame, error) {
	var frame logsink.CaptureFrame
	if err := jsonstrict.Decode(data, &frame, jsonstrict.WithMaxBytes(logsink.CaptureFrameLimit)); err != nil {
		return frame, errors.New("managed frame invalid")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return frame, errors.New("managed frame invalid")
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return frame, errors.New("managed frame invalid")
		}
	}
	return frame, nil
}

func runWorkerLogCollector(path string, options logsink.Options) error {
	if options.ObserveWrite == nil {
		options.ObserveWrite = collectorDiskWriteObserved
	}
	files := map[int]*os.File{}
	for _, fd := range []int{3, 4, 5, 6, 7, 8, 9, 10, 11} {
		f, err := consumeCaptureFile(fd, fd == 5 || fd == 10)
		if err != nil {
			for _, old := range files {
				_ = old.Close()
			}
			return err
		}
		files[fd] = f
	}
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	inventory := &redaction.Inventory{}
	if err := inventory.Admit(redaction.EnvValues(os.Environ())...); err != nil {
		return err
	}
	if !captureStateFits(inventory.Values(), 4) {
		return &redaction.UnsafeSecretError{Reason: "inventory_limit"}
	}
	options.CaptureInventory = inventory
	sink, err := logsink.Open(path, options)
	if err != nil {
		return err
	}
	defer func() { _ = sink.Close() }()
	if sink.CaptureRecordLimit() < 64 {
		return errors.New("capture file cap too small")
	}
	if err = writeCaptureReceipt(path, captureReceipt{Format: 2, Crash: "lost", Reason: "no_complete_crash_receipt"}, options.ObserveWrite); err != nil {
		return err
	}
	fatal := &captureFatalState{lost: make(chan struct{}), path: path, observe: options.ObserveWrite, fatalFiles: []*os.File{files[6], files[9]}}
	defer fatal.stop()
	events := make(chan captureEvent, 16)
	done := make(chan struct{})
	fatal.done = done
	defer close(done)
	ackQueue := make(chan logsink.CaptureAck, 16)
	go func() {
		w := logsink.NewCaptureFrameWriter(files[10])
		for {
			select {
			case a := <-ackQueue:
				if w.WriteFrame(a) != nil {
					return
				}
			case <-done:
				return
			}
		}
	}()
	send := func(e captureEvent, fatalChannel bool) bool {
		if fatalChannel {
			select {
			case <-fatal.lost:
				return true
			default:
			}
		}
		select {
		case events <- e:
			return true
		case <-done:
			return false
		case <-fatal.lost:
			if fatalChannel {
				return true
			}
			select {
			case events <- e:
				return true
			case <-done:
				return false
			}
		}
	}
	raw := func(fd int, id uint64) {
		f := files[fd]
		buf := make([]byte, 32<<10)
		var cueTail string
		for {
			readBuf := buf
			if fatal.outcome.Load() != 1 && collectorBeforeRead != nil {
				if limit := collectorBeforeRead(fd); limit > 0 && limit < len(buf) {
					readBuf = buf[:limit]
				}
			}
			n, err := f.Read(readBuf)
			if n > 0 && collectorReadObserved != nil {
				collectorReadObserved(fd)
			}
			if n > 0 {
				if fd == 9 {
					fatal.cue()
				}
				if fd == 6 {
					text := cueTail + string(buf[:n])
					for _, cue := range []string{"SIGQUIT:", "SIGABRT:", "fatal error:", "panic:"} {
						if strings.Contains(text, cue) {
							fatal.cue()
						}
					}
					if len(text) > 32 {
						text = text[len(text)-32:]
					}
					cueTail = text
				}
				if !send(captureEvent{id: id, data: bytes.Clone(buf[:n])}, fd == 6 || fd == 9) {
					return
				}
			}
			if err != nil {
				send(captureEvent{id: id, end: true, err: err}, false)
				return
			}
		}
	}
	sources := map[uint64]*captureSourceState{}
	add := func(id uint64, label string, mode redaction.Mode) {
		sources[id] = &captureSourceState{
			label: label, mode: mode,
			sanitizer: redaction.NewStreamWithOptions(inventory.Matcher(), redaction.StreamOptions{Mode: mode, Patterns: true}),
		}
	}
	startSharedFD := func(fd int, id uint64, label string) {
		add(id, label, redaction.SharedFragments)
		go raw(fd, id)
	}
	startSharedFD(3, 1, "stdout")
	startSharedFD(6, 2, "stderr")
	// Fd 7 is private to the serialized structured writer.
	add(3, "slog", redaction.Exact)
	go raw(7, 3)
	startSharedFD(9, 4, "crash")
	go func() {
		reader := wire.NewReader(files[8], wire.WithBuffer(logsink.CaptureFrameLimit))
		for {
			data, err := reader.ReadFrame()
			if err != nil {
				send(captureEvent{id: 5, end: true, err: err}, false)
				return
			}
			frame, decodeErr := decodeCaptureFrame(data)
			if decodeErr != nil {
				send(captureEvent{id: 5, end: true, err: errors.New("managed frame invalid")}, false)
				return
			}
			if !send(captureEvent{frame: &frame}, false) {
				return
			}
		}
	}()
	ordinaryEnd := make(chan struct{}, 1)
	var cutoff sync.Once
	var stopping atomic.Bool
	var ordinaryExpired atomic.Bool
	cutoffOrdinary := func() {
		cutoff.Do(func() {
			hasCrash := func() bool { fatal.mu.Lock(); defer fatal.mu.Unlock(); return fatal.observed }
			time.AfterFunc(collectorOrdinaryBudget, func() {
				select {
				case <-done:
					return
				default:
				}
				if !hasCrash() {
					ordinaryExpired.Store(true)
					fatal.lose("ordinary_deadline", false)
				}
			})
			time.AfterFunc(collectorOrdinaryBudget+collectorReleaseGrace, func() {
				select {
				case <-done:
					return
				default:
				}
				if !hasCrash() {
					exitCLIProcess(2, true)
				}
			})
			stopping.Store(true)
			time.AfterFunc(collectorOrdinaryGrace, func() {
				_ = files[3].Close()
				_ = files[7].Close()
				_ = files[8].Close()
				fatal.mu.Lock()
				active := fatal.observed
				fatal.mu.Unlock()
				if !active || fatal.outcome.Load() == 1 {
					_ = files[6].Close()
				}
				select {
				case ordinaryEnd <- struct{}{}:
					if collectorOrdinaryEnded != nil {
						collectorOrdinaryEnded()
					}
				default:
				}
			})
		})
	}
	go func() { var b [1]byte; _, _ = files[4].Read(b[:]); fatal.departure(); cutoffOrdinary() }()
	var clean atomic.Bool
	go func() {
		var b [1]byte
		if n, _ := files[11].Read(b[:]); n == 1 && b[0] == 'S' {
			clean.Store(true)
			cutoffOrdinary()
			select {
			case ackQueue <- logsink.CaptureAck{Status: "SHUTDOWN_ACCEPTED"}:
			default:
			}
		}
	}()
	if _, err = io.WriteString(files[5], "READY 2\n"); err != nil {
		return err
	}
	_ = files[5].Close()
	final := redaction.NewStream(inventory.Matcher())
	crashFinal := redaction.NewStream(inventory.Matcher())
	var crash *os.File
	var failure error
	var diskFailure func(error)
	var diskFailed bool
	var captureFailure string
	failedManaged := false
	var crashBytes int64
	// Render only complete lines or bounded continuations, never read chunks.
	emit := func(id uint64, payload []byte) error {
		if diskFailed {
			return nil
		}
		source := sources[id]
		payload = bytes.TrimSuffix(payload, []byte{'\n'})
		line := "[" + source.label + "] | " + string(payload) + " |\n"
		render := final
		if id == 4 {
			render = crashFinal
		}
		for _, safe := range render.Push(line) {
			if id == 4 {
				if fatal.outcome.Load() == 1 {
					continue
				}
				if crash == nil {
					var e error
					crash, e = logsink.OpenCaptureFile(logsink.CrashPath(path), "crash", inventory, options.ObserveOpen, options.ObserveWrite, options.MaxBackups) // #nosec G703 -- Fixed sibling of the validated capture path, never supplied by log payload.
					if e != nil {
						return e
					}
				}
				if options.ObserveWrite != nil {
					options.ObserveWrite(logsink.CrashPath(path), []byte(safe))
				}
				if _, e := io.WriteString(crash, safe); e != nil {
					return e
				}
			} else {
				if e := sink.WriteCaptured([]byte(safe)); e != nil {
					return e
				}
			}
		}
		return nil
	}
	flushSource := func(id uint64, finish bool) error {
		source := sources[id]
		if source == nil {
			return nil
		}
		limit := min(sink.CaptureRecordLimit()-40, 16<<10)
		for len(source.pending) > 0 {
			newline := bytes.IndexByte(source.pending, '\n')
			cut := 0
			if newline >= 0 && newline < limit {
				cut = newline + 1
			} else if len(source.pending) >= limit+len(redaction.Marker) || finish {
				cut = min(limit, len(source.pending))
				if start := bytes.LastIndexByte(source.pending[:cut], '['); start >= 0 && bytes.HasPrefix(source.pending[start:], []byte(redaction.Marker)) && start+len(redaction.Marker) > cut {
					cut = start
				}
			}
			if cut == 0 {
				return nil
			}
			if e := emit(id, source.pending[:cut]); e != nil {
				return e
			}
			source.pending = source.pending[cut:]
		}
		source.pending = nil
		return nil
	}
	output := func(id uint64, records []string) error {
		source := sources[id]
		if source == nil || diskFailed {
			return nil
		}
		limit := min(sink.CaptureRecordLimit()-40, 16<<10)
		if e := flushSource(id, false); e != nil {
			return e
		}
		for _, text := range records {
			for len(text) > 0 {
				n := min(len(text), limit+len(redaction.Marker)-len(source.pending))
				source.pending = append(source.pending, text[:n]...)
				text = text[n:]
				if e := flushSource(id, false); e != nil {
					return e
				}
			}
		}
		return nil
	}

	finish := func(id uint64) {
		if diskFailed {
			delete(sources, id)
			return
		}
		if source := sources[id]; source != nil {
			if e := output(id, source.sanitizer.Finish()); e != nil {
				diskFailure(e)
			}
			if e := flushSource(id, true); e != nil {
				diskFailure(e)
			}
			delete(sources, id)
		}
	}
	ended := map[uint64]bool{}
	var sequence uint64
	var lastID uint64
	managedFailure := func() {
		if failedManaged {
			return
		}
		failedManaged = true
		if collectorManagedFailed != nil {
			collectorManagedFailed()
		}
		if captureFailure == "" {
			captureFailure = "managed_frame_invalid"
		}
		_ = files[8].Close()
		for id := range sources {
			if id >= 100 {
				finish(id)
			}
		}
		select {
		case ackQueue <- logsink.CaptureAck{Status: "CAPTURE_FAILED"}:
		default:
		}
	}
	diskFailure = func(e error) {
		if e == nil || diskFailed {
			return
		}
		diskFailed = true
		failure = e
		captureFailure = "io_failure"
		fatal.lose("io_failure", false)
		managedFailure()
	}
	for len(ended) < 5 {
		select {
		case <-ordinaryEnd:
			// Raw readers publish EOF after the acceptance fence closes their handles.
		case event := <-events:
			if frame := event.frame; frame != nil {
				if failedManaged {
					continue
				}
				sequence++
				valid := frame.Version == 2 && frame.Sequence != 0 && frame.Sequence == sequence && frame.ID <= ^uint64(0)-100 && len(frame.Data) <= logsink.CapturePayloadLimit
				id := 100 + frame.ID
				if !valid {
					managedFailure()
					continue
				}
				switch frame.Op {
				case "FAIL":
					if frame.ID == 0 && frame.Source == "" && frame.Shared == nil && len(frame.Data) == 0 && len(frame.Secrets) == 0 {
						captureFailure = "capture_capacity"
					}
					managedFailure()
				case "OPEN":
					if len(frame.Data) != 0 || len(frame.Secrets) != 0 {
						managedFailure()
						continue
					}
					if stopping.Load() {
						ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "REFUSED_CLOSED"}
						continue
					}
					if !captureStateFits(inventory.Values(), len(sources)+1) {
						ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "REFUSED_CAPACITY"}
						continue
					}
					if frame.ID <= lastID || sources[id] != nil || !logsink.CaptureSource(frame.Source) || len(sources) >= logsink.CaptureStreamLimit {
						managedFailure()
						continue
					}
					lastID = frame.ID
					mode := redaction.SharedFragments
					if frame.Shared != nil && !*frame.Shared {
						mode = redaction.Exact
					}
					add(id, frame.Source, mode)
					ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "OK"}
				case "DATA":
					if frame.Source != "" || frame.Shared != nil || len(frame.Secrets) != 0 {
						managedFailure()
						continue
					}
					if sources[id] == nil || len(frame.Data) == 0 {
						managedFailure()
						continue
					}
					if e := output(id, sources[id].sanitizer.Push(string(frame.Data))); e != nil {
						diskFailure(e)
					}
				case "CLOSE":
					if len(frame.Data) != 0 || frame.Source != "" || frame.Shared != nil || len(frame.Secrets) != 0 {
						managedFailure()
						continue
					}
					if sources[id] == nil {
						managedFailure()
						continue
					}
					finish(id)
				case "ADD_SECRET":
					if frame.ID != 0 || frame.Source != "" || frame.Shared != nil || len(frame.Data) != 0 {
						managedFailure()
						continue
					}
					if stopping.Load() {
						ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "REFUSED_CLOSED"}
						continue
					}
					var values []string
					total := 0
					for _, value := range frame.Secrets {
						values = append(values, string(value))
						total += len(value)
					}
					if len(values) == 0 || total > logsink.CapturePayloadLimit {
						managedFailure()
						continue
					}
					candidate := append(inventory.Values(), values...)
					if !captureStateFits(candidate, len(sources)) {
						ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "REFUSED_ADMISSION", Reason: "inventory_limit"}
						continue
					}
					if admissionErr := inventory.Admit(values...); admissionErr != nil {
						var unsafe *redaction.UnsafeSecretError
						if errors.As(admissionErr, &unsafe) {
							ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "REFUSED_ADMISSION", Reason: unsafe.Reason}
						} else {
							managedFailure()
						}
						continue
					}

					for _, source := range sources {
						source.sanitizer.UpdateMatcher(inventory.Matcher())
					}
					final.UpdateMatcher(inventory.Matcher())
					crashFinal.UpdateMatcher(inventory.Matcher())
					for id, source := range sources {
						if source.mode == redaction.SharedFragments && len(source.pending) > 0 {
							pending := redaction.NewStreamWithOptions(inventory.Matcher(), redaction.StreamOptions{Mode: redaction.SharedFragments})
							parts := append(pending.Push(string(source.pending)), pending.Finish()...)
							source.pending = []byte(strings.Join(parts, ""))
							if e := flushSource(id, false); e != nil {
								diskFailure(e)
							}
						}
					}
					if !failedManaged {
						ackQueue <- logsink.CaptureAck{Sequence: frame.Sequence, Status: "OK"}
					}
				default:
					managedFailure()
				}
				continue
			}
			if event.end {
				if ended[event.id] {
					continue
				}
				ended[event.id] = true
				if event.id == 5 {
					if event.err != io.EOF && (!stopping.Load() || !errors.Is(event.err, os.ErrClosed)) {
						managedFailure()
					}
					for id := range sources {
						if id >= 100 {
							finish(id)
						}
					}
				} else {
					finish(event.id)
				}
				continue
			}
			if diskFailed {
				continue
			}
			if source := sources[event.id]; source != nil {
				if event.id == 4 {
					crashBytes += int64(len(event.data))
				}
				if (event.id == 2 || event.id == 4) && fatal.outcome.Load() == 1 {
					continue
				}
				if e := output(event.id, source.sanitizer.Push(string(event.data))); e != nil {
					diskFailure(e)
					fatal.lose("io_failure", false)
				}
			}
		}
	}
	for _, safe := range final.Finish() {
		if !diskFailed {
			diskFailure(sink.WriteCaptured([]byte(safe)))
		}
	}
	for _, safe := range crashFinal.Finish() {
		if crash != nil && fatal.outcome.Load() != 1 {
			if options.ObserveWrite != nil {
				options.ObserveWrite(logsink.CrashPath(path), []byte(safe))
			}
			_, e := io.WriteString(crash, safe)
			diskFailure(e)
		}
	}
	if crash != nil {
		diskFailure(errors.Join(collectorCrashSync(crash), crash.Close()))
	}
	diskFailure(collectorOrdinarySync(sink))
	diskFailure(sink.Close())
	receipt := captureReceipt{Format: 2, Crash: "lost", Reason: "no_complete_crash_receipt"}
	if ordinaryExpired.Load() {
		fatal.lose("ordinary_deadline", false)
	}
	if failure == nil && !ordinaryExpired.Load() && fatal.complete() {
		if crashBytes > 0 {
			receipt.Crash = "complete"
			receipt.Reason = "eof_synced"
		} else if clean.Load() {
			receipt.Crash = "none"
			receipt.Reason = "clean_close"
		}
	}
	if failedManaged {
		receipt.CaptureFailure = captureFailure
	}
	// The expiry flag can precede its callback's CAS. Make the outcome
	// terminal here too, before joining asynchronous receipt refinements.
	if fatal.outcome.Load() == 0 {
		fatal.lose("ordinary_deadline", false)
	}
	if fatal.outcome.Load() == 1 {
		fatal.mu.Lock()
		receipt.Reason = fatal.reason
		fatal.mu.Unlock()
	}
	// Outcome is terminal before this join. A late refinement must never
	// overwrite the final independent managed-failure latch.
	fatal.refine.Wait()
	fatal.receiptMu.Lock()
	receiptErr := writeCaptureReceipt(path, receipt, options.ObserveWrite)
	fatal.receiptMu.Unlock()
	if failedManaged {
		failure = errors.Join(failure, errors.New("managed frame invalid"))
	}
	select {
	case ackQueue <- logsink.CaptureAck{Status: "SHUTDOWN_DONE"}:
	default:
	}
	if ordinaryExpired.Load() || fatal.outcome.Load() == 1 {
		failure = errors.Join(failure, errors.New("capture completion unconfirmed"))
	}
	return errors.Join(failure, receiptErr)
}
