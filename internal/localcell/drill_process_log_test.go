package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

type drillStreamFixture struct {
	t                         *testing.T
	reader, writer, null, log *os.File
	path                      string
	ctx                       context.Context
}

func drillStreamFiles(t *testing.T, readOnly bool) drillStreamFixture {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	f := drillStreamFixture{t: t, ctx: ctx, path: filepath.Join(dir, "log")}
	var err error
	f.reader, f.writer, err = os.Pipe()
	if err != nil {
		t.Fatal("setup_pipe")
	}
	t.Cleanup(func() { _ = f.writer.Close(); _ = f.reader.Close() })
	if os.WriteFile(filepath.Join(dir, "input"), nil, 0600) != nil || os.WriteFile(f.path, nil, 0600) != nil {
		t.Fatal("setup_files")
	}
	f.null, err = os.Open(filepath.Join(dir, "input"))
	if err != nil {
		t.Fatal("setup_input")
	}
	t.Cleanup(func() { _ = f.null.Close() })
	if readOnly {
		f.log, err = os.Open(f.path)
	} else {
		f.log, err = os.OpenFile(f.path, os.O_WRONLY, 0)
	}
	if err != nil {
		t.Fatal("setup_sink")
	}
	t.Cleanup(func() { _ = f.log.Close() })
	return f
}

func (f drillStreamFixture) start() *drillProcessStreams {
	f.t.Helper()
	s := newDrillProcessStreams(f.reader, f.writer, f.null, f.log)
	if s == nil {
		f.t.Fatal("setup_owner")
	}
	return s
}

func (f drillStreamFixture) send(data []byte, label string) {
	f.t.Helper()
	count := make(chan int, 1)
	go func() {
		total := 0
		for total < len(data) {
			n, err := f.writer.Write(data[total:min(total+8191, len(data))])
			total += n
			if err != nil {
				break
			}
		}
		count <- total
	}()
	select {
	case n := <-count:
		if n != len(data) {
			f.t.Fatalf("%s %d %d", label, n, len(data))
		}
	case <-f.ctx.Done():
		_ = f.writer.Close()
		<-count
		f.t.Fatal(label)
	}
}

func (f drillStreamFixture) marker(marker []byte) {
	f.t.Helper()
	f.send(marker, "marker_send")
	for {
		data, err := os.ReadFile(f.path)
		if err == nil && bytes.Equal(data, marker) {
			return
		}
		if f.ctx.Err() != nil {
			f.t.Fatal("marker_visible")
		}
		runtime.Gosched()
	}
}

func (f drillStreamFixture) wait(s *drillProcessStreams, label string) drillProcessDrainResult {
	f.t.Helper()
	result, err := s.waitDrain(f.ctx)
	if err != nil {
		f.t.Fatal(label)
	}
	return result
}

func drillStreamClosed(t *testing.T, handle *os.File, label string) {
	t.Helper()
	if !errors.Is(handle.Close(), os.ErrClosed) {
		t.Fatal(label)
	}
}

func TestDrillProcessStreams(t *testing.T) {
	t.Run("bad_tuple", func(t *testing.T) {
		for i := range 4 {
			for j := i; j < 4; j++ {
				t.Run(strconv.Itoa(i)+strconv.Itoa(j), func(t *testing.T) {
					f := drillStreamFiles(t, false)
					handles := [4]*os.File{f.reader, f.writer, f.null, f.log}
					if i == j {
						handles[i] = nil
					} else {
						handles[j] = handles[i]
					}
					if s := newDrillProcessStreams(handles[0], handles[1], handles[2], handles[3]); s != nil {
						t.Fatal("tuple_refused")
					}
					f.send([]byte{7}, "tuple_writer")
					if f.writer.Close() != nil {
						t.Fatal("tuple_writer_close")
					}
					var b [1]byte
					if n, err := f.reader.Read(b[:]); n != 1 || err != nil || b[0] != 7 {
						t.Fatal("tuple_reader")
					}
					if _, err := f.null.Stat(); err != nil {
						t.Fatal("tuple_input")
					}
					if _, err := f.log.Write(b[:]); err != nil {
						t.Fatal("tuple_sink")
					}
				})
			}
		}
	})

	for _, row := range []struct {
		name    string
		lengths []int
	}{
		{"drain_below_cap", []int{0, 1, drillProcessLogCap - 1}},
		{"drain_at_cap", []int{65536}},
		{"drain_over_cap", []int{drillProcessLogCap + 1, 2 << 20}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, size := range row.lengths {
				t.Run(strconv.Itoa(size), func(t *testing.T) {
					f := drillStreamFiles(t, false)
					s := f.start()
					input := make([]byte, size)
					for i := range input {
						input[i] = byte(i % 251)
					}
					if size == drillProcessLogCap+1 {
						f.marker(input[:size-2])
						f.send(input[size-2:], "tail_consumed")
					} else {
						f.send(input, "tail_consumed")
					}
					s.closeParentEnds()
					result := f.wait(s, "prefix_completed")
					got, err := os.ReadFile(f.path)
					if err != nil || !bytes.Equal(got, input[:min(size, 65536)]) {
						t.Fatalf("exact_prefix %d %d", len(got), min(size, 65536))
					}
					if result != (drillProcessDrainResult{eof: true}) {
						t.Fatal("prefix_status")
					}
				})
			}
		})
	}

	t.Run("sink_failure", func(t *testing.T) {
		f := drillStreamFiles(t, true)
		s := f.start()
		f.send(make([]byte, 2<<20), "sink_tail_consumed")
		s.closeParentEnds()
		result := f.wait(s, "sink_completed")
		data, err := os.ReadFile(f.path)
		if err != nil || len(data) != 0 {
			t.Fatal("sink_empty")
		}
		drillStreamClosed(t, f.null, "sink_input_closed")
		drillStreamClosed(t, f.writer, "sink_writer_closed")
		drillStreamClosed(t, f.reader, "sink_reader_closed")
		drillStreamClosed(t, f.log, "sink_log_closed")
		if result != (drillProcessDrainResult{eof: true, writeFailed: true}) {
			t.Fatal("sink_failure_status")
		}
	})

	t.Run("parent_ends", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		s := f.start()
		f.marker([]byte("seen"))
		if s.closeParentEnds() {
			t.Fatal("parent_first")
		}
		drillStreamClosed(t, f.null, "parent_input_closed")
		drillStreamClosed(t, f.writer, "parent_writer_closed")
		if s.closeParentEnds() {
			t.Fatal("parent_once")
		}
		if !f.wait(s, "parent_eof").eof {
			t.Fatal("parent_eof_status")
		}
	})

	t.Run("parent_close_failure", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		s := f.start()
		if f.null.Close() != nil {
			t.Fatal("parent_fixture_close")
		}
		first, repeated := s.closeParentEnds(), s.closeParentEnds()
		if !first || !repeated {
			t.Fatal("parent_failure_status")
		}
		drillStreamClosed(t, f.writer, "parent_failure_writer_closed")
		f.wait(s, "parent_failure_completed")
	})

	t.Run("drain_eof_closes", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		s := f.start()
		s.closeParentEnds()
		result := f.wait(s, "eof_completed")
		drillStreamClosed(t, f.reader, "eof_reader_closed")
		drillStreamClosed(t, f.log, "eof_log_closed")
		s.cut()
		if result != (drillProcessDrainResult{eof: true}) || f.wait(s, "late_cut_completed") != result {
			t.Fatal("late_cut_stable")
		}
	})

	t.Run("completion_order", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := drillStreamFiles(t, false)
			s := f.start()
			s.readerGate <- struct{}{}
			func() {
				defer func() { <-s.readerGate }()
				s.closeParentEnds()
				synctest.Wait()
				select {
				case <-s.done:
					t.Fatal("completion_before_closure")
				default:
				}
			}()
			synctest.Wait()
			select {
			case <-s.done:
				drillStreamClosed(t, f.log, "completion_log_closed")
			default:
				t.Fatal("one_publication")
			}
		})
	})

	t.Run("drain_cut", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		s := f.start()
		f.marker([]byte("seen"))
		s.cut()
		result := f.wait(s, "cut_completed_while_writer_open")
		drillStreamClosed(t, f.reader, "cut_reader_closed")
		drillStreamClosed(t, f.log, "cut_log_closed")
		if result != (drillProcessDrainResult{cutoff: true}) {
			t.Fatal("cut_status")
		}
		if s.closeParentEnds() {
			t.Fatal("cut_parent_still_open")
		}
	})

	t.Run("fault_then_cut", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		s := f.start()
		f.marker([]byte("seen"))
		if f.log.Close() != nil {
			t.Fatal("fault_fixture_close")
		}
		f.send(make([]byte, 2<<20), "fault_tail_consumed")
		s.cut()
		result := f.wait(s, "fault_cut_completed")
		s.closeParentEnds()
		data, err := os.ReadFile(f.path)
		if err != nil || !bytes.Equal(data, []byte("seen")) {
			t.Fatal("fault_prefix")
		}
		if !result.cutoff || result.eof || !result.writeFailed || result.readFailed {
			t.Fatal("fault_cut_status")
		}
		if !result.logCloseFailed || result.readerCloseFailed {
			t.Fatal("fault_close_status")
		}
	})

	t.Run("failed_read", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		if f.reader.Close() != nil {
			t.Fatal("read_fixture_close")
		}
		s := f.start()
		s.closeParentEnds()
		result := f.wait(s, "read_fault_completed")
		if !result.readerCloseFailed {
			t.Fatal("read_close_status")
		}
		result.readerCloseFailed = false
		if result != (drillProcessDrainResult{readFailed: true}) {
			t.Fatal("read_fault_status")
		}
	})

	for _, name := range []string{"wait_pending", "wait_cut", "wait_retry"} {
		t.Run(name, func(t *testing.T) {
			f := drillStreamFiles(t, false)
			s := f.start()
			cause := context.DeadlineExceeded
			ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
			defer cancel()
			if name == "wait_pending" {
				cause = context.Canceled
				canceled, stop := context.WithCancel(t.Context())
				stop()
				ctx = canceled
			}
			if result, err := s.waitDrain(ctx); err != cause || result != (drillProcessDrainResult{}) {
				t.Fatal("pending_cause")
			}
			f.marker([]byte("seen"))
			if name == "wait_cut" {
				s.cut()
			}
			s.closeParentEnds()
			first := f.wait(s, "retry_completed")
			if name == "wait_cut" && !first.cutoff || name != "wait_cut" && !first.eof {
				t.Fatal("retry_status")
			}
			if second, err := s.waitDrain(ctx); err != nil || first != second {
				t.Fatal("retry_stable")
			}
		})
	}

	t.Run("concurrent_observers", func(t *testing.T) {
		f := drillStreamFiles(t, false)
		s := f.start()
		ready := make(chan struct{})
		observed := make(chan bool, 2)
		for range 2 {
			go func() {
				ready <- struct{}{}
				result, err := s.waitDrain(f.ctx)
				observed <- err == nil && result == (drillProcessDrainResult{eof: true})
			}()
			<-ready
		}
		s.closeParentEnds()
		count := 0
		for range 2 {
			if <-observed {
				count++
			}
		}
		if count != 2 {
			t.Fatalf("observer_count %d", count)
		}
	})

	writeFault := errors.New("fixture")
	for _, row := range []struct {
		name              string
		written, accepted int
		err               error
	}{
		{"full_write", 17, 17, nil},
		{"short_write", 16, 16, nil},
		{"partial_error", 16, 16, writeFault},
		{"zero_error", 0, 0, writeFault},
		{"full_error", 17, 17, writeFault},
		{"negative_write", -1, 0, nil},
		{"above_write", 18, 17, nil},
		{"far_write", 4096, 17, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, failed := drillProcessWriteOutcome(17, row.written, row.err)
			if got != row.accepted {
				t.Fatalf("accepted_length %d %d", got, row.accepted)
			}
			if failed != (row.name != "full_write") {
				t.Fatal("write_status")
			}
		})
	}
}
