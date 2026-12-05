package device

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

const openDeviceFlags = sys.O_RDWR | sys.O_NONBLOCK | sys.O_CLOEXEC

// Device represents a V4L2 video device and provides high-level methods for video capture and streaming.
// It encapsulates the low-level V4L2 API interactions and manages the device lifecycle including
// configuration, buffer management, and streaming operations.
//
// # Concurrency Safety
//
// The Device struct has limited concurrency support:
//
//   - Configuration methods (Open, Close, Start, Stop, SetPixFormat, SetFrameRate, etc.)
//     MUST be called from a single goroutine. Concurrent calls to these methods will
//     cause race conditions and undefined behavior.
//
//   - GetFrames() and GetError() return channels that are safe to read from concurrently.
//     Multiple goroutines can safely read from these channels.
//
//   - It is safe to call configuration methods while another goroutine reads from the
//     output/error channels, but calling Start()/Stop() concurrently from multiple
//     goroutines is NOT safe.
type Device struct {
	// path is the file system path to the device (e.g., /dev/video0, /dev/video1)
	path string

	// fd is the file descriptor used for low-level V4L2 ioctl operations
	fd uintptr

	// config holds the device configuration including pixel format, FPS, buffer size, and IO type
	config config

	// bufType specifies the buffer type (capture or output) determined by device capabilities
	bufType v4l2.BufType

	// cap stores the device capabilities queried during initialization
	cap v4l2.Capability

	// cropCap stores the cropping capabilities for video capture devices
	cropCap v4l2.CropCapability

	// buffers holds memory-mapped buffers used for zero-copy frame transfer
	buffers [][]byte

	// buffersMPlane holds per-buffer, per-plane mapped slices for multi-planar (MPLANE) streams.
	buffersMPlane [][][]byte

	// numPlanes holds the active plane count for multi-planar streams (0 for single-planar).
	numPlanes uint32

	// requestedBuf contains the buffer request parameters negotiated with the driver
	requestedBuf v4l2.RequestBuffers

	// streaming indicates whether the capture loop is actively running.
	// Use atomic operations to access this field for thread-safety
	streaming atomic.Bool

	// streamActive tracks whether Start() has initialized buffers/streaming on the device,
	// independent of capture-loop exit so Stop()/Close() always release resources.
	streamActive atomic.Bool

	// streamingMode tracks which API is being used (0=none, 2=GetFrames, 3=Frames)
	// This ensures mutual exclusivity between streaming approaches
	streamingMode atomic.Int32

	// frames is the channel that delivers Frame objects with metadata to consumers
	frames chan *Frame

	// streamErr is the channel that delivers streaming errors to consumers
	streamErr chan error

	// captureDone is closed when the capture goroutine exits
	// Used by Stop() to wait for clean goroutine shutdown before unmapping buffers
	captureDone chan struct{}

	// captureCancel cancels active capture loops started from Start() without storing a Context.
	captureCancel context.CancelFunc

	// captureStopped indicates Stop() or the Start() context requested capture shutdown.
	captureStopped atomic.Bool

	// captureStarted ensures the capture goroutine is launched exactly once per Start() cycle
	captureStarted atomic.Bool

	// framePool is the pool used for frame buffer allocation
	framePool *FramePool

	// readSeq is a monotonically increasing frame counter for ReadFrame()
	readSeq uint32

	// dmabufFDs holds DMA-BUF file descriptors for import mode.
	// Set via AddDMABufferFDs() before Start().
	dmabufFDs []int32

	// outputQueued tracks how many initial output buffers have been queued in streaming output mode.
	outputQueued uint32

	// outputStreamOn tracks whether VIDIOC_STREAMON has been called for streaming output mode.
	outputStreamOn bool

	// planesScratch reuses plane slice storage across hot-path MPLANE queue/dequeue calls.
	planesScratch [v4l2.MaxPlanes]v4l2.Plane

	// framesWake holds the active eventfd wake handle used by Frames(ctx) so Stop() can wake it immediately.
	framesWake atomic.Pointer[wakeHandle]

	// testDequeue and testQueue allow unit tests to simulate frame queue/dequeue without hardware ioctls.
	testDequeue func(bufType v4l2.BufType, dstPlanes []v4l2.Plane) (v4l2.Buffer, error)
	testQueue   func(idx uint32) error
}

// Open opens a V4L2 video device at the specified path and prepares it for use.
// The device is opened in read-write mode with non-blocking I/O.
//
// The I/O method determines which APIs are available after opening:
//   - IOMethodStreaming (default): Use Start/Frames/GetFrames/Stop for continuous capture
//   - IOMethodReadWrite: Use Read/ReadFrame for synchronous frame access
//
// Parameters:
//   - path: The file system path to the video device (e.g., "/dev/video0")
//   - options: Optional configuration functions to customize device behavior
//
// Available options:
//   - WithIOMethod(m): Set the I/O method (streaming or read/write)
//   - WithBufferSize(n): Set the number of buffers for streaming (default: 2)
//   - WithPixFormat(fmt): Set the pixel format and frame dimensions
//   - WithFPS(fps): Set the frames per second for capture
//   - WithIOType(io): Set the memory type for streaming (MMAP, UserPtr, or DMABuf; default: MMAP)
//
// The function performs the following initialization steps:
//  1. Opens the device file descriptor
//  2. Queries device capabilities
//  3. Determines buffer type (capture/output) based on capabilities
//  4. Configures pixel format and frame rate
//  5. Resets crop settings to defaults if supported
//
// Returns:
//   - *Device: A configured device ready for streaming
//   - error: An error if the device cannot be opened or configured
//
// Possible errors:
//   - Device not found or permission denied
//   - Device does not support streaming I/O
//   - Unsupported buffer type or pixel format
//   - Failed to set requested frame rate
//
// Example:
//
//	dev, err := device.Open("/dev/video0",
//	    device.WithBufferSize(4),
//	    device.WithPixFormat(v4l2.PixFormat{
//	        Width: 640,
//	        Height: 480,
//	        PixelFormat: v4l2.PixelFmtMJPEG,
//	    }),
//	    device.WithFPS(30),
//	)
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer dev.Close()
func Open(path string, options ...Option) (_ *Device, err error) {
	fd, err := v4l2.OpenDevice(path, openDeviceFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("device open: %w", err)
	}
	defer func() {
		if err != nil {
			if closeErr := v4l2.CloseDevice(fd); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("close device handle: %w", closeErr))
			}
		}
	}()

	dev := &Device{
		path:      path,
		config:    config{},
		fd:        fd,
		framePool: defaultFramePool, // Use global default pool
	}
	// apply options
	if len(options) > 0 {
		for _, o := range options {
			o(&dev.config)
		}
	}

	// get capability
	cap, err := v4l2.GetCapability(dev.fd)
	if err != nil {
		return nil, fmt.Errorf("device open: %s: %w", path, err)
	}
	dev.cap = cap

	// set preferred device buffer size
	if dev.config.bufSize == 0 {
		dev.config.bufSize = 2
	}

	// validate I/O method capability
	switch dev.config.ioMethod {
	case IOMethodReadWrite:
		if !dev.cap.IsReadWriteSupported() {
			return nil, fmt.Errorf("device open: device does not support read/write IO")
		}
	default: // IOMethodStreaming
		if !dev.cap.IsStreamingSupported() {
			return nil, fmt.Errorf("device open: device does not support streaming IO")
		}
	}

	switch dev.config.bufType {
	case v4l2.BufTypeVideoCapture:
		if !cap.IsVideoCaptureSupported() {
			return nil, fmt.Errorf("device open: %s: does not support video capture: %w", path, v4l2.ErrorUnsupportedFeature)
		}
		dev.bufType = v4l2.BufTypeVideoCapture
	case v4l2.BufTypeVideoCaptureMPlane:
		if !cap.IsVideoCaptureMultiplanarSupported() && !cap.IsM2MMPlaneSupported() {
			return nil, fmt.Errorf("device open: %s: does not support multi-planar video capture: %w", path, v4l2.ErrorUnsupportedFeature)
		}
		dev.bufType = v4l2.BufTypeVideoCaptureMPlane
	case v4l2.BufTypeVideoOutput:
		if !cap.IsVideoOutputSupported() {
			return nil, fmt.Errorf("device open: %s: does not support video output: %w", path, v4l2.ErrorUnsupportedFeature)
		}
		dev.bufType = v4l2.BufTypeVideoOutput
	case v4l2.BufTypeVideoOutputMPlane:
		if !cap.IsVideoOutputMultiplanerSupported() && !cap.IsM2MMPlaneSupported() {
			return nil, fmt.Errorf("device open: %s: does not support multi-planar video output: %w", path, v4l2.ErrorUnsupportedFeature)
		}
		dev.bufType = v4l2.BufTypeVideoOutputMPlane
	case 0:
		switch {
		case cap.IsVideoCaptureSupported():
			dev.bufType = v4l2.BufTypeVideoCapture
		case cap.IsVideoCaptureMultiplanarSupported(), cap.IsM2MMPlaneSupported():
			dev.bufType = v4l2.BufTypeVideoCaptureMPlane
		case cap.IsVideoOutputSupported():
			dev.bufType = v4l2.BufTypeVideoOutput
		case cap.IsVideoOutputMultiplanerSupported():
			dev.bufType = v4l2.BufTypeVideoOutputMPlane
		default:
			return nil, fmt.Errorf("device open: %s: %w", path, v4l2.ErrorUnsupportedFeature)
		}
	default:
		return nil, fmt.Errorf("device open: %s: unsupported buffer stream type %d", path, dev.config.bufType)
	}

	// set IOType for streaming mode (read/write mode doesn't use buffer API)
	if dev.config.ioMethod == IOMethodStreaming {
		switch dev.config.ioType {
		case v4l2.IOTypeUserPtr:
			// user explicitly selected USERPTR
		case v4l2.IOTypeDMABuf:
			// user explicitly selected DMABUF
		default:
			dev.config.ioType = v4l2.IOTypeMMAP
		}
	}

	// reset crop, only if cropping supported
	if cropcap, err := v4l2.GetCropCapability(dev.fd, dev.bufType); err == nil {
		if err := v4l2.SetCropRectByType(dev.fd, dev.bufType, cropcap.DefaultRect); err != nil {
			// ignore errors
		}
	}

	// set pix format (single-planar or multi-planar)
	if v4l2.IsMultiPlanar(dev.bufType) {
		if dev.config.pixFormatMPlane != nil {
			if err := dev.SetPixFormatMPlane(*dev.config.pixFormatMPlane); err != nil {
				return nil, fmt.Errorf("device open: %s: set mplane format: %w", path, err)
			}
		} else {
			mfmt, err := v4l2.GetPixFormatMPlane(dev.fd, dev.bufType)
			if err != nil {
				return nil, fmt.Errorf("device open: %s: get default mplane format: %w", path, err)
			}
			dev.config.pixFormatMPlane = &mfmt
			dev.numPlanes = uint32(mfmt.NumPlanes)
		}
	} else {
		if dev.config.pixFormat != (v4l2.PixFormat{}) {
			if err := dev.SetPixFormat(dev.config.pixFormat); err != nil {
				return nil, fmt.Errorf("device open: %s: set format: %w", path, err)
			}
		} else {
			dev.config.pixFormat, err = v4l2.GetPixFormatByType(dev.fd, dev.bufType)
			if err != nil {
				return nil, fmt.Errorf("device open: %s: get default format: %w", path, err)
			}
		}
	}

	// set fps
	if dev.config.fps != 0 {
		if err := dev.SetFrameRate(dev.config.fps); err != nil {
			return nil, fmt.Errorf("device open: %s: set fps: %w", path, err)
		}
	} else {
		// Best-effort: some devices don't support VIDIOC_G_PARM
		dev.config.fps, _ = dev.GetFrameRate()
	}

	return dev, nil
}

// Close closes the device and releases all associated resources.
// If the device is currently streaming, it will be stopped before closing.
// This method should always be called when done with the device, typically using defer.
//
// Returns an error if stopping the stream or closing the file descriptor fails.
func (d *Device) Close() error {
	var stopErr error
	if d.config.ioMethod != IOMethodReadWrite && (d.streaming.Load() || d.streamActive.Load() || len(d.buffers) > 0 || d.captureDone != nil) {
		stopErr = d.Stop()
	}
	closeErr := v4l2.CloseDevice(d.fd)
	return errors.Join(stopErr, closeErr)
}

// AddDMABufferFDs provides DMA-BUF file descriptors for import mode.
// Call this after Open() and before Start(). Each fd corresponds to a buffer
// index. The number of fds should match the buffer count (WithBufferSize).
// Can be called multiple times to append fds incrementally.
//
// File descriptors typically come from another subsystem (GPU, DRM, another
// V4L2 device) via their export APIs.
func (d *Device) AddDMABufferFDs(fds ...int32) {
	d.dmabufFDs = append(d.dmabufFDs, fds...)
}

// ExportBuffer exports a MMAP buffer as a DMA-BUF file descriptor.
// The buffer at the given index must have been allocated via MMAP streaming
// (the device must be started with Start() first).
// The returned fd can be passed to other subsystems (GPU, DRM, other V4L2 devices).
//
// flags is typically 0 or syscall.O_RDONLY/syscall.O_RDWR for access control.
func (d *Device) ExportBuffer(index uint32, flags uint32) (int32, error) {
	if d.config.ioType != v4l2.IOTypeMMAP {
		return 0, fmt.Errorf("device: ExportBuffer requires MMAP IO type")
	}
	return v4l2.ExportBuffer(d.fd, d.bufType, index, flags)
}

// Name returns the file system path of the device (e.g., "/dev/video0").
// This is the same path that was provided to the Open function.
func (d *Device) Name() string {
	return d.path
}

// Fd returns the underlying file descriptor for the device.
// This can be used for low-level V4L2 operations or with select/poll/epoll.
//
// Note: Direct manipulation of the file descriptor may interfere with
// the Device's internal state management.
func (d *Device) Fd() uintptr {
	return d.fd
}

// Buffers returns the memory-mapped buffers used for video streaming.
// These buffers are allocated and mapped during Start() and provide zero-copy
// access to video frames.
//
// Returns nil if called before Start() or after Stop().
// The returned slice should not be modified as it's used internally for streaming.
func (d *Device) Buffers() [][]byte {
	return d.buffers
}

// Capability returns the device capability information including supported
// features, driver info, and device-specific capabilities.
// This information is queried during device initialization.
//
// The capability can be used to check for specific features:
//   - Video capture/output support
//   - Streaming I/O support
//   - Multi-planar format support
//   - Hardware codec support
func (d *Device) Capability() v4l2.Capability {
	return d.cap
}

// BufferType returns the buffer type for this device, which indicates whether
// the device is configured for video capture (BufTypeVideoCapture) or
// video output (BufTypeVideoOutput).
//
// This is determined automatically during device initialization based on
// the device's capabilities.
func (d *Device) BufferType() v4l2.BufType {
	return d.bufType
}

// BufferCount returns the number of buffers allocated for streaming.
// This value may differ from the requested count as the driver may
// adjust it based on hardware constraints.
//
// The actual count is finalized when Start() is called.
// Before streaming, this returns the requested count.
// After streaming starts, it returns the actual allocated count.
func (d *Device) BufferCount() v4l2.BufType {
	return d.config.bufSize
}

// MemIOType returns the memory I/O method used for frame transfer.
// Currently, only memory-mapped I/O (IOTypeMMAP) is supported, which provides
// efficient zero-copy frame access.
//
// Future versions may support additional I/O methods like DMA or user pointers.
func (d *Device) MemIOType() v4l2.IOType {
	return d.config.ioType
}

// GetFrames returns a read-only channel that delivers captured video frames
// with metadata. Each Frame includes the raw frame data, timestamp, sequence number,
// and buffer flags.
//
// This method selects the pooled-channel streaming mode. Once called, Frames(ctx)
// cannot be used on this device instance until Stop() is called.
//
// Users MUST call Frame.Release() when done processing to return the buffer to the pool.
func (d *Device) GetFrames() <-chan *Frame {
	if d.streamingMode.CompareAndSwap(0, 2) {
		// Successfully claimed GetFrames mode
	} else if d.streamingMode.Load() != 2 {
		panic("device: GetFrames() called while another streaming mode is active")
	}
	// Launch capture goroutine on first call after Start()
	if d.streaming.Load() && d.captureStarted.CompareAndSwap(false, true) {
		d.startFramesCapture()
	}
	return d.frames
}

// GetError returns a read-only channel that delivers streaming errors.
func (d *Device) GetError() <-chan error {
	return d.streamErr
}

// Start begins video streaming from the device. Only available in streaming I/O mode
// (the default). Returns an error if the device was opened with IOMethodReadWrite.
//
// This method allocates buffers, memory-maps them, and starts a background
// goroutine to handle frame capture.
//
// Parameters:
//   - ctx: Context for cancellation and timeout control
//
// The streaming process:
//  1. Allocates the requested number of buffers
//  2. Memory-maps buffers for zero-copy access
//  3. Enqueues all buffers to the driver
//  4. Starts the streaming I/O
//  5. Launches a goroutine to handle frame delivery
//
// Frames are delivered through Frames(ctx) or the channel returned by GetFrames().
// The stream continues until Stop() is called or the context is cancelled.
//
// Returns an error if:
//   - The context is already cancelled
//   - Streaming is already active
//   - Buffer allocation fails
//   - The device doesn't support streaming
//
// Example:
//
//	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
//	defer cancel()
//
//	if err := dev.Start(ctx); err != nil {
//	    log.Fatal(err)
//	}
//	defer dev.Stop()
//
//	for frame, err := range dev.Frames(ctx) {
//	    if err != nil {
//	        log.Fatal(err)
//	    }
//	    // Process frames until context timeout
//	}
func (d *Device) Start(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	if d.config.ioMethod == IOMethodReadWrite {
		return fmt.Errorf("device: Start() not supported in read/write IO mode; use Read() instead")
	}

	if !d.cap.IsStreamingSupported() {
		return fmt.Errorf("device: start stream: %w", v4l2.ErrorUnsupportedFeature)
	}

	if d.streaming.Load() || d.streamActive.Load() {
		return fmt.Errorf("device: stream already started")
	}

	d.streaming.Store(true)

	// allocate device buffers
	bufReq, err := v4l2.InitBuffers(d)
	if err != nil {
		d.streaming.Store(false)
		return fmt.Errorf("device: requested buffer type not be supported: %w", err)
	}

	d.config.bufSize = bufReq.Count
	d.requestedBuf = bufReq

	// set up buffers based on I/O type (single-planar or multi-planar)
	if v4l2.IsMultiPlanar(d.bufType) {
		if err := d.initMPlaneBuffers(); err != nil {
			d.streaming.Store(false)
			_ = d.releaseBuffers(true)
			return err
		}
	} else {
		switch d.config.ioType {
		case v4l2.IOTypeUserPtr:
			d.buffers = v4l2.AllocateUserBuffers(int(d.config.bufSize), d.config.pixFormat.SizeImage)
		case v4l2.IOTypeDMABuf:
			if len(d.dmabufFDs) == 0 {
				d.streaming.Store(false)
				_, _ = v4l2.ResetBuffers(d)
				return fmt.Errorf("device: DMA-BUF mode requires file descriptors via AddDMABufferFDs")
			}
			if len(d.dmabufFDs) < int(d.config.bufSize) {
				d.streaming.Store(false)
				_, _ = v4l2.ResetBuffers(d)
				return fmt.Errorf("device: DMA-BUF mode requires %d fds, got %d", d.config.bufSize, len(d.dmabufFDs))
			}
			// mmap the DMA-BUF fds so capture loops can read frame data
			d.buffers = make([][]byte, d.config.bufSize)
			for i := 0; i < int(d.config.bufSize); i++ {
				buf, err := sys.Mmap(int(d.dmabufFDs[i]), 0, int(d.config.pixFormat.SizeImage),
					sys.PROT_READ|sys.PROT_WRITE, sys.MAP_SHARED)
				if err != nil {
					d.streaming.Store(false)
					_ = d.releaseBuffers(true)
					return fmt.Errorf("device: mmap dmabuf fd %d: %w", d.dmabufFDs[i], err)
				}
				d.buffers[i] = buf
			}
		default: // IOTypeMMAP
			if d.buffers, err = v4l2.MapMemoryBuffers(d); err != nil {
				d.streaming.Store(false)
				_, _ = v4l2.ResetBuffers(d)
				return fmt.Errorf("device: make mapped buffers: %w", err)
			}
		}
	}

	d.outputQueued = 0
	d.outputStreamOn = false

	// For capture devices, pre-queue all empty buffers and start the stream immediately.
	// For output devices, buffers are queued with frame data via WriteFrame, which calls
	// StreamOn on the first queued frame.
	if d.bufType != v4l2.BufTypeVideoOutput && d.bufType != v4l2.BufTypeVideoOutputMPlane {
		for i := range d.config.bufSize {
			if err := d.queueBuffer(i); err != nil {
				d.streaming.Store(false)
				_ = d.releaseBuffers(true)
				return fmt.Errorf("device: buffer queueing: %w", err)
			}
		}

		// Start the V4L2 stream
		if err := v4l2.StreamOn(d); err != nil {
			d.streaming.Store(false)
			_ = d.releaseBuffers(true)
			return fmt.Errorf("device: stream on: %w", err)
		}
	}

	d.streamActive.Store(true)
	// Create capture done channel for synchronization with Stop()
	d.captureDone = make(chan struct{})
	d.captureStarted.Store(false)
	d.initCaptureLifecycle(ctx)

	return nil
}

func (d *Device) initCaptureLifecycle(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	d.captureStopped.Store(false)
	var stopOnce sync.Once
	triggerStop := func() {
		stopOnce.Do(func() {
			d.captureStopped.Store(true)
			if w := d.framesWake.Load(); w != nil {
				w.wake()
			}
		})
	}
	var unregister func() bool
	if ctx.Done() != nil {
		unregister = context.AfterFunc(ctx, triggerStop)
	}
	d.captureCancel = func() {
		if unregister != nil {
			unregister()
		}
		triggerStop()
	}
}

func (d *Device) initMPlaneBuffers() error {
	if d.numPlanes == 0 {
		d.numPlanes = 1
	}
	count := int(d.config.bufSize)
	d.buffersMPlane = make([][][]byte, count)
	d.buffers = make([][]byte, count)

	switch d.config.ioType {
	case v4l2.IOTypeUserPtr:
		for i := range count {
			planes := make([][]byte, d.numPlanes)
			for p := range d.numPlanes {
				var sz uint32
				if d.config.pixFormatMPlane != nil && int(p) < len(d.config.pixFormatMPlane.PlaneFmt) {
					sz = d.config.pixFormatMPlane.PlaneFmt[p].SizeImage
				}
				planes[p] = make([]byte, sz)
			}
			d.buffersMPlane[i] = planes
			d.buffers[i] = planes[0]
		}
	case v4l2.IOTypeDMABuf:
		if len(d.dmabufFDs) < count*int(d.numPlanes) {
			return fmt.Errorf("device: multi-planar DMA-BUF requires %d fds, got %d", count*int(d.numPlanes), len(d.dmabufFDs))
		}
		for i := range count {
			planes := make([][]byte, d.numPlanes)
			for p := range d.numPlanes {
				var sz uint32
				if d.config.pixFormatMPlane != nil && int(p) < len(d.config.pixFormatMPlane.PlaneFmt) {
					sz = d.config.pixFormatMPlane.PlaneFmt[p].SizeImage
				}
				fdIdx := i*int(d.numPlanes) + int(p)
				mapped, err := sys.Mmap(int(d.dmabufFDs[fdIdx]), 0, int(sz), sys.PROT_READ|sys.PROT_WRITE, sys.MAP_SHARED)
				if err != nil {
					d.buffersMPlane[i] = planes
					return fmt.Errorf("device: mmap mplane dmabuf fd %d: %w", d.dmabufFDs[fdIdx], err)
				}
				planes[p] = mapped
			}
			d.buffersMPlane[i] = planes
			d.buffers[i] = planes[0]
		}
	default: // IOTypeMMAP
		for i := range count {
			buf, err := v4l2.QueryBuffer(d.fd, d.bufType, d.config.ioType, uint32(i), d.numPlanes)
			if err != nil {
				return fmt.Errorf("device: query mplane buffer %d: %w", i, err)
			}
			planes := make([][]byte, len(buf.Planes))
			for p, pl := range buf.Planes {
				mapped, err := v4l2.MapMemoryBuffer(d.fd, int64(pl.Info.MemOffset), int(pl.Length))
				if err != nil {
					d.buffersMPlane[i] = planes
					return fmt.Errorf("device: map mplane buffer %d plane %d: %w", i, p, err)
				}
				planes[p] = mapped
			}
			d.buffersMPlane[i] = planes
			if len(planes) > 0 {
				d.buffers[i] = planes[0]
			}
		}
	}
	return nil
}

// queueBuffer enqueues buffer slot idx to the V4L2 driver according to the device's
// configured memory I/O type (MMAP, USERPTR, or DMABUF) and buffer type (single or multi-planar).
func (d *Device) queueBuffer(idx uint32) error {
	if d.testQueue != nil {
		return d.testQueue(idx)
	}
	if v4l2.IsMultiPlanar(d.bufType) {
		if d.numPlanes == 0 || d.numPlanes > v4l2.MaxPlanes {
			return fmt.Errorf("device: invalid plane count %d", d.numPlanes)
		}
		planes := d.planesScratch[:d.numPlanes]
		for p := range d.numPlanes {
			pl := v4l2.Plane{Length: uint32(len(d.buffersMPlane[idx][p]))}
			switch d.config.ioType {
			case v4l2.IOTypeUserPtr:
				if len(d.buffersMPlane[idx][p]) > 0 {
					pl.Info.UserPtr = uintptr(unsafe.Pointer(&d.buffersMPlane[idx][p][0]))
				}
			case v4l2.IOTypeDMABuf:
				pl.Info.FD = d.dmabufFDs[int(idx)*int(d.numPlanes)+int(p)]
			}
			planes[p] = pl
		}
		_, err := v4l2.QueueBufferWithInto(d.fd, v4l2.Buffer{
			Index:  idx,
			Type:   d.bufType,
			Memory: d.config.ioType,
			Planes: planes,
		}, planes)
		return err
	}

	switch d.config.ioType {
	case v4l2.IOTypeUserPtr:
		ptr := uintptr(unsafe.Pointer(&d.buffers[idx][0]))
		_, err := v4l2.QueueBufferUserPtr(d.fd, d.bufType, idx, ptr, uint32(len(d.buffers[idx])))
		return err
	case v4l2.IOTypeDMABuf:
		_, err := v4l2.QueueBufferDMABuf(d.fd, d.bufType, idx, d.dmabufFDs[idx], uint32(len(d.buffers[idx])))
		return err
	default:
		_, err := v4l2.QueueBuffer(d.fd, d.config.ioType, d.bufType, idx)
		return err
	}
}

// releaseBuffers unmaps memory-mapped buffers (MMAP/DMABuf) and optionally resets
// kernel buffer allocations. USERPTR buffers are Go-managed slices and must not be munmapped.
func (d *Device) releaseBuffers(resetDriver bool) error {
	var errs []error
	if len(d.buffersMPlane) > 0 {
		if d.config.ioType != v4l2.IOTypeUserPtr {
			for _, planes := range d.buffersMPlane {
				for _, slice := range planes {
					if slice != nil {
						if err := v4l2.UnmapMemoryBuffer(slice); err != nil {
							errs = append(errs, err)
						}
					}
				}
			}
		}
		d.buffersMPlane = nil
		d.buffers = nil
	} else if len(d.buffers) > 0 {
		switch d.config.ioType {
		case v4l2.IOTypeMMAP, 0:
			if err := v4l2.UnmapMemoryBuffers(d); err != nil {
				errs = append(errs, err)
			}
		case v4l2.IOTypeDMABuf:
			for _, buf := range d.buffers {
				if buf != nil {
					if err := sys.Munmap(buf); err != nil {
						errs = append(errs, fmt.Errorf("unmap dmabuf buffer: %w", err))
					}
				}
			}
		case v4l2.IOTypeUserPtr:
			// Application-allocated Go slices; released by GC.
		}
		d.buffers = nil
	}
	if resetDriver {
		if _, err := v4l2.ResetBuffers(d); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Stop halts video streaming and releases streaming resources. Only available in
// streaming I/O mode. Returns an error if the device was opened with IOMethodReadWrite.
// This method waits for the capture goroutine to exit, then unmaps buffers and stops the stream.
//
// The method ensures proper synchronization:
//  1. Cancels the active capture lifecycle and wakes any blocked poller
//  2. Waits for the capture goroutine to exit before unmapping buffers
//  3. Stops the device stream
//  4. Unmaps memory buffers and resets driver buffer allocations
//  5. Resets state for next Start()
//
// Safe to call multiple times - returns immediately if no stream or buffers are active.
// Should always be called when done streaming to free resources.
//
// Returns an error if buffer unmapping or stream stopping fails.
func (d *Device) Stop() error {
	if d.config.ioMethod == IOMethodReadWrite {
		return fmt.Errorf("device: Stop() not supported in read/write IO mode")
	}

	if !d.streaming.Load() && !d.streamActive.Load() && len(d.buffers) == 0 && d.captureDone == nil {
		return nil
	}

	// Signal goroutines to stop BEFORE waiting
	// This ensures they see streaming=false/captureStopped=true and wake immediately.
	d.streaming.Store(false)
	if d.captureCancel != nil {
		d.captureCancel()
		d.captureCancel = nil
	} else {
		d.captureStopped.Store(true)
		if w := d.framesWake.Load(); w != nil {
			w.wake()
		}
	}

	// Wait for capture goroutine to exit before unmapping buffers
	// This prevents segfaults from accessing unmapped memory.
	if d.captureStarted.Load() && d.captureDone != nil {
		<-d.captureDone
	}

	streamWasActive := d.streamActive.Swap(false)
	isOutput := d.bufType == v4l2.BufTypeVideoOutput || d.bufType == v4l2.BufTypeVideoOutputMPlane

	var errs []error
	if streamWasActive && (!isOutput || d.outputStreamOn) {
		if err := v4l2.StreamOff(d); err != nil {
			errs = append(errs, fmt.Errorf("device: stop: %w", err))
		}
	}
	d.outputQueued = 0
	d.outputStreamOn = false
	// Always unmap any mapped buffers even if StreamOff failed (e.g. device disconnect).
	if err := d.releaseBuffers(streamWasActive); err != nil {
		errs = append(errs, fmt.Errorf("device: stop: %w", err))
	}

	d.streamingMode.Store(0) // Reset mode to allow different API on next Start()
	d.captureStarted.Store(false)
	// Set channels to nil so they can be recreated on next Start()
	// The goroutine will close them before exiting
	d.frames = nil
	d.streamErr = nil
	d.captureDone = nil
	return errors.Join(errs...)
}

func (d *Device) supportsVideoIO() bool {
	return d.cap.IsVideoCaptureSupported() ||
		d.cap.IsVideoOutputSupported() ||
		d.cap.IsVideoCaptureMultiplanarSupported() ||
		d.cap.IsVideoOutputMultiplanerSupported()
}

func trySendError(ch chan<- error, err error) {
	if ch == nil || err == nil {
		return
	}
	select {
	case ch <- err:
	default:
	}
}
