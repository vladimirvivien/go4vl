package device

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

func drainTestEventFD(fd int) bool {
	var buf [8]byte
	_, err := sys.Read(fd, buf[:])
	return err == nil
}

func signalTestEventFD(fd int) {
	var buf [8]byte
	binary.NativeEndian.PutUint64(buf[:], 1)
	_, _ = sys.Write(fd, buf[:])
}

func TestDevice_GetFrames_SinglePlanarAndPoolRelease(t *testing.T) {
	efd, err := sys.Eventfd(1, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		t.Fatalf("Eventfd: %v", err)
	}
	defer sys.Close(efd)

	pool := NewFramePool(128)
	var seq uint32
	var queued []uint32

	d := &Device{
		fd:        uintptr(efd),
		bufType:   v4l2.BufTypeVideoCapture,
		config:    config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP, bufSize: 2},
		framePool: pool,
		buffers: [][]byte{
			[]byte("frame-alpha"),
			[]byte("frame-beta-"),
		},
		captureDone: make(chan struct{}),
		testDequeue: func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error) {
			if !drainTestEventFD(efd) {
				return v4l2.Buffer{}, sys.EAGAIN
			}
			idx := seq % 2
			seq++
			return v4l2.Buffer{
				Index:     idx,
				Type:      bufType,
				BytesUsed: 11,
				Flags:     v4l2.BufFlagMapped,
				Sequence:  seq,
			}, nil
		},
		testQueue: func(idx uint32) error {
			queued = append(queued, idx)
			return nil
		},
	}
	d.streaming.Store(true)
	d.streamActive.Store(true)
	d.initCaptureLifecycle(context.Background())

	framesCh := d.GetFrames()
	if framesCh == nil {
		t.Fatal("GetFrames() returned nil channel")
	}

	got := make([]string, 0, 4)
	for i := 0; i < 4; i++ {
		select {
		case f, ok := <-framesCh:
			if !ok {
				t.Fatalf("GetFrames() closed unexpectedly at frame %d", i)
			}
			got = append(got, string(f.Data))
			if int(f.Sequence) != i+1 {
				t.Fatalf("frame[%d].Sequence = %d, want %d", i, f.Sequence, i+1)
			}
			f.Release()
			if f.Data != nil || f.Planes != nil {
				t.Fatalf("expected frame Data and Planes nil after Release()")
			}
			if i < 3 {
				signalTestEventFD(efd)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for frame %d", i)
		}
	}

	want := []string{"frame-alpha", "frame-beta-", "frame-alpha", "frame-beta-"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("frame[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if stats := pool.Stats(); stats.Outstanding != 0 {
		t.Fatalf("pool.Outstanding = %d, want 0", stats.Outstanding)
	}

	start := time.Now()
	_ = d.Stop()
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Stop() took %v, want < 100ms", elapsed)
	}
	if _, ok := <-framesCh; ok {
		for range framesCh {
		}
	}
}

func TestDevice_GetFrames_MPlane(t *testing.T) {
	efd, err := sys.Eventfd(1, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		t.Fatalf("Eventfd: %v", err)
	}
	defer sys.Close(efd)

	pool := NewFramePool(64)
	d := &Device{
		fd:        uintptr(efd),
		bufType:   v4l2.BufTypeVideoCaptureMPlane,
		numPlanes: 2,
		config:    config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP, bufSize: 1},
		framePool: pool,
		buffersMPlane: [][][]byte{
			{[]byte("YYYY"), []byte("xxUVUV")},
		},
		captureDone: make(chan struct{}),
		testDequeue: func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error) {
			if !drainTestEventFD(efd) {
				return v4l2.Buffer{}, sys.EAGAIN
			}
			dstPlanes[0] = v4l2.Plane{BytesUsed: 4, Length: 4}
			dstPlanes[1] = v4l2.Plane{DataOffset: 2, BytesUsed: 6, Length: 6}
			return v4l2.Buffer{
				Index:    0,
				Type:     bufType,
				Flags:    v4l2.BufFlagMapped,
				Sequence: 9,
				Length:   2,
				Planes:   dstPlanes[:2],
			}, nil
		},
		testQueue: func(idx uint32) error {
			return nil
		},
	}
	d.streaming.Store(true)
	d.streamActive.Store(true)
	d.initCaptureLifecycle(context.Background())

	framesCh := d.GetFrames()
	var frame *Frame
	select {
	case frame = <-framesCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for mplane frame")
	}

	if frame == nil {
		t.Fatal("expected non-nil mplane frame")
	}
	if len(frame.Planes) != 2 {
		t.Fatalf("len(frame.Planes) = %d, want 2", len(frame.Planes))
	}
	if !bytes.Equal(frame.Planes[0], []byte("YYYY")) {
		t.Fatalf("plane 0 = %q, want %q", frame.Planes[0], "YYYY")
	}
	if !bytes.Equal(frame.Planes[1], []byte("UVUV")) {
		t.Fatalf("plane 1 = %q, want %q", frame.Planes[1], "UVUV")
	}
	if !bytes.Equal(frame.Data, frame.Planes[0]) {
		t.Fatalf("frame.Data = %q, want %q", frame.Data, frame.Planes[0])
	}
	// Three-index sub-slice must isolate plane capacities so appending cannot overwrite adjacent plane.
	if cap(frame.Planes[0]) != len(frame.Planes[0]) {
		t.Fatalf("cap(frame.Planes[0]) = %d, want %d", cap(frame.Planes[0]), len(frame.Planes[0]))
	}

	frame.Release()
	if frame.Data != nil || frame.Planes != nil {
		t.Fatalf("expected Data and Planes nil after Release()")
	}
	if stats := pool.Stats(); stats.Outstanding != 0 {
		t.Fatalf("pool.Outstanding = %d, want 0", stats.Outstanding)
	}

	_ = d.Stop()
}

func TestDevice_GetFrames_ImmediateCancelAndStop(t *testing.T) {
	t.Run("ContextCancel", func(t *testing.T) {
		efd, err := sys.Eventfd(0, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
		if err != nil {
			t.Fatalf("Eventfd: %v", err)
		}
		defer sys.Close(efd)

		d := &Device{
			fd:          uintptr(efd),
			bufType:     v4l2.BufTypeVideoCapture,
			config:      config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP, bufSize: 2},
			captureDone: make(chan struct{}),
			framePool:   NewFramePool(64),
		}
		d.streaming.Store(true)
		d.streamActive.Store(true)

		ctx, cancel := context.WithCancel(context.Background())
		d.initCaptureLifecycle(ctx)

		framesCh := d.GetFrames()
		go func() {
			time.Sleep(10 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		for range framesCh {
		}
		if elapsed := time.Since(start); elapsed > 60*time.Millisecond {
			t.Fatalf("GetFrames() context cancel wakeup took %v, want < 60ms", elapsed)
		}
		_ = d.Stop()
	})

	t.Run("StopWakeup", func(t *testing.T) {
		efd, err := sys.Eventfd(0, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
		if err != nil {
			t.Fatalf("Eventfd: %v", err)
		}
		defer sys.Close(efd)

		d := &Device{
			fd:          uintptr(efd),
			bufType:     v4l2.BufTypeVideoCapture,
			config:      config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeUserPtr, bufSize: 2},
			captureDone: make(chan struct{}),
			framePool:   NewFramePool(64),
		}
		d.streaming.Store(true)
		d.streamActive.Store(true)
		d.initCaptureLifecycle(context.Background())

		framesCh := d.GetFrames()

		start := time.Now()
		go func() {
			time.Sleep(10 * time.Millisecond)
			_ = d.Stop()
		}()

		for range framesCh {
		}
		if elapsed := time.Since(start); elapsed > 60*time.Millisecond {
			t.Fatalf("GetFrames() Stop() wakeup took %v, want < 60ms", elapsed)
		}
	})
}
