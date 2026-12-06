package device

import (
	"errors"
	"fmt"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

// startFramesCapture launches the streaming capture loop for GetFrames().
// It polls the device synchronously alongside an internal eventfd wake handle
// and copies frames into pooled Frame buffers (single-planar and MPLANE).
// Buffer queueing and StreamOn must have been completed by Start() before calling this.
func (d *Device) startFramesCapture() {
	if d.frames == nil {
		d.frames = make(chan *Frame, d.config.bufSize)
	}
	if d.streamErr == nil {
		d.streamErr = make(chan error, 1)
	}
	if d.captureDone == nil {
		d.captureDone = make(chan struct{})
	}

	frames := d.frames
	streamErr := d.streamErr
	captureDone := d.captureDone
	pool := d.framePool
	if pool == nil {
		pool = defaultFramePool
	}

	go func() {
		defer close(captureDone)
		defer close(frames)
		defer close(streamErr)
		defer func() {
			d.streaming.Store(false)
			d.streamingMode.Store(0)
		}()

		fd := d.Fd()
		ioMemType := d.MemIOType()
		bufType := d.BufferType()
		isMPlane := v4l2.IsMultiPlanar(bufType)

		if isMPlane && (d.numPlanes == 0 || d.numPlanes > v4l2.MaxPlanes) {
			trySendError(streamErr, fmt.Errorf("device: GetFrames() invalid plane count %d", d.numPlanes))
			return
		}
		if !d.streaming.Load() || d.captureStopped.Load() {
			return
		}

		w, err := newWakeHandle()
		if err != nil {
			trySendError(streamErr, fmt.Errorf("device: frames wake handle: %w", err))
			return
		}
		d.framesWake.Store(w)
		defer func() {
			d.framesWake.CompareAndSwap(w, nil)
			w.close()
		}()

		// Check stop flags after publishing wake handle so concurrent Stop()/cancel
		// cannot miss waking this loop.
		if !d.streaming.Load() || d.captureStopped.Load() {
			return
		}

		pollFDs := [2]sys.PollFd{
			{Fd: int32(fd), Events: sys.POLLIN},
			{Fd: int32(w.fd), Events: sys.POLLIN},
		}

		for {
			if !d.streaming.Load() || d.captureStopped.Load() {
				return
			}

			pollFDs[0].Revents = 0
			pollFDs[1].Revents = 0
			n, err := sys.Poll(pollFDs[:], -1)
			if err != nil {
				if errors.Is(err, sys.EINTR) {
					continue
				}
				if !d.streaming.Load() || d.captureStopped.Load() {
					return
				}
				trySendError(streamErr, fmt.Errorf("device: stream loop poll: %w", err))
				return
			}
			if !d.streaming.Load() || d.captureStopped.Load() {
				return
			}
			if pollFDs[1].Revents != 0 {
				w.drain()
				if !d.streaming.Load() || d.captureStopped.Load() {
					return
				}
			}
			if n == 0 || pollFDs[0].Revents == 0 {
				continue
			}

			ev := v4l2.PollEvent(uint16(pollFDs[0].Revents))
			if ev&(v4l2.PollErr|v4l2.PollHup|v4l2.PollNVal) != 0 && ev&v4l2.PollIn == 0 {
				trySendError(streamErr, fmt.Errorf("device: stream loop poll error event 0x%x", ev))
				return
			}

			var buff v4l2.Buffer
			switch {
			case d.testDequeue != nil:
				var dstPlanes []v4l2.Plane
				if isMPlane {
					dstPlanes = d.planesScratch[:d.numPlanes]
				}
				buff, err = d.testDequeue(bufType, dstPlanes)
			case isMPlane:
				buff, err = v4l2.DequeueBufferMPlaneInto(fd, ioMemType, bufType, d.planesScratch[:d.numPlanes])
			default:
				buff, err = v4l2.DequeueBuffer(fd, ioMemType, bufType)
			}
			if err != nil {
				if errors.Is(err, sys.EAGAIN) {
					continue
				}
				trySendError(streamErr, fmt.Errorf("device: stream loop dequeue: %w", err))
				return
			}

			if !d.streaming.Load() || d.captureStopped.Load() {
				return
			}

			isMapped := (ioMemType == v4l2.IOTypeUserPtr) || (buff.Flags&v4l2.BufFlagMapped != 0)
			hasError := buff.Flags&v4l2.BufFlagError != 0

			if isMPlane {
				if buff.Index >= uint32(len(d.buffersMPlane)) || len(d.buffersMPlane[buff.Index]) == 0 {
					return
				}
				mappedPlanes := d.buffersMPlane[buff.Index]
				planeCount := len(buff.Planes)
				if planeCount > len(mappedPlanes) {
					planeCount = len(mappedPlanes)
				}
				var totalBytes uint32
				for p := range planeCount {
					start, end := clampPlaneBounds(buff.Planes[p], len(mappedPlanes[p]))
					totalBytes += uint32(end - start)
				}

				switch {
				case isMapped && !hasError && totalBytes > 0:
					pb := pool.GetBuffer(totalBytes)
					poolBuf := pb.Bytes()
					planes := make([][]byte, planeCount)
					off := 0
					for p := range planeCount {
						start, end := clampPlaneBounds(buff.Planes[p], len(mappedPlanes[p]))
						sz := end - start
						if sz > 0 {
							copy(poolBuf[off:off+sz], mappedPlanes[p][start:end])
						}
						planes[p] = poolBuf[off : off+sz : off+sz]
						off += sz
					}
					var data []byte
					if len(planes) > 0 {
						data = planes[0]
					}
					frameObj := &Frame{
						Data:      data,
						Planes:    planes,
						Timestamp: v4l2.BufferTimestamp(buff.Timestamp, buff.Flags, d.config.timestampMode),
						Sequence:  buff.Sequence,
						Flags:     buff.Flags,
						Index:     buff.Index,
						pool:      pool,
						pooled:    pb,
					}
					deliverFrame(frames, streamErr, frameObj, totalBytes)

				case hasError:
					trySendError(streamErr, fmt.Errorf("device: buffer error flag: index=%d flags=0x%x", buff.Index, buff.Flags))
				}
			} else {
				if buff.Index >= uint32(len(d.buffers)) || d.buffers[buff.Index] == nil {
					return
				}
				raw := d.buffers[buff.Index]
				bytesUsed := buff.BytesUsed
				if int(bytesUsed) > len(raw) {
					bytesUsed = uint32(len(raw))
				}

				switch {
				case isMapped && !hasError && bytesUsed > 0:
					pb := pool.GetBuffer(bytesUsed)
					poolBuf := pb.Bytes()
					copy(poolBuf, raw[:bytesUsed])
					frameObj := &Frame{
						Data:      poolBuf,
						Timestamp: v4l2.BufferTimestamp(buff.Timestamp, buff.Flags, d.config.timestampMode),
						Sequence:  buff.Sequence,
						Flags:     buff.Flags,
						Index:     buff.Index,
						pool:      pool,
						pooled:    pb,
					}
					deliverFrame(frames, streamErr, frameObj, bytesUsed)

				case hasError:
					trySendError(streamErr, fmt.Errorf("device: buffer error flag: index=%d flags=0x%x", buff.Index, buff.Flags))
				}
			}

			if !d.streaming.Load() || d.captureStopped.Load() {
				return
			}
			if queueErr := d.queueBuffer(buff.Index); queueErr != nil {
				trySendError(streamErr, fmt.Errorf("device: stream loop queue: %w: buff: %#v", queueErr, buff))
				return
			}
		}
	}()
}

func deliverFrame(frames chan<- *Frame, streamErr chan<- error, frameObj *Frame, byteLen uint32) {
	select {
	case frames <- frameObj:
	default:
		frameObj.Release()
		trySendError(streamErr, fmt.Errorf("device: frame dropped (consumer too slow): %d bytes", byteLen))
	}
}
