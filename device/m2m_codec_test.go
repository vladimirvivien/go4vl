package device

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

type fakeCaptureItem struct {
	idx   uint32
	data  []byte
	flags uint32
}

type fakeM2MBackend struct {
	mu sync.Mutex

	efd int

	isDecoder bool
	mplane    bool

	setupOutputCount  uint32
	setupCaptureCount uint32

	outputAllocated  bool
	captureAllocated bool
	outputStreaming  bool
	captureStreaming bool
	eventsSubscribed bool
	deviceClosed     bool

	releaseOutputCalls  int
	releaseCaptureCalls int
	stopOutputCalls     int
	stopCaptureCalls    int
	unsubscribeCalls    int
	sendStopCmdCalls    int
	sendFlushCmdCalls   int

	ioAfterRelease bool

	outputQueued  []uint32
	outputDone    []uint32
	captureFree   map[uint32]bool
	captureDone   []fakeCaptureItem
	pendingEvents []codecEvent
	captureFormat v4l2.PixFormat

	failSetupOutput      error
	failConfigureCapture error
	failSetupCapture     error
	failQueueCaptureAt   int // -1 disabled
	failStartOutput      error
	failStartCapture     error
	failSendStopCmd      error
	failDequeueOutput    error

	outputDequeueCount uint32
	outputIndicesSeen  map[uint32]int

	onQueueOutput func(b *fakeM2MBackend, idx uint32, data []byte)
}

func newFakeM2MBackend(t *testing.T, isDecoder bool) *fakeM2MBackend {
	t.Helper()
	efd, err := sys.Eventfd(0, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		t.Fatalf("Eventfd: %v", err)
	}
	t.Cleanup(func() { _ = sys.Close(efd) })
	return &fakeM2MBackend{
		efd:                efd,
		isDecoder:          isDecoder,
		failQueueCaptureAt: -1,
		captureFree:        make(map[uint32]bool),
		outputIndicesSeen:  make(map[uint32]int),
	}
}

func (f *fakeM2MBackend) signalLocked() {
	var buf [8]byte
	binary.NativeEndian.PutUint64(buf[:], 1)
	_, _ = sys.Write(f.efd, buf[:])
}

func (f *fakeM2MBackend) maybeDrainEventFDLocked() {
	if len(f.captureDone) == 0 && len(f.pendingEvents) == 0 && len(f.outputDone) == 0 {
		var buf [8]byte
		_, _ = sys.Read(f.efd, buf[:])
	}
}

func (f *fakeM2MBackend) fd() uintptr { return uintptr(f.efd) }
func (f *fakeM2MBackend) cap() v4l2.Capability {
	return v4l2.Capability{Capabilities: v4l2.CapVideoMem2Mem | v4l2.CapStreaming}
}
func (f *fakeM2MBackend) isMPlane() bool { return f.mplane }

func (f *fakeM2MBackend) subscribeEvents() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eventsSubscribed = true
	return nil
}

func (f *fakeM2MBackend) unsubscribeEvents() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.eventsSubscribed {
		f.unsubscribeCalls++
		f.eventsSubscribed = false
	}
	return nil
}

func (f *fakeM2MBackend) setupOutput(count uint32) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSetupOutput != nil {
		return 0, f.failSetupOutput
	}
	if count == 0 {
		count = 2
	}
	f.setupOutputCount = count
	f.outputAllocated = true
	return count, nil
}

func (f *fakeM2MBackend) setupCapture(count uint32) (uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSetupCapture != nil {
		return 0, f.failSetupCapture
	}
	if count == 0 {
		count = 2
	}
	f.setupCaptureCount = count
	f.captureAllocated = true
	f.captureFree = make(map[uint32]bool)
	return count, nil
}

func (f *fakeM2MBackend) releaseOutput() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outputAllocated {
		f.releaseOutputCalls++
		f.outputAllocated = false
		f.setupOutputCount = 0
	}
	return nil
}

func (f *fakeM2MBackend) releaseCapture() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.captureAllocated {
		f.releaseCaptureCalls++
		f.captureAllocated = false
		f.setupCaptureCount = 0
		f.captureFree = make(map[uint32]bool)
	}
	return nil
}

func (f *fakeM2MBackend) startOutput() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStartOutput != nil {
		return f.failStartOutput
	}
	f.outputStreaming = true
	return nil
}

func (f *fakeM2MBackend) startCapture() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failStartCapture != nil {
		return f.failStartCapture
	}
	f.captureStreaming = true
	return nil
}

func (f *fakeM2MBackend) stopOutput() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.outputStreaming {
		f.stopOutputCalls++
		f.outputStreaming = false
	}
	return nil
}

func (f *fakeM2MBackend) stopCapture() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.captureStreaming {
		f.stopCaptureCalls++
		f.captureStreaming = false
	}
	return nil
}

func (f *fakeM2MBackend) queueOutput(idx uint32, data []byte) error {
	f.mu.Lock()
	if !f.outputAllocated || !f.outputStreaming {
		f.ioAfterRelease = true
		f.mu.Unlock()
		return errors.New("queueOutput after release")
	}
	f.outputIndicesSeen[idx]++
	f.outputQueued = append(f.outputQueued, idx)
	cb := f.onQueueOutput
	f.mu.Unlock()

	if cb != nil {
		cp := append([]byte(nil), data...)
		cb(f, idx, cp)
	} else {
		f.mu.Lock()
		f.outputDone = append(f.outputDone, idx)
		var outIdx uint32
		for id := range f.captureFree {
			outIdx = id
			delete(f.captureFree, id)
			break
		}
		f.captureDone = append(f.captureDone, fakeCaptureItem{
			idx:  outIdx,
			data: append([]byte(nil), data...),
		})
		f.signalLocked()
		f.mu.Unlock()
	}
	return nil
}

func (f *fakeM2MBackend) queueCapture(idx uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.captureAllocated {
		f.ioAfterRelease = true
		return errors.New("queueCapture after release")
	}
	if f.failQueueCaptureAt >= 0 && int(idx) == f.failQueueCaptureAt {
		return fmt.Errorf("injected queueCapture error at %d", idx)
	}
	f.captureFree[idx] = true
	return nil
}

func (f *fakeM2MBackend) dequeueOutput() (v4l2.Buffer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.outputAllocated {
		f.ioAfterRelease = true
		return v4l2.Buffer{}, errors.New("dequeueOutput after release")
	}
	if f.failDequeueOutput != nil {
		return v4l2.Buffer{}, f.failDequeueOutput
	}
	if len(f.outputDone) == 0 {
		return v4l2.Buffer{}, sys.EAGAIN
	}
	idx := f.outputDone[0]
	f.outputDone = f.outputDone[1:]
	f.outputDequeueCount++
	f.maybeDrainEventFDLocked()
	return v4l2.Buffer{Index: idx}, nil
}

func (f *fakeM2MBackend) dequeueCapture() (v4l2.Buffer, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.captureAllocated {
		f.ioAfterRelease = true
		return v4l2.Buffer{}, nil, errors.New("dequeueCapture after release")
	}
	if len(f.captureDone) == 0 {
		return v4l2.Buffer{}, nil, sys.EAGAIN
	}
	item := f.captureDone[0]
	f.captureDone = f.captureDone[1:]
	f.maybeDrainEventFDLocked()
	return v4l2.Buffer{
		Index:     item.idx,
		BytesUsed: uint32(len(item.data)),
		Flags:     item.flags | v4l2.BufFlagMapped,
	}, item.data, nil
}

func (f *fakeM2MBackend) pushCapture(idx uint32, data []byte, flags uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.captureDone = append(f.captureDone, fakeCaptureItem{
		idx:   idx,
		data:  data,
		flags: flags,
	})
	f.signalLocked()
}

func (f *fakeM2MBackend) pushEvent(ev codecEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pendingEvents = append(f.pendingEvents, ev)
	f.signalLocked()
}

func (f *fakeM2MBackend) pollEvent() (codecEvent, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pendingEvents) == 0 {
		f.maybeDrainEventFDLocked()
		return codecEvent{}, false, nil
	}
	ev := f.pendingEvents[0]
	f.pendingEvents = f.pendingEvents[1:]
	f.maybeDrainEventFDLocked()
	return ev, true, nil
}

func (f *fakeM2MBackend) hasPendingEvent() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pendingEvents) > 0
}

func (f *fakeM2MBackend) sendStartCmd() error { return nil }

func (f *fakeM2MBackend) sendStopCmd() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendStopCmdCalls++
	if f.failSendStopCmd != nil {
		return f.failSendStopCmd
	}
	if f.isDecoder {
		f.pendingEvents = append(f.pendingEvents, codecEvent{isEOS: true})
	} else {
		var outIdx uint32
		for id := range f.captureFree {
			outIdx = id
			delete(f.captureFree, id)
			break
		}
		f.captureDone = append(f.captureDone, fakeCaptureItem{
			idx:   outIdx,
			flags: v4l2.BufFlagLast,
		})
	}
	f.signalLocked()
	return nil
}

func (f *fakeM2MBackend) sendFlushCmd() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendFlushCmdCalls++
	return nil
}

func (f *fakeM2MBackend) configureCaptureFormat() (v4l2.PixFormat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failConfigureCapture != nil {
		return v4l2.PixFormat{}, f.failConfigureCapture
	}
	return f.captureFormat, nil
}

func (f *fakeM2MBackend) getCaptureFormat() (v4l2.PixFormat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.captureFormat, nil
}

func (f *fakeM2MBackend) closeDevice() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deviceClosed = true
	return nil
}

func fakePollWithEvents(fake *fakeM2MBackend) func([]sys.PollFd) (int, error) {
	return func(fds []sys.PollFd) (int, error) {
		n, err := sys.Poll(fds, -1)
		if err == nil && n > 0 && fds[0].Events&sys.POLLPRI != 0 && fake.hasPendingEvent() {
			fds[0].Revents |= sys.POLLPRI
		}
		return n, err
	}
}

func newTestEncoderFromFake(fake *fakeM2MBackend, inBufs, outBufs uint32) (*Encoder, error) {
	sm := v4l2.NewCodecStateMachine(v4l2.CodecTypeEncoder)
	if err := sm.Initialize(); err != nil {
		return nil, err
	}
	return &Encoder{
		codec: &m2mCodec{
			path:                  "/dev/fake-enc",
			backend:               fake,
			stateMachine:          sm,
			isDecoder:             false,
			inputFormat:           v4l2.PixFormat{Width: 320, Height: 240, PixelFormat: v4l2.PixelFmtNV12},
			outputFormat:          v4l2.PixFormat{Width: 320, Height: 240, PixelFormat: v4l2.PixelFmtH264},
			desiredInputBufCount:  inBufs,
			desiredOutputBufCount: outBufs,
			testPoll:              fakePollWithEvents(fake),
		},
	}, nil
}

func newTestDecoderFromFake(fake *fakeM2MBackend, inBufs, outBufs uint32) (*Decoder, error) {
	sm := v4l2.NewCodecStateMachine(v4l2.CodecTypeDecoder)
	if err := sm.Initialize(); err != nil {
		return nil, err
	}
	return &Decoder{
		codec: &m2mCodec{
			path:                  "/dev/fake-dec",
			backend:               fake,
			stateMachine:          sm,
			isDecoder:             true,
			inputFormat:           v4l2.PixFormat{PixelFormat: v4l2.PixelFmtH264},
			desiredInputBufCount:  inBufs,
			desiredOutputBufCount: outBufs,
			testPoll:              fakePollWithEvents(fake),
		},
	}, nil
}

func TestM2MCodec_StartRollbackOnPartialFailure(t *testing.T) {
	cases := []struct {
		name               string
		isDecoder          bool
		configureFake      func(*fakeM2MBackend)
		wantRelOutput      int
		wantRelCapture     int
		wantStopOutput     int
		wantUnsubscribeMin int
	}{
		{
			name: "fail_setupOutput",
			configureFake: func(f *fakeM2MBackend) {
				f.failSetupOutput = errors.New("reqbufs out err")
			},
			wantUnsubscribeMin: 1,
		},
		{
			name:      "fail_configureCaptureFormat",
			isDecoder: true,
			configureFake: func(f *fakeM2MBackend) {
				f.failConfigureCapture = errors.New("s_fmt capture err")
			},
			wantRelOutput:      1,
			wantUnsubscribeMin: 1,
		},
		{
			name: "fail_setupCapture",
			configureFake: func(f *fakeM2MBackend) {
				f.failSetupCapture = errors.New("reqbufs cap err")
			},
			wantRelOutput:      1,
			wantUnsubscribeMin: 1,
		},
		{
			name: "fail_queueCaptureAtIndex1",
			configureFake: func(f *fakeM2MBackend) {
				f.failQueueCaptureAt = 1
			},
			wantRelOutput:      1,
			wantRelCapture:     1,
			wantUnsubscribeMin: 1,
		},
		{
			name: "fail_startOutput",
			configureFake: func(f *fakeM2MBackend) {
				f.failStartOutput = errors.New("streamon out err")
			},
			wantRelOutput:      1,
			wantRelCapture:     1,
			wantUnsubscribeMin: 1,
		},
		{
			name: "fail_startCapture",
			configureFake: func(f *fakeM2MBackend) {
				f.failStartCapture = errors.New("streamon cap err")
			},
			wantRelOutput:      1,
			wantRelCapture:     1,
			wantStopOutput:     1,
			wantUnsubscribeMin: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeM2MBackend(t, tc.isDecoder)
			tc.configureFake(fake)

			var startErr error
			var state v4l2.CodecState

			if tc.isDecoder {
				dec, err := newTestDecoderFromFake(fake, 2, 2)
				if err != nil {
					t.Fatal(err)
				}
				defer dec.Close()
				startErr = dec.Start(context.Background())
				state = dec.GetState()
			} else {
				enc, err := newTestEncoderFromFake(fake, 2, 2)
				if err != nil {
					t.Fatal(err)
				}
				defer enc.Close()
				startErr = enc.Start(context.Background())
				state = enc.GetState()
			}

			if startErr == nil {
				t.Fatal("expected Start() error, got nil")
			}
			if state != v4l2.CodecStateInitialized {
				t.Fatalf("state = %s, want Initialized after rollback", state)
			}

			fake.mu.Lock()
			if fake.outputAllocated || fake.captureAllocated || fake.outputStreaming || fake.captureStreaming || fake.eventsSubscribed {
				t.Fatalf("resources not rolled back: outAlloc=%v capAlloc=%v outStream=%v capStream=%v sub=%v",
					fake.outputAllocated, fake.captureAllocated, fake.outputStreaming, fake.captureStreaming, fake.eventsSubscribed)
			}
			if fake.releaseOutputCalls != tc.wantRelOutput {
				t.Errorf("releaseOutputCalls = %d, want %d", fake.releaseOutputCalls, tc.wantRelOutput)
			}
			if fake.releaseCaptureCalls != tc.wantRelCapture {
				t.Errorf("releaseCaptureCalls = %d, want %d", fake.releaseCaptureCalls, tc.wantRelCapture)
			}
			if fake.stopOutputCalls != tc.wantStopOutput {
				t.Errorf("stopOutputCalls = %d, want %d", fake.stopOutputCalls, tc.wantStopOutput)
			}
			if fake.unsubscribeCalls < tc.wantUnsubscribeMin {
				t.Errorf("unsubscribeCalls = %d, want >= %d", fake.unsubscribeCalls, tc.wantUnsubscribeMin)
			}
			fake.mu.Unlock()
		})
	}
}

func TestM2MCodec_OutputQueueRecycling(t *testing.T) {
	fake := newFakeM2MBackend(t, false)
	enc, err := newTestEncoderFromFake(fake, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()

	if err := enc.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	const totalFrames = 20
	go func() {
		for i := range totalFrames {
			enc.GetInput() <- []byte{byte(i), byte(i >> 8), 0xAB}
		}
	}()

	for i := range totalFrames {
		select {
		case out := <-enc.GetOutput():
			want := []byte{byte(i), byte(i >> 8), 0xAB}
			if !bytes.Equal(out, want) {
				t.Fatalf("frame %d = %x, want %x", i, out, want)
			}
		case err := <-enc.GetError():
			t.Fatalf("unexpected error at frame %d: %v", i, err)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for frame %d (stall on OUTPUT recycling)", i)
		}
	}

	if err := enc.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.outputDequeueCount != totalFrames {
		t.Errorf("outputDequeueCount = %d, want %d", fake.outputDequeueCount, totalFrames)
	}
	if fake.outputIndicesSeen[0] == 0 || fake.outputIndicesSeen[1] == 0 {
		t.Errorf("expected both OUTPUT indices recycled, got counts %v", fake.outputIndicesSeen)
	}
}

func TestM2MCodec_StopIdempotentAndRaceFree(t *testing.T) {
	t.Run("Stop_JoinsWorkersBeforeRelease_And_Restart", func(t *testing.T) {
		fake := newFakeM2MBackend(t, false)
		enc, err := newTestEncoderFromFake(fake, 2, 2)
		if err != nil {
			t.Fatal(err)
		}
		defer enc.Close()

		for cycle := range 2 {
			if err := enc.Start(context.Background()); err != nil {
				t.Fatalf("cycle %d Start: %v", cycle, err)
			}

			doneFeed := make(chan struct{})
			stopFeed := make(chan struct{})
			go func() {
				defer close(doneFeed)
				for i := range 50 {
					select {
					case <-stopFeed:
						return
					case enc.GetInput() <- []byte{byte(i)}:
					}
					select {
					case <-stopFeed:
						return
					case _, ok := <-enc.GetOutput():
						if !ok {
							return
						}
					}
				}
			}()

			time.Sleep(5 * time.Millisecond)
			if err := enc.Stop(); err != nil {
				t.Fatalf("cycle %d Stop: %v", cycle, err)
			}
			close(stopFeed)
			<-doneFeed

			// Repeated Stop() must be a safe no-op.
			if err := enc.Stop(); err != nil {
				t.Fatalf("cycle %d repeated Stop: %v", cycle, err)
			}
			if enc.GetState() != v4l2.CodecStateStopped {
				t.Fatalf("cycle %d state = %s, want Stopped", cycle, enc.GetState())
			}

			fake.mu.Lock()
			if fake.ioAfterRelease {
				t.Fatalf("cycle %d detected queue/dequeue io after buffer release", cycle)
			}
			fake.mu.Unlock()

			// Sending to inputChan after Stop() must not panic because Stop() never closes inputChan.
			select {
			case enc.GetInput() <- []byte{1}:
			default:
			}
		}
	})

	t.Run("ContextCancel_ThenStopAndClose", func(t *testing.T) {
		fake := newFakeM2MBackend(t, false)
		enc, err := newTestEncoderFromFake(fake, 2, 2)
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		if err := enc.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}

		cancel()
		select {
		case _, ok := <-enc.GetOutput():
			if ok {
				for range enc.GetOutput() {
				}
			}
		case <-time.After(time.Second):
			t.Fatal("GetOutput did not close promptly after context cancellation")
		}

		if err := enc.Stop(); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if err := enc.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		fake.mu.Lock()
		if !fake.deviceClosed || fake.outputAllocated || fake.captureAllocated {
			t.Fatalf("cleanup incomplete: closed=%v outAlloc=%v capAlloc=%v",
				fake.deviceClosed, fake.outputAllocated, fake.captureAllocated)
		}
		fake.mu.Unlock()
	})
}

func TestM2MCodec_DrainViaMethodAndInputClose(t *testing.T) {
	t.Run("CloseInputChannel", func(t *testing.T) {
		fake := newFakeM2MBackend(t, false)
		enc, err := newTestEncoderFromFake(fake, 2, 2)
		if err != nil {
			t.Fatal(err)
		}
		defer enc.Close()

		if err := enc.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}

		go func() {
			for i := range 5 {
				enc.GetInput() <- []byte{0xD0, byte(i)}
			}
			close(enc.GetInput())
		}()

		var outputs [][]byte
		for out := range enc.GetOutput() {
			outputs = append(outputs, out)
		}
		if len(outputs) != 5 {
			t.Fatalf("got %d outputs, want 5", len(outputs))
		}
		if enc.GetState() != v4l2.CodecStateStopped {
			t.Fatalf("state = %s, want Stopped after drain", enc.GetState())
		}
		fake.mu.Lock()
		if fake.sendStopCmdCalls != 1 {
			t.Errorf("sendStopCmdCalls = %d, want 1", fake.sendStopCmdCalls)
		}
		fake.mu.Unlock()
	})

	t.Run("DrainMethod", func(t *testing.T) {
		fake := newFakeM2MBackend(t, true)
		fake.captureFormat = v4l2.PixFormat{Width: 640, Height: 480, PixelFormat: v4l2.PixelFmtNV12}
		dec, err := newTestDecoderFromFake(fake, 4, 2)
		if err != nil {
			t.Fatal(err)
		}
		defer dec.Close()

		if err := dec.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}

		for i := range 3 {
			dec.GetInput() <- []byte{0xE0, byte(i)}
			<-dec.GetOutput()
		}

		if err := dec.Drain(); err != nil {
			t.Fatalf("Drain: %v", err)
		}
		if err := dec.Drain(); err != nil {
			t.Fatalf("repeated Drain: %v", err)
		}

		timeout := time.After(2 * time.Second)
	drainLoop:
		for {
			select {
			case _, ok := <-dec.GetOutput():
				if !ok {
					break drainLoop
				}
			case err := <-dec.GetError():
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			case <-timeout:
				t.Fatal("timed out waiting for GetOutput() to close after Drain()")
			}
		}
		if dec.GetState() != v4l2.CodecStateStopped {
			t.Fatalf("state = %s, want Stopped after Drain()", dec.GetState())
		}
	})
}

func TestM2MCodec_DecoderResolutionChange(t *testing.T) {
	fake := newFakeM2MBackend(t, true)
	fake.captureFormat = v4l2.PixFormat{Width: 320, Height: 240, PixelFormat: v4l2.PixelFmtNV12}

	dec, err := newTestDecoderFromFake(fake, 4, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()

	// Wrap Poll with a test hook only needed to synthesize POLLPRI (since Linux eventfd does not raise POLLPRI).
	srcChangeSent := false
	fake.onQueueOutput = func(b *fakeM2MBackend, idx uint32, data []byte) {
		b.mu.Lock()
		b.outputDone = append(b.outputDone, idx)
		if bytes.Equal(data, []byte("trigger-res-change")) && !srcChangeSent {
			srcChangeSent = true
			b.captureFormat = v4l2.PixFormat{Width: 1280, Height: 720, PixelFormat: v4l2.PixelFmtNV12}
			b.captureDone = append(b.captureDone, fakeCaptureItem{idx: 0, flags: v4l2.BufFlagLast})
			b.pendingEvents = append(b.pendingEvents, codecEvent{isResChange: true})
		} else {
			var outIdx uint32
			for id := range b.captureFree {
				outIdx = id
				delete(b.captureFree, id)
				break
			}
			b.captureDone = append(b.captureDone, fakeCaptureItem{idx: outIdx, data: data})
		}
		b.signalLocked()
		b.mu.Unlock()
	}

	if err := dec.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// First run pre-change frame.
	dec.GetInput() <- []byte("pre-change")
	select {
	case out := <-dec.GetOutput():
		if !bytes.Equal(out, []byte("pre-change")) {
			t.Fatalf("got %q, want pre-change", out)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for pre-change frame")
	}

	fake.mu.Lock()
	fake.stopCaptureCalls = 0
	fake.releaseCaptureCalls = 0
	fake.mu.Unlock()

	dec.GetInput() <- []byte("trigger-res-change")
	select {
	case chg := <-dec.GetResolutionChanges():
		if chg.Width != 1280 || chg.Height != 720 || chg.PixelFormat != v4l2.PixelFmtNV12 {
			t.Fatalf("unexpected ResolutionChange: %+v", chg)
		}
	case err := <-dec.GetError():
		t.Fatalf("unexpected error: %v", err)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ResolutionChange")
	}

	if gotFmt := dec.GetOutputFormat(); gotFmt.Width != 1280 || gotFmt.Height != 720 {
		t.Fatalf("GetOutputFormat() = %+v, want 1280x720", gotFmt)
	}

	dec.GetInput() <- []byte("post-change")
	select {
	case out := <-dec.GetOutput():
		if !bytes.Equal(out, []byte("post-change")) {
			t.Fatalf("got %q, want post-change", out)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for post-change frame")
	}

	fake.mu.Lock()
	if fake.stopCaptureCalls == 0 || fake.releaseCaptureCalls == 0 {
		t.Errorf("expected CAPTURE stop & release during resolution change (stop=%d release=%d)",
			fake.stopCaptureCalls, fake.releaseCaptureCalls)
	}
	fake.mu.Unlock()
}
