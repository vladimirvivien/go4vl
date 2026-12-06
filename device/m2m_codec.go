package device

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

type codecEvent struct {
	isEOS       bool
	isResChange bool
}

// m2mBackend abstracts V4L2 M2M queue, format, event, and command operations
// so m2mCodec can run against real M2MSession hardware or deterministic fakes.
type m2mBackend interface {
	fd() uintptr
	cap() v4l2.Capability
	isMPlane() bool

	subscribeEvents() error
	unsubscribeEvents() error

	setupOutput(count uint32) (uint32, error)
	setupCapture(count uint32) (uint32, error)
	releaseOutput() error
	releaseCapture() error

	startOutput() error
	startCapture() error
	stopOutput() error
	stopCapture() error

	queueOutput(idx uint32, data []byte) error
	queueCapture(idx uint32) error
	dequeueOutput() (v4l2.Buffer, error)
	dequeueCapture() (v4l2.Buffer, []byte, error)

	pollEvent() (codecEvent, bool, error)
	sendStartCmd() error
	sendStopCmd() error
	sendFlushCmd() error

	configureCaptureFormat() (v4l2.PixFormat, error)
	getCaptureFormat() (v4l2.PixFormat, error)
	closeDevice() error
}

type v4l2M2MBackend struct {
	sess                 *v4l2.M2MSession
	isDecoder            bool
	desiredCaptureFormat v4l2.PixFormat

	outputPlanes  uint32
	capturePlanes uint32

	outPlanesScratch [v4l2.MaxPlanes]v4l2.Plane
	capPlanesScratch [v4l2.MaxPlanes]v4l2.Plane

	subEOS       bool
	subSrcChange bool
	fdClosed     bool
}

func newV4L2M2MBackend(sess *v4l2.M2MSession, isDecoder bool, desiredCaptureFormat v4l2.PixFormat, outPlanes, capPlanes uint32) *v4l2M2MBackend {
	return &v4l2M2MBackend{
		sess:                 sess,
		isDecoder:            isDecoder,
		desiredCaptureFormat: desiredCaptureFormat,
		outputPlanes:         outPlanes,
		capturePlanes:        capPlanes,
	}
}

func (b *v4l2M2MBackend) fd() uintptr {
	if b == nil || b.sess == nil {
		return 0
	}
	return b.sess.Fd()
}

func (b *v4l2M2MBackend) cap() v4l2.Capability {
	if b == nil || b.sess == nil {
		return v4l2.Capability{}
	}
	return b.sess.Capability()
}

func (b *v4l2M2MBackend) isMPlane() bool {
	if b == nil || b.sess == nil {
		return false
	}
	return b.sess.Capability().IsM2MMPlaneSupported()
}

func (b *v4l2M2MBackend) outputBufType() v4l2.BufType {
	if b.isMPlane() {
		return v4l2.BufTypeVideoOutputMPlane
	}
	return v4l2.BufTypeVideoOutput
}

func (b *v4l2M2MBackend) captureBufType() v4l2.BufType {
	if b.isMPlane() {
		return v4l2.BufTypeVideoCaptureMPlane
	}
	return v4l2.BufTypeVideoCapture
}

func (b *v4l2M2MBackend) subscribeEvents() error {
	fd := b.sess.Fd()
	var errs []error
	if err := v4l2.SubscribeEOSEvent(fd); err != nil {
		errs = append(errs, err)
	} else {
		b.subEOS = true
	}
	if b.isDecoder {
		if err := v4l2.SubscribeSourceChangeEvent(fd); err != nil {
			errs = append(errs, err)
		} else {
			b.subSrcChange = true
		}
	}
	return errors.Join(errs...)
}

func (b *v4l2M2MBackend) unsubscribeEvents() error {
	fd := b.sess.Fd()
	var errs []error
	if b.subSrcChange {
		if err := v4l2.UnsubscribeSourceChangeEvent(fd); err != nil {
			errs = append(errs, err)
		}
		b.subSrcChange = false
	}
	if b.subEOS {
		if err := v4l2.UnsubscribeEOSEvent(fd); err != nil {
			errs = append(errs, err)
		}
		b.subEOS = false
	}
	return errors.Join(errs...)
}

func (b *v4l2M2MBackend) setupOutput(count uint32) (uint32, error) {
	numPlanes := b.outputPlanes
	if b.isMPlane() && numPlanes == 0 {
		if mfmt, err := v4l2.GetPixFormatMPlane(b.sess.Fd(), v4l2.BufTypeVideoOutputMPlane); err == nil && mfmt.NumPlanes > 0 {
			numPlanes = uint32(mfmt.NumPlanes)
		} else {
			numPlanes = 1
		}
		b.outputPlanes = numPlanes
	}
	err := b.sess.SetupOutput(v4l2.M2MQueueConfig{
		BufType:   b.outputBufType(),
		Memory:    v4l2.IOTypeMMAP,
		Count:     count,
		NumPlanes: numPlanes,
	})
	if err != nil {
		return 0, err
	}
	return b.sess.Output.Count, nil
}

func (b *v4l2M2MBackend) setupCapture(count uint32) (uint32, error) {
	numPlanes := b.capturePlanes
	if b.isMPlane() && numPlanes == 0 {
		if mfmt, err := v4l2.GetPixFormatMPlane(b.sess.Fd(), v4l2.BufTypeVideoCaptureMPlane); err == nil && mfmt.NumPlanes > 0 {
			numPlanes = uint32(mfmt.NumPlanes)
		} else {
			numPlanes = 1
		}
		b.capturePlanes = numPlanes
	}
	err := b.sess.SetupCapture(v4l2.M2MQueueConfig{
		BufType:   b.captureBufType(),
		Memory:    v4l2.IOTypeMMAP,
		Count:     count,
		NumPlanes: numPlanes,
	})
	if err != nil {
		return 0, err
	}
	return b.sess.Capture.Count, nil
}

func (b *v4l2M2MBackend) releaseOutput() error {
	return releaseM2MQueue(b.sess.Fd(), &b.sess.Output)
}

func (b *v4l2M2MBackend) releaseCapture() error {
	return releaseM2MQueue(b.sess.Fd(), &b.sess.Capture)
}

func releaseM2MQueue(fd uintptr, q *v4l2.M2MQueue) error {
	var errs []error
	if len(q.Planes) > 0 {
		for _, bufPlanes := range q.Planes {
			for _, slice := range bufPlanes {
				if slice != nil {
					if err := v4l2.UnmapMemoryBuffer(slice); err != nil {
						errs = append(errs, err)
					}
				}
			}
		}
		q.Planes = nil
	}
	if q.BufType != 0 && q.Count > 0 {
		if _, err := v4l2.RequestBuffersForType(fd, q.BufType, q.Memory, 0); err != nil {
			errs = append(errs, err)
		}
		q.Count = 0
	}
	return errors.Join(errs...)
}

func (b *v4l2M2MBackend) startOutput() error {
	return b.sess.StartOutput()
}

func (b *v4l2M2MBackend) startCapture() error {
	return b.sess.StartCapture()
}

func (b *v4l2M2MBackend) stopOutput() error {
	return b.sess.StopOutput()
}

func (b *v4l2M2MBackend) stopCapture() error {
	return b.sess.StopCapture()
}

func (b *v4l2M2MBackend) queueOutput(idx uint32, data []byte) error {
	if int(idx) >= len(b.sess.Output.Planes) {
		return fmt.Errorf("output buffer index %d out of range", idx)
	}
	bufPlanes := b.sess.Output.Planes[idx]
	if len(bufPlanes) == 0 {
		return fmt.Errorf("output buffer %d has no mapped planes", idx)
	}

	if v4l2.IsMultiPlanar(b.sess.Output.BufType) {
		numPlanes := int(b.sess.Output.NumPlanes)
		if numPlanes == 0 || numPlanes > len(bufPlanes) || numPlanes > v4l2.MaxPlanes {
			return fmt.Errorf("invalid output plane count %d", numPlanes)
		}
		var totalCap int
		for p := range numPlanes {
			totalCap += len(bufPlanes[p])
		}
		if len(data) > totalCap {
			return fmt.Errorf("input size %d exceeds output queue buffer capacity %d", len(data), totalCap)
		}

		qPlanes := b.outPlanesScratch[:numPlanes]
		offset := 0
		for p := range numPlanes {
			dst := bufPlanes[p]
			var used int
			if offset < len(data) {
				used = len(data) - offset
				if used > len(dst) {
					used = len(dst)
				}
				copy(dst[:used], data[offset:offset+used])
				offset += used
			}
			qPlanes[p] = v4l2.Plane{
				BytesUsed: uint32(used),
				Length:    uint32(len(dst)),
			}
		}
		_, err := v4l2.QueueBufferWithInto(b.sess.Fd(), v4l2.Buffer{
			Index:  idx,
			Type:   b.sess.Output.BufType,
			Memory: b.sess.Output.Memory,
			Planes: qPlanes,
		}, qPlanes)
		return err
	}

	dst := bufPlanes[0]
	if len(data) > len(dst) {
		return fmt.Errorf("input size %d exceeds output buffer length %d", len(data), len(dst))
	}
	copy(dst, data)
	_, err := v4l2.QueueBufferOutput(b.sess.Fd(), b.sess.Output.Memory, idx, uint32(len(data)))
	return err
}

func (b *v4l2M2MBackend) queueCapture(idx uint32) error {
	if int(idx) >= len(b.sess.Capture.Planes) {
		return fmt.Errorf("capture buffer index %d out of range", idx)
	}
	bufPlanes := b.sess.Capture.Planes[idx]
	if v4l2.IsMultiPlanar(b.sess.Capture.BufType) {
		numPlanes := int(b.sess.Capture.NumPlanes)
		if numPlanes == 0 || numPlanes > len(bufPlanes) || numPlanes > v4l2.MaxPlanes {
			return fmt.Errorf("invalid capture plane count %d", numPlanes)
		}
		qPlanes := b.capPlanesScratch[:numPlanes]
		for p := range numPlanes {
			qPlanes[p] = v4l2.Plane{Length: uint32(len(bufPlanes[p]))}
		}
		_, err := v4l2.QueueBufferWithInto(b.sess.Fd(), v4l2.Buffer{
			Index:  idx,
			Type:   b.sess.Capture.BufType,
			Memory: b.sess.Capture.Memory,
			Planes: qPlanes,
		}, qPlanes)
		return err
	}
	_, err := v4l2.QueueBuffer(b.sess.Fd(), b.sess.Capture.Memory, b.sess.Capture.BufType, idx)
	return err
}

func (b *v4l2M2MBackend) dequeueOutput() (v4l2.Buffer, error) {
	if v4l2.IsMultiPlanar(b.sess.Output.BufType) {
		numPlanes := b.sess.Output.NumPlanes
		if numPlanes == 0 || numPlanes > v4l2.MaxPlanes {
			return v4l2.Buffer{}, fmt.Errorf("invalid output plane count %d", numPlanes)
		}
		return v4l2.DequeueBufferMPlaneInto(
			b.sess.Fd(),
			b.sess.Output.Memory,
			b.sess.Output.BufType,
			b.outPlanesScratch[:numPlanes],
		)
	}
	return v4l2.DequeueBuffer(b.sess.Fd(), b.sess.Output.Memory, b.sess.Output.BufType)
}

func (b *v4l2M2MBackend) dequeueCapture() (v4l2.Buffer, []byte, error) {
	var buf v4l2.Buffer
	var err error
	if v4l2.IsMultiPlanar(b.sess.Capture.BufType) {
		numPlanes := b.sess.Capture.NumPlanes
		if numPlanes == 0 || numPlanes > v4l2.MaxPlanes {
			return v4l2.Buffer{}, nil, fmt.Errorf("invalid capture plane count %d", numPlanes)
		}
		buf, err = v4l2.DequeueBufferMPlaneInto(
			b.sess.Fd(),
			b.sess.Capture.Memory,
			b.sess.Capture.BufType,
			b.capPlanesScratch[:numPlanes],
		)
	} else {
		buf, err = v4l2.DequeueBuffer(b.sess.Fd(), b.sess.Capture.Memory, b.sess.Capture.BufType)
	}
	if err != nil {
		return v4l2.Buffer{}, nil, err
	}

	if buf.Index >= uint32(len(b.sess.Capture.Planes)) {
		return buf, nil, nil
	}
	mappedPlanes := b.sess.Capture.Planes[buf.Index]

	if v4l2.IsMultiPlanar(b.sess.Capture.BufType) {
		n := len(buf.Planes)
		if n > len(mappedPlanes) {
			n = len(mappedPlanes)
		}
		var total int
		for p := range n {
			start, end := clampPlaneBounds(buf.Planes[p], len(mappedPlanes[p]))
			total += end - start
		}
		if total == 0 {
			return buf, nil, nil
		}
		out := make([]byte, total)
		off := 0
		for p := range n {
			start, end := clampPlaneBounds(buf.Planes[p], len(mappedPlanes[p]))
			if end > start {
				copy(out[off:], mappedPlanes[p][start:end])
				off += end - start
			}
		}
		return buf, out, nil
	}

	if len(mappedPlanes) == 0 || buf.BytesUsed == 0 {
		return buf, nil, nil
	}
	raw := mappedPlanes[0]
	n := int(buf.BytesUsed)
	if n > len(raw) {
		n = len(raw)
	}
	if n == 0 {
		return buf, nil, nil
	}
	out := make([]byte, n)
	copy(out, raw[:n])
	return buf, out, nil
}

func clampPlaneBounds(pl v4l2.Plane, rawLen int) (start, end int) {
	end = int(pl.BytesUsed)
	if end > rawLen {
		end = rawLen
	}
	start = int(pl.DataOffset)
	if start > end {
		start = end
	}
	return start, end
}

func (b *v4l2M2MBackend) pollEvent() (codecEvent, bool, error) {
	ev, err := v4l2.PollForEvent(b.sess.Fd())
	if err != nil || ev == nil {
		return codecEvent{}, false, err
	}
	return codecEvent{
		isEOS:       v4l2.IsEOSEvent(ev),
		isResChange: v4l2.IsResolutionChangeEvent(ev),
	}, true, nil
}

func (b *v4l2M2MBackend) sendStartCmd() error {
	if b.isDecoder {
		return v4l2.StartDecoder(b.sess.Fd())
	}
	return v4l2.StartEncoder(b.sess.Fd())
}

func (b *v4l2M2MBackend) sendStopCmd() error {
	if b.isDecoder {
		return v4l2.StopDecoder(b.sess.Fd())
	}
	return v4l2.StopEncoder(b.sess.Fd())
}

func (b *v4l2M2MBackend) sendFlushCmd() error {
	return v4l2.FlushDecoder(b.sess.Fd())
}

func (b *v4l2M2MBackend) configureCaptureFormat() (v4l2.PixFormat, error) {
	fmtCfg := b.desiredCaptureFormat
	if fmtCfg.PixelFormat == 0 {
		fmtCfg.PixelFormat = v4l2.PixelFmtNV12
	}
	// Some M2M decoder drivers reject 0x0 on CAPTURE S_FMT before headers are parsed;
	// seed width/height from current format when unspecified.
	if fmtCfg.Width == 0 || fmtCfg.Height == 0 {
		if cur, _, err := getM2MFormat(b.sess.Fd(), b.captureBufType()); err == nil {
			if fmtCfg.Width == 0 {
				fmtCfg.Width = cur.Width
			}
			if fmtCfg.Height == 0 {
				fmtCfg.Height = cur.Height
			}
		}
	}
	actual, planes, err := setM2MFormat(b.sess.Fd(), b.captureBufType(), fmtCfg)
	if err != nil {
		return v4l2.PixFormat{}, fmt.Errorf("set output format: %w", err)
	}
	if planes > 0 {
		b.capturePlanes = planes
	}
	return actual, nil
}

func (b *v4l2M2MBackend) getCaptureFormat() (v4l2.PixFormat, error) {
	actual, planes, err := getM2MFormat(b.sess.Fd(), b.captureBufType())
	if err != nil {
		return v4l2.PixFormat{}, err
	}
	if planes > 0 {
		b.capturePlanes = planes
	}
	return actual, nil
}

func (b *v4l2M2MBackend) closeDevice() error {
	if b.fdClosed || b.sess == nil {
		return nil
	}
	b.fdClosed = true
	return v4l2.CloseDevice(b.sess.Fd())
}

func pixFormatFromMPlane(mfmt v4l2.PixFormatMPlane) v4l2.PixFormat {
	numPlanes := int(mfmt.NumPlanes)
	if numPlanes > v4l2.MaxPlanes {
		numPlanes = v4l2.MaxPlanes
	}
	var totalSize uint32
	for i := range numPlanes {
		totalSize += mfmt.PlaneFmt[i].SizeImage
	}
	return v4l2.PixFormat{
		Width:        mfmt.Width,
		Height:       mfmt.Height,
		PixelFormat:  mfmt.PixelFormat,
		Field:        mfmt.Field,
		BytesPerLine: mfmt.PlaneFmt[0].BytesPerLine,
		SizeImage:    totalSize,
		Colorspace:   mfmt.Colorspace,
		Flags:        uint32(mfmt.Flags),
		YcbcrEnc:     uint32(mfmt.YcbcrEnc),
		HSVEnc:       uint32(mfmt.HSVEnc),
		Quantization: uint32(mfmt.Quantization),
		XferFunc:     uint32(mfmt.XferFunc),
	}
}

func mplaneFromPixFormat(pix v4l2.PixFormat) v4l2.PixFormatMPlane {
	return v4l2.PixFormatMPlane{
		Width:        pix.Width,
		Height:       pix.Height,
		PixelFormat:  pix.PixelFormat,
		Field:        pix.Field,
		Colorspace:   pix.Colorspace,
		NumPlanes:    1,
		Flags:        uint8(pix.Flags),
		YcbcrEnc:     uint8(pix.YcbcrEnc),
		HSVEnc:       uint8(pix.HSVEnc),
		Quantization: uint8(pix.Quantization),
		XferFunc:     uint8(pix.XferFunc),
		PlaneFmt: [v4l2.MaxPlanes]v4l2.PlanePixFormat{
			{
				SizeImage:    pix.SizeImage,
				BytesPerLine: pix.BytesPerLine,
			},
		},
	}
}

func getM2MFormat(fd uintptr, bufType v4l2.BufType) (v4l2.PixFormat, uint32, error) {
	if v4l2.IsMultiPlanar(bufType) {
		mfmt, err := v4l2.GetPixFormatMPlane(fd, bufType)
		if err != nil {
			return v4l2.PixFormat{}, 0, err
		}
		return pixFormatFromMPlane(mfmt), uint32(mfmt.NumPlanes), nil
	}
	var pix v4l2.PixFormat
	var err error
	if bufType == v4l2.BufTypeVideoOutput {
		pix, err = v4l2.GetPixFormatOutput(fd)
	} else {
		pix, err = v4l2.GetPixFormatCapture(fd)
	}
	if err != nil {
		return v4l2.PixFormat{}, 0, err
	}
	return pix, 1, nil
}

func setM2MFormat(fd uintptr, bufType v4l2.BufType, pix v4l2.PixFormat) (v4l2.PixFormat, uint32, error) {
	if v4l2.IsMultiPlanar(bufType) {
		mfmt, err := v4l2.SetPixFormatMPlane(fd, bufType, mplaneFromPixFormat(pix))
		if err != nil {
			return v4l2.PixFormat{}, 0, err
		}
		return pixFormatFromMPlane(mfmt), uint32(mfmt.NumPlanes), nil
	}
	if bufType == v4l2.BufTypeVideoOutput {
		if err := v4l2.SetPixFormatOutput(fd, pix); err != nil {
			return v4l2.PixFormat{}, 0, err
		}
		actual, err := v4l2.GetPixFormatOutput(fd)
		if err != nil {
			return v4l2.PixFormat{}, 0, err
		}
		return actual, 1, nil
	}
	if err := v4l2.SetPixFormatCapture(fd, pix); err != nil {
		return v4l2.PixFormat{}, 0, err
	}
	actual, err := v4l2.GetPixFormatCapture(fd)
	if err != nil {
		return v4l2.PixFormat{}, 0, err
	}
	return actual, 1, nil
}

type m2mCodec struct {
	path         string
	backend      m2mBackend
	stateMachine *v4l2.CodecStateMachine
	isDecoder    bool

	formatMu     sync.RWMutex
	inputFormat  v4l2.PixFormat
	outputFormat v4l2.PixFormat

	desiredInputBufCount  uint32
	desiredOutputBufCount uint32

	chanMu        sync.RWMutex
	inputChan     chan []byte
	outputChan    chan []byte
	errorChan     chan error
	resChangeChan chan ResolutionChange

	mu                 sync.Mutex
	streaming          atomic.Bool
	draining           atomic.Bool
	resourcesAllocated bool
	closed             bool

	stopCh        chan struct{}
	stopOnce      sync.Once
	drainCh       chan struct{}
	drainOnce     sync.Once
	triggerStop   func()
	unregisterCtx func() bool
	wake          *wakeHandle
	wg            sync.WaitGroup
	testPoll      func(fds []sys.PollFd) (int, error)
}

func (c *m2mCodec) getInputFormat() v4l2.PixFormat {
	c.formatMu.RLock()
	defer c.formatMu.RUnlock()
	return c.inputFormat
}

func (c *m2mCodec) getOutputFormat() v4l2.PixFormat {
	c.formatMu.RLock()
	defer c.formatMu.RUnlock()
	return c.outputFormat
}

func (c *m2mCodec) setOutputFormat(f v4l2.PixFormat) {
	c.formatMu.Lock()
	c.outputFormat = f
	c.formatMu.Unlock()
}

func (c *m2mCodec) getInput() chan<- []byte {
	c.chanMu.RLock()
	defer c.chanMu.RUnlock()
	return c.inputChan
}

func (c *m2mCodec) getOutput() <-chan []byte {
	c.chanMu.RLock()
	defer c.chanMu.RUnlock()
	return c.outputChan
}

func (c *m2mCodec) getError() <-chan error {
	c.chanMu.RLock()
	defer c.chanMu.RUnlock()
	return c.errorChan
}

func (c *m2mCodec) getResolutionChanges() <-chan ResolutionChange {
	c.chanMu.RLock()
	defer c.chanMu.RUnlock()
	return c.resChangeChan
}

func (c *m2mCodec) start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	prefix := "encoder start"
	if c.isDecoder {
		prefix = "decoder start"
	}

	if c.closed {
		return fmt.Errorf("%s: codec closed", prefix)
	}
	if c.streaming.Load() || c.resourcesAllocated {
		return fmt.Errorf("%s: already streaming", prefix)
	}

	if c.stateMachine.GetState() == v4l2.CodecStateStopped {
		if err := c.stateMachine.Reset(); err != nil {
			return fmt.Errorf("%s: %w", prefix, err)
		}
	}

	started := false
	defer func() {
		if !started {
			_ = c.teardownResources()
		}
	}()

	// Best-effort event subscription (some drivers do not support all events).
	_ = c.backend.subscribeEvents()

	inCount, err := c.backend.setupOutput(c.desiredInputBufCount)
	if err != nil {
		return fmt.Errorf("%s: request input buffers: %w", prefix, err)
	}
	if inCount == 0 {
		return fmt.Errorf("%s: driver allocated 0 input buffers", prefix)
	}

	if c.isDecoder {
		outFmt, err := c.backend.configureCaptureFormat()
		if err != nil {
			return fmt.Errorf("%s: %w", prefix, err)
		}
		c.setOutputFormat(outFmt)
	}

	outCount, err := c.backend.setupCapture(c.desiredOutputBufCount)
	if err != nil {
		return fmt.Errorf("%s: request output buffers: %w", prefix, err)
	}
	if outCount == 0 {
		return fmt.Errorf("%s: driver allocated 0 output buffers", prefix)
	}

	for i := uint32(0); i < outCount; i++ {
		if err := c.backend.queueCapture(i); err != nil {
			return fmt.Errorf("%s: queue output buffer %d: %w", prefix, i, err)
		}
	}

	wake, err := newWakeHandle()
	if err != nil {
		return fmt.Errorf("%s: wake handle: %w", prefix, err)
	}
	c.wake = wake

	if err := c.backend.startOutput(); err != nil {
		return fmt.Errorf("%s: stream on input: %w", prefix, err)
	}
	if err := c.backend.startCapture(); err != nil {
		return fmt.Errorf("%s: stream on output: %w", prefix, err)
	}

	// Best-effort start command; some drivers begin on STREAMON implicitly.
	_ = c.backend.sendStartCmd()

	if err := c.stateMachine.Start(); err != nil {
		return fmt.Errorf("%s: %w", prefix, err)
	}

	inputChan := make(chan []byte, inCount)
	outputChan := make(chan []byte, outCount)
	errorChan := make(chan error, 8)
	var resChangeChan chan ResolutionChange
	if c.isDecoder {
		resChangeChan = make(chan ResolutionChange, 4)
	}

	c.chanMu.Lock()
	c.inputChan = inputChan
	c.outputChan = outputChan
	c.errorChan = errorChan
	c.resChangeChan = resChangeChan
	c.chanMu.Unlock()

	stopCh := make(chan struct{})
	drainCh := make(chan struct{})
	c.stopCh = stopCh
	c.stopOnce = sync.Once{}
	c.drainCh = drainCh
	c.drainOnce = sync.Once{}
	c.draining.Store(false)

	triggerStop := func() {
		c.stopOnce.Do(func() {
			c.streaming.Store(false)
			close(stopCh)
			wake.wake()
		})
	}
	c.triggerStop = triggerStop
	c.unregisterCtx = context.AfterFunc(ctx, triggerStop)

	c.streaming.Store(true)
	c.resourcesAllocated = true
	started = true

	var (
		stagedMu    sync.Mutex
		stagedData  []byte
		hasStaged   bool
		inputClosed bool
	)
	pumpCanRead := make(chan struct{}, 1)
	pumpCanRead <- struct{}{}

	c.wg.Add(2)
	go c.runInputPump(inputChan, stopCh, drainCh, wake, pumpCanRead, &stagedMu, &stagedData, &hasStaged, &inputClosed)
	go c.runPollLoop(outputChan, errorChan, resChangeChan, stopCh, triggerStop, wake, pumpCanRead, &stagedMu, &stagedData, &hasStaged, &inputClosed, inCount, outCount)

	return nil
}

func isStopRequested(stopCh <-chan struct{}) bool {
	select {
	case <-stopCh:
		return true
	default:
		return false
	}
}

func (c *m2mCodec) runInputPump(
	inputChan <-chan []byte,
	stopCh <-chan struct{},
	drainCh <-chan struct{},
	wake *wakeHandle,
	pumpCanRead <-chan struct{},
	stagedMu *sync.Mutex,
	stagedData *[]byte,
	hasStaged *bool,
	inputClosed *bool,
) {
	defer c.wg.Done()

	stage := func(data []byte, ok bool) bool {
		stagedMu.Lock()
		if !ok {
			*inputClosed = true
			stagedMu.Unlock()
			wake.wake()
			return false
		}
		*stagedData = data
		*hasStaged = true
		stagedMu.Unlock()
		wake.wake()
		return true
	}

	flushDrain := func() {
		for {
			select {
			case <-stopCh:
				return
			case data, ok := <-inputChan:
				if !stage(data, ok) {
					return
				}
				select {
				case <-stopCh:
					return
				case <-pumpCanRead:
				}
			default:
				stage(nil, false)
				return
			}
		}
	}

	for {
		select {
		case <-stopCh:
			return
		case <-pumpCanRead:
		}

		select {
		case <-stopCh:
			return
		case <-drainCh:
			flushDrain()
			return
		case data, ok := <-inputChan:
			if !stage(data, ok) {
				return
			}
		}
	}
}

func (c *m2mCodec) runPollLoop(
	outputChan chan []byte,
	errorChan chan error,
	resChangeChan chan ResolutionChange,
	stopCh <-chan struct{},
	triggerStop func(),
	wake *wakeHandle,
	pumpCanRead chan<- struct{},
	stagedMu *sync.Mutex,
	stagedData *[]byte,
	hasStaged *bool,
	inputClosed *bool,
	inCount uint32,
	outCount uint32,
) {
	defer func() {
		c.streaming.Store(false)
		if triggerStop != nil {
			triggerStop()
		}
		if resChangeChan != nil {
			close(resChangeChan)
		}
		close(outputChan)
		close(errorChan)
		c.wg.Done()
	}()

	// Rotate free OUTPUT buffer indices in FIFO order so multi-buffer drivers
	// exercise every slot evenly.
	freeRing := make([]uint32, inCount)
	for i := range freeRing {
		freeRing[i] = uint32(i)
	}
	freeHead := 0
	freeTail := 0
	freeCount := int(inCount)

	pushFreeInput := func(idx uint32) {
		if freeCount < len(freeRing) {
			freeRing[freeTail] = idx
			freeTail = (freeTail + 1) % len(freeRing)
			freeCount++
		}
	}
	popFreeInput := func() uint32 {
		idx := freeRing[freeHead]
		freeHead = (freeHead + 1) % len(freeRing)
		freeCount--
		return idx
	}

	queuedInputs := 0
	queuedCaptures := int(outCount)
	capturePausedForSrcChange := false

	fd := c.backend.fd()
	pollFDs := [2]sys.PollFd{
		{Fd: int32(fd)},
		{Fd: int32(wake.fd), Events: sys.POLLIN},
	}

	for {
		if isStopRequested(stopCh) {
			return
		}

		// Feed staged inputs into free OUTPUT buffers or trigger EOS drain when input closed.
		for !c.draining.Load() {
			stagedMu.Lock()
			if *hasStaged {
				if freeCount == 0 {
					stagedMu.Unlock()
					break
				}
				data := *stagedData
				*stagedData = nil
				*hasStaged = false
				stagedMu.Unlock()

				select {
				case pumpCanRead <- struct{}{}:
				default:
				}

				idx := popFreeInput()
				if err := c.backend.queueOutput(idx, data); err != nil {
					pushFreeInput(idx)
					trySendError(errorChan, fmt.Errorf("queue input buffer: %w", err))
					continue
				}
				queuedInputs++
				continue
			}

			if *inputClosed {
				stagedMu.Unlock()
				if err := c.initiateDrain(); err != nil {
					trySendError(errorChan, err)
					return
				}
				break
			}
			stagedMu.Unlock()
			break
		}

		if isStopRequested(stopCh) {
			return
		}

		events := int16(sys.POLLPRI)
		if !capturePausedForSrcChange {
			events |= sys.POLLIN
		}
		// Only watch POLLOUT while at least one OUTPUT buffer is queued with the driver;
		// v4l2_m2m_poll reports POLLOUT whenever the OUTPUT queue can accept a buffer,
		// so watching POLLOUT with an empty OUTPUT queue would busy-spin.
		if queuedInputs > 0 {
			events |= sys.POLLOUT
		}
		pollFDs[0].Events = events
		pollFDs[0].Revents = 0
		pollFDs[1].Revents = 0

		var (
			n   int
			err error
		)
		if c.testPoll != nil {
			n, err = c.testPoll(pollFDs[:])
		} else {
			n, err = sys.Poll(pollFDs[:], -1)
		}
		if err != nil {
			if errors.Is(err, sys.EINTR) {
				continue
			}
			if isStopRequested(stopCh) {
				return
			}
			trySendError(errorChan, fmt.Errorf("codec poll: %w", err))
			return
		}

		if pollFDs[1].Revents != 0 {
			wake.drain()
		}
		if isStopRequested(stopCh) {
			return
		}
		if n == 0 || pollFDs[0].Revents == 0 {
			continue
		}

		revents := pollFDs[0].Revents

		if revents&sys.POLLPRI != 0 {
			done, nextQueuedCaptures, paused, err := c.handleEvents(outputChan, resChangeChan, stopCh, queuedCaptures)
			queuedCaptures = nextQueuedCaptures
			capturePausedForSrcChange = paused
			if err != nil {
				trySendError(errorChan, err)
				return
			}
			if done || isStopRequested(stopCh) {
				return
			}
		}

		if revents&sys.POLLOUT != 0 || (queuedInputs > 0 && freeCount == 0) {
			for queuedInputs > 0 {
				buf, derr := c.backend.dequeueOutput()
				if derr != nil {
					if v4l2.IsTemporaryError(derr) {
						break
					}
					if isStopRequested(stopCh) {
						return
					}
					trySendError(errorChan, fmt.Errorf("dequeue input buffer: %w", derr))
					return
				}
				pushFreeInput(buf.Index)
				queuedInputs--
			}
		}

		if !capturePausedForSrcChange && revents&sys.POLLIN != 0 {
			for {
				buf, outData, derr := c.backend.dequeueCapture()
				if derr != nil {
					if v4l2.IsTemporaryError(derr) {
						break
					}
					if errors.Is(derr, sys.EPIPE) {
						if c.draining.Load() {
							_ = c.stateMachine.CompleteDrain()
							c.stateMachine.NotifyEOS()
							return
						}
						capturePausedForSrcChange = true
						break
					}
					if isStopRequested(stopCh) {
						return
					}
					trySendError(errorChan, fmt.Errorf("dequeue output buffer: %w", derr))
					return
				}

				if queuedCaptures > 0 {
					queuedCaptures--
				}

				if len(outData) > 0 {
					select {
					case outputChan <- outData:
					case <-stopCh:
						return
					}
				}

				if buf.Flags&v4l2.BufFlagLast != 0 {
					if c.draining.Load() {
						_ = c.stateMachine.CompleteDrain()
						c.stateMachine.NotifyEOS()
						return
					}
					// Dynamic source change signaled via LAST buffer; wait for SOURCE_CHANGE event.
					capturePausedForSrcChange = true
					break
				}

				if isStopRequested(stopCh) {
					return
				}
				if qerr := c.backend.queueCapture(buf.Index); qerr != nil {
					if isStopRequested(stopCh) {
						return
					}
					trySendError(errorChan, fmt.Errorf("requeue output buffer: %w", qerr))
					return
				}
				queuedCaptures++
			}
		}

		if revents&(sys.POLLERR|sys.POLLHUP|sys.POLLNVAL) != 0 && revents&(sys.POLLIN|sys.POLLOUT|sys.POLLPRI) == 0 {
			if c.draining.Load() {
				_ = c.stateMachine.CompleteDrain()
				c.stateMachine.NotifyEOS()
				return
			}
			trySendError(errorChan, fmt.Errorf("codec poll error event 0x%x", revents))
			return
		}
	}
}

func (c *m2mCodec) handleEvents(
	outputChan chan []byte,
	resChangeChan chan ResolutionChange,
	stopCh <-chan struct{},
	queuedCaptures int,
) (done bool, nextQueuedCaptures int, capturePaused bool, err error) {
	nextQueuedCaptures = queuedCaptures

	for {
		ev, hasEv, perr := c.backend.pollEvent()
		if perr != nil {
			return false, nextQueuedCaptures, capturePaused, fmt.Errorf("poll event: %w", perr)
		}
		if !hasEv {
			return false, nextQueuedCaptures, capturePaused, nil
		}

		if c.isDecoder && ev.isResChange {
			var stopped bool
			nextQueuedCaptures, stopped = c.drainCaptureBeforeRealloc(outputChan, stopCh, nextQueuedCaptures)
			if stopped {
				return true, nextQueuedCaptures, capturePaused, nil
			}

			newFmt, ferr := c.backend.getCaptureFormat()
			if ferr != nil {
				return false, nextQueuedCaptures, capturePaused, fmt.Errorf("get new format after resolution change: %w", ferr)
			}
			c.setOutputFormat(newFmt)
			c.stateMachine.NotifyResolutionChange(newFmt.Width, newFmt.Height, newFmt.PixelFormat)
			if resChangeChan != nil {
				select {
				case resChangeChan <- ResolutionChange{
					Width:       newFmt.Width,
					Height:      newFmt.Height,
					PixelFormat: newFmt.PixelFormat,
				}:
				default:
				}
			}

			if serr := c.backend.stopCapture(); serr != nil {
				return false, nextQueuedCaptures, capturePaused, fmt.Errorf("stop capture for resolution change: %w", serr)
			}
			if rerr := c.backend.releaseCapture(); rerr != nil {
				return false, nextQueuedCaptures, capturePaused, fmt.Errorf("release capture for resolution change: %w", rerr)
			}
			newOutCount, serr := c.backend.setupCapture(c.desiredOutputBufCount)
			if serr != nil {
				return false, 0, capturePaused, fmt.Errorf("reallocate capture buffers: %w", serr)
			}
			for i := uint32(0); i < newOutCount; i++ {
				if qerr := c.backend.queueCapture(i); qerr != nil {
					return false, int(i), capturePaused, fmt.Errorf("requeue capture buffer %d: %w", i, qerr)
				}
			}
			if serr := c.backend.startCapture(); serr != nil {
				return false, int(newOutCount), capturePaused, fmt.Errorf("restart capture after resolution change: %w", serr)
			}
			nextQueuedCaptures = int(newOutCount)
			capturePaused = false
			continue
		}

		if ev.isEOS {
			var stopped bool
			nextQueuedCaptures, stopped = c.drainCaptureBeforeRealloc(outputChan, stopCh, nextQueuedCaptures)
			if stopped {
				return true, nextQueuedCaptures, capturePaused, nil
			}
			if c.draining.Load() {
				_ = c.stateMachine.CompleteDrain()
			}
			c.stateMachine.NotifyEOS()
			return true, nextQueuedCaptures, capturePaused, nil
		}
	}
}

func (c *m2mCodec) drainCaptureBeforeRealloc(outputChan chan []byte, stopCh <-chan struct{}, queuedCaptures int) (int, bool) {
	for queuedCaptures > 0 {
		buf, outData, derr := c.backend.dequeueCapture()
		if derr != nil {
			break
		}
		queuedCaptures--
		if len(outData) > 0 {
			select {
			case outputChan <- outData:
			case <-stopCh:
				return queuedCaptures, true
			}
		}
		if buf.Flags&v4l2.BufFlagLast != 0 {
			break
		}
	}
	return queuedCaptures, false
}

func (c *m2mCodec) initiateDrain() error {
	if !c.draining.CompareAndSwap(false, true) {
		return nil
	}
	if err := c.stateMachine.StartDrain(); err != nil {
		c.draining.Store(false)
		return err
	}
	if err := c.backend.sendStopCmd(); err != nil {
		c.draining.Store(false)
		return fmt.Errorf("codec drain: %w", err)
	}
	return nil
}

func (c *m2mCodec) drain() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.streaming.Load() {
		return nil
	}
	c.drainOnce.Do(func() {
		if c.drainCh != nil {
			close(c.drainCh)
		}
	})
	if c.wake != nil {
		c.wake.wake()
	}
	return nil
}

func (c *m2mCodec) flush() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.streaming.Load() {
		return nil
	}
	if err := c.stateMachine.StartFlush(); err != nil {
		return err
	}
	if err := c.backend.sendFlushCmd(); err != nil {
		return fmt.Errorf("decoder flush: %w", err)
	}
	if err := c.stateMachine.CompleteFlush(); err != nil {
		return err
	}
	if c.wake != nil {
		c.wake.wake()
	}
	return nil
}

func (c *m2mCodec) stop() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.resourcesAllocated && !c.streaming.Load() {
		return nil
	}

	if c.unregisterCtx != nil {
		c.unregisterCtx()
		c.unregisterCtx = nil
	}
	if c.triggerStop != nil {
		c.triggerStop()
	}

	// Join worker goroutines completely before stopping hardware streams or unmapping buffers.
	c.wg.Wait()

	err := c.teardownResources()
	c.resourcesAllocated = false
	c.draining.Store(false)

	switch c.stateMachine.GetState() {
	case v4l2.CodecStateStreaming, v4l2.CodecStatePaused, v4l2.CodecStateDraining, v4l2.CodecStateFlushing:
		_ = c.stateMachine.Stop()
	}

	return err
}

func (c *m2mCodec) teardownResources() error {
	var errs []error
	if err := c.backend.stopCapture(); err != nil {
		errs = append(errs, err)
	}
	if err := c.backend.stopOutput(); err != nil {
		errs = append(errs, err)
	}
	if err := c.backend.unsubscribeEvents(); err != nil {
		errs = append(errs, err)
	}
	if err := c.backend.releaseCapture(); err != nil {
		errs = append(errs, err)
	}
	if err := c.backend.releaseOutput(); err != nil {
		errs = append(errs, err)
	}
	if c.wake != nil {
		c.wake.close()
		c.wake = nil
	}
	return errors.Join(errs...)
}

func (c *m2mCodec) close() error {
	stopErr := c.stop()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return stopErr
	}
	c.closed = true

	if c.stateMachine.GetState() != v4l2.CodecStateUninitialized {
		_ = c.stateMachine.Uninitialize()
	}
	closeErr := c.backend.closeDevice()
	return errors.Join(stopErr, closeErr)
}

func applyEncoderControls(fd uintptr, cfg EncoderConfig) {
	if cfg.Bitrate > 0 {
		ctrls := v4l2.NewExtControls()
		ctrls.AddValue(v4l2.CtrlMPEGVideoBitrate, int32(cfg.Bitrate))
		_ = v4l2.SetExtControls(fd, ctrls)
	}
	if cfg.GOPSize > 0 {
		ctrls := v4l2.NewExtControls()
		ctrls.AddValue(v4l2.CtrlMPEGVideoGOPSize, int32(cfg.GOPSize))
		_ = v4l2.SetExtControls(fd, ctrls)
	}
}
