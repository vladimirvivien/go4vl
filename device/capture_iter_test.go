package device

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

func TestFrame_Clone(t *testing.T) {
	origData := []byte{1, 2, 3, 4, 5}
	ts := time.Unix(1700000000, 123456000)
	orig := &Frame{
		Data:      origData,
		Timestamp: ts,
		Sequence:  42,
		Flags:     v4l2.BufFlagKeyFrame,
		Index:     3,
	}

	cloned := orig.Clone()
	if !bytes.Equal(cloned.Data, orig.Data) {
		t.Fatalf("Clone Data mismatch: got %v want %v", cloned.Data, orig.Data)
	}
	if cloned.Sequence != orig.Sequence || cloned.Flags != orig.Flags || cloned.Index != orig.Index || !cloned.Timestamp.Equal(orig.Timestamp) {
		t.Fatalf("Clone metadata mismatch: got %+v want %+v", cloned, orig)
	}

	// Mutating original slice must not affect clone.
	origData[0] = 99
	if cloned.Data[0] != 1 {
		t.Fatalf("Clone shares backing array with original")
	}
}

func TestWithBufferType(t *testing.T) {
	var cfg config
	WithBufferType(v4l2.BufTypeVideoOutput)(&cfg)
	if cfg.bufType != v4l2.BufTypeVideoOutput {
		t.Fatalf("bufType = %d, want %d", cfg.bufType, v4l2.BufTypeVideoOutput)
	}
}

func TestDevice_FramesValidation(t *testing.T) {
	// Read/write mode should yield an error.
	d := &Device{config: config{ioMethod: IOMethodReadWrite}}
	var gotErr error
	for _, err := range d.Frames(context.Background()) {
		gotErr = err
		break
	}
	if gotErr == nil {
		t.Fatalf("expected error in read/write mode")
	}

	// Streaming mode before Start() should yield an error.
	d2 := &Device{config: config{ioMethod: IOMethodStreaming}}
	gotErr = nil
	for _, err := range d2.Frames(context.Background()) {
		gotErr = err
		break
	}
	if gotErr == nil {
		t.Fatalf("expected error before Start()")
	}

	// Mutual exclusivity with GetFrames (mode 2).
	d3 := &Device{config: config{ioMethod: IOMethodStreaming}}
	d3.streaming.Store(true)
	d3.streamActive.Store(true)
	d3.streamingMode.Store(2)
	gotErr = nil
	for _, err := range d3.Frames(context.Background()) {
		gotErr = err
		break
	}
	if gotErr == nil {
		t.Fatalf("expected error when GetFrames mode is active")
	}
}

func TestDevice_ReadWriteContextPipe(t *testing.T) {
	var fds [2]int
	if err := sys.Pipe2(fds[:], sys.O_NONBLOCK|sys.O_CLOEXEC); err != nil {
		t.Fatalf("Pipe2: %v", err)
	}
	defer sys.Close(fds[0])
	defer sys.Close(fds[1])

	reader := &Device{
		fd:      uintptr(fds[0]),
		bufType: v4l2.BufTypeVideoCapture,
		config:  config{ioMethod: IOMethodReadWrite, pixFormat: v4l2.PixFormat{SizeImage: 16}},
	}
	writer := &Device{
		fd:      uintptr(fds[1]),
		bufType: v4l2.BufTypeVideoOutput,
		config:  config{ioMethod: IOMethodReadWrite},
	}

	payload := []byte("hello-v4l2-out")
	go func() {
		time.Sleep(15 * time.Millisecond)
		_, _ = writer.WriteContext(context.Background(), payload)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	frame, err := reader.ReadFrameContext(ctx)
	if err != nil {
		t.Fatalf("ReadFrameContext: %v", err)
	}
	if !bytes.Equal(frame.Data, payload) {
		t.Fatalf("ReadFrameContext data = %q, want %q", frame.Data, payload)
	}
}

func TestDevice_WriteFrameValidation(t *testing.T) {
	d := &Device{
		bufType: v4l2.BufTypeVideoCapture,
		config:  config{ioMethod: IOMethodStreaming},
	}
	if err := d.WriteFrame(context.Background(), []byte{1, 2, 3}); err == nil {
		t.Fatalf("expected error for capture device")
	}

	dOut := &Device{
		bufType: v4l2.BufTypeVideoOutput,
		config:  config{ioMethod: IOMethodStreaming},
	}
	if err := dOut.WriteFrame(context.Background(), []byte{1, 2, 3}); err == nil {
		t.Fatalf("expected error before Start()")
	}
}

func TestDevice_FramesSinglePlanarAndPanicRequeue(t *testing.T) {
	efd, err := sys.Eventfd(1, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		t.Fatalf("Eventfd: %v", err)
	}
	defer sys.Close(efd)

	var seq uint32
	var queued []uint32
	d := &Device{
		fd:      uintptr(efd),
		bufType: v4l2.BufTypeVideoCapture,
		config:  config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP},
		buffers: [][]byte{
			[]byte("frame-zero"),
			[]byte("frame-one-"),
		},
		testDequeue: func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error) {
			idx := seq % 2
			seq++
			return v4l2.Buffer{
				Index:     idx,
				Type:      bufType,
				BytesUsed: 10,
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

	var got []string
	for frame, err := range d.Frames(context.Background()) {
		if err != nil {
			t.Fatalf("Frames() unexpected error: %v", err)
		}
		got = append(got, string(frame.Data))
		if len(got) == 3 {
			break
		}
	}
	if len(got) != 3 || got[0] != "frame-zero" || got[1] != "frame-one-" || got[2] != "frame-zero" {
		t.Fatalf("unexpected frames: %v", got)
	}
	if len(queued) != 3 || queued[0] != 0 || queued[1] != 1 || queued[2] != 0 {
		t.Fatalf("unexpected requeue sequence: %v", queued)
	}

	// Verify panic inside loop body still re-queues the checked-out buffer.
	queued = nil
	d.streamingMode.Store(0)
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected panic")
			}
		}()
		for range d.Frames(context.Background()) {
			panic("consumer panic")
		}
	}()
	if len(queued) != 1 {
		t.Fatalf("expected 1 panic requeue, got %v", queued)
	}
}

func TestDevice_FramesMPlane(t *testing.T) {
	efd, err := sys.Eventfd(1, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		t.Fatalf("Eventfd: %v", err)
	}
	defer sys.Close(efd)

	var queued []uint32
	d := &Device{
		fd:        uintptr(efd),
		bufType:   v4l2.BufTypeVideoCaptureMPlane,
		numPlanes: 2,
		config:    config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP},
		buffersMPlane: [][][]byte{
			{[]byte("YYYY"), []byte("UV")},
		},
		testDequeue: func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error) {
			dstPlanes[0] = v4l2.Plane{BytesUsed: 4, Length: 4}
			dstPlanes[1] = v4l2.Plane{BytesUsed: 2, Length: 2}
			return v4l2.Buffer{
				Index:    0,
				Type:     bufType,
				Flags:    v4l2.BufFlagMapped,
				Sequence: 1,
				Length:   2,
				Planes:   dstPlanes[:2],
			}, nil
		},
		testQueue: func(idx uint32) error {
			queued = append(queued, idx)
			return nil
		},
	}
	d.streaming.Store(true)
	d.streamActive.Store(true)

	var y, uv string
	for frame, err := range d.Frames(context.Background()) {
		if err != nil {
			t.Fatalf("Frames() unexpected error: %v", err)
		}
		if len(frame.Planes) != 2 {
			t.Fatalf("len(frame.Planes) = %d, want 2", len(frame.Planes))
		}
		y = string(frame.Planes[0])
		uv = string(frame.Planes[1])
		if string(frame.Data) != y {
			t.Fatalf("frame.Data = %q, want %q", frame.Data, y)
		}
		break
	}
	if y != "YYYY" || uv != "UV" || len(queued) != 1 || queued[0] != 0 {
		t.Fatalf("unexpected mplane result: y=%q uv=%q queued=%v", y, uv, queued)
	}
}

func TestDevice_FramesImmediateCancelAndStopWakeup(t *testing.T) {
	t.Run("ContextCancel", func(t *testing.T) {
		efd, err := sys.Eventfd(0, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
		if err != nil {
			t.Fatalf("Eventfd: %v", err)
		}
		defer sys.Close(efd)

		d := &Device{
			fd:      uintptr(efd),
			bufType: v4l2.BufTypeVideoCapture,
			config:  config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP},
		}
		d.streaming.Store(true)
		d.streamActive.Store(true)

		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(10 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		for _, err := range d.Frames(ctx) {
			if err != nil {
				t.Fatalf("Frames() unexpected error: %v", err)
			}
		}
		elapsed := time.Since(start)
		if elapsed > 40*time.Millisecond {
			t.Fatalf("Frames(ctx) cancel wakeup too slow: %v", elapsed)
		}
	})

	t.Run("StopWakeup", func(t *testing.T) {
		efd, err := sys.Eventfd(0, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
		if err != nil {
			t.Fatalf("Eventfd: %v", err)
		}
		defer sys.Close(efd)

		d := &Device{
			fd:      uintptr(efd),
			bufType: v4l2.BufTypeVideoCapture,
			config:  config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeUserPtr},
		}
		d.streaming.Store(true)
		d.streamActive.Store(true)

		stopDone := make(chan error, 1)
		go func() {
			time.Sleep(10 * time.Millisecond)
			stopDone <- d.Stop()
		}()

		start := time.Now()
		for _, err := range d.Frames(context.Background()) {
			if err != nil {
				t.Fatalf("Frames() unexpected error: %v", err)
			}
		}
		elapsed := time.Since(start)
		if elapsed > 40*time.Millisecond {
			t.Fatalf("Frames() Stop() wakeup too slow: %v", elapsed)
		}
		<-stopDone
	})
}

var benchFrameSink uint32

func BenchmarkFrames_SinglePlanar(b *testing.B) {
	efd, err := sys.Eventfd(1, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		b.Fatalf("Eventfd: %v", err)
	}
	defer sys.Close(efd)

	bufData := make([]byte, 640*480*2)
	d := &Device{
		fd:      uintptr(efd),
		bufType: v4l2.BufTypeVideoCapture,
		config:  config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP},
		buffers: [][]byte{bufData},
		testDequeue: func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error) {
			return v4l2.Buffer{
				Index:     0,
				Type:      bufType,
				BytesUsed: uint32(len(bufData)),
				Flags:     v4l2.BufFlagMapped,
			}, nil
		},
		testQueue: func(idx uint32) error {
			return nil
		},
	}
	d.streaming.Store(true)
	d.streamActive.Store(true)

	ctx := context.Background()
	b.ReportAllocs()

	count := 0
	var sink uint32
	for frame, err := range d.Frames(ctx) {
		if err != nil {
			b.Fatal(err)
		}
		if count == 0 {
			b.ResetTimer()
		}
		sink = frame.Index
		count++
		if count > b.N {
			break
		}
	}
	benchFrameSink = sink
}

func BenchmarkFrames_MPlane(b *testing.B) {
	efd, err := sys.Eventfd(1, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		b.Fatalf("Eventfd: %v", err)
	}
	defer sys.Close(efd)

	yData := make([]byte, 640*480)
	uvData := make([]byte, 640*240)
	d := &Device{
		fd:        uintptr(efd),
		bufType:   v4l2.BufTypeVideoCaptureMPlane,
		numPlanes: 2,
		config:    config{ioMethod: IOMethodStreaming, ioType: v4l2.IOTypeMMAP},
		buffersMPlane: [][][]byte{
			{yData, uvData},
		},
		testDequeue: func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error) {
			dstPlanes[0] = v4l2.Plane{BytesUsed: uint32(len(yData)), Length: uint32(len(yData))}
			dstPlanes[1] = v4l2.Plane{BytesUsed: uint32(len(uvData)), Length: uint32(len(uvData))}
			return v4l2.Buffer{
				Index:  0,
				Type:   bufType,
				Flags:  v4l2.BufFlagMapped,
				Length: 2,
				Planes: dstPlanes[:2],
			}, nil
		},
		testQueue: func(idx uint32) error {
			return nil
		},
	}
	d.streaming.Store(true)
	d.streamActive.Store(true)

	ctx := context.Background()
	b.ReportAllocs()

	count := 0
	var sink uint32
	for frame, err := range d.Frames(ctx) {
		if err != nil {
			b.Fatal(err)
		}
		if count == 0 {
			b.ResetTimer()
		}
		sink = uint32(len(frame.Planes))
		count++
		if count > b.N {
			break
		}
	}
	benchFrameSink = sink
}
