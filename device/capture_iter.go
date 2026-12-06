package device

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"sync"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

type wakeHandle struct {
	mu     sync.Mutex
	fd     int
	closed bool
}

func newWakeHandle() (*wakeHandle, error) {
	fd, err := sys.Eventfd(0, sys.EFD_NONBLOCK|sys.EFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	return &wakeHandle{fd: fd}, nil
}

func (w *wakeHandle) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	var buf [8]byte
	binary.NativeEndian.PutUint64(buf[:], 1)
	_, _ = sys.Write(w.fd, buf[:])
}

func (w *wakeHandle) drain() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	var buf [8]byte
	_, _ = sys.Read(w.fd, buf[:])
}

func (w *wakeHandle) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	_ = sys.Close(w.fd)
}

// Frames returns a zero-copy iterator over captured video frames.
//
// Each yielded *Frame points directly into the underlying MMAP, USERPTR, or
// DMA-BUF buffer with zero per-frame heap allocations and no background
// goroutines. It uses persistent eventfd-backed polling for zero-overhead
// waiting and immediate context/Stop cancellation. The buffer is automatically
// re-queued to the driver (VIDIOC_QBUF) immediately after each loop iteration
// finishes—including on continue, break, return, or panic.
//
// Frame.Data and Frame.Planes (along with their slice backing storage) are valid
// only for the duration of the current loop iteration. Call frame.Clone() if you
// need to retain frame data beyond the iteration or pass it to another goroutine.
//
// Call Start(ctx) before ranging over Frames(ctx). Once Frames is used for a
// Start/Stop cycle, GetFrames() cannot be used until Stop() is called.
//
// Example:
//
//	if err := dev.Start(ctx); err != nil {
//	    return err
//	}
//	defer dev.Stop()
//
//	for frame, err := range dev.Frames(ctx) {
//	    if err != nil {
//	        return err
//	    }
//	    process(frame.Data)
//	}
func (d *Device) Frames(ctx context.Context) iter.Seq2[*Frame, error] {
	return func(yield func(*Frame, error) bool) {
		if d.config.ioMethod == IOMethodReadWrite {
			yield(nil, fmt.Errorf("device: Frames() requires streaming IO mode"))
			return
		}
		if !d.streaming.Load() || !d.streamActive.Load() {
			yield(nil, fmt.Errorf("device: Frames() called before Start()"))
			return
		}
		if !d.streamingMode.CompareAndSwap(0, 3) && d.streamingMode.Load() != 3 {
			yield(nil, fmt.Errorf("device: Frames() called while another streaming mode is active"))
			return
		}

		fd := d.Fd()
		ioMemType := d.MemIOType()
		bufType := d.BufferType()

		isMPlane := v4l2.IsMultiPlanar(bufType)
		if isMPlane && (d.numPlanes == 0 || d.numPlanes > v4l2.MaxPlanes) {
			yield(nil, fmt.Errorf("device: Frames() invalid plane count %d", d.numPlanes))
			return
		}
		if ctx.Err() != nil || !d.streaming.Load() || d.captureStopped.Load() {
			return
		}

		w, err := newWakeHandle()
		if err != nil {
			yield(nil, fmt.Errorf("device: frames wake handle: %w", err))
			return
		}
		d.framesWake.Store(w)
		defer func() {
			d.framesWake.CompareAndSwap(w, nil)
			w.close()
		}()

		if ctx.Done() != nil {
			stopCancel := context.AfterFunc(ctx, w.wake)
			defer stopCancel()
		}

		var frame Frame
		var planeSlices [v4l2.MaxPlanes][]byte
		pollFDs := [2]sys.PollFd{
			{Fd: int32(fd), Events: sys.POLLIN},
			{Fd: int32(w.fd), Events: sys.POLLIN},
		}
		checkedOut := -1

		// Ensure any checked-out buffer is returned to the driver even if the
		// caller's loop body panics.
		defer func() {
			if checkedOut >= 0 && d.streaming.Load() {
				_ = d.queueBuffer(uint32(checkedOut))
			}
		}()

		for {
			if !d.streaming.Load() || d.captureStopped.Load() || ctx.Err() != nil {
				return
			}

			pollFDs[0].Revents = 0
			pollFDs[1].Revents = 0
			n, err := sys.Poll(pollFDs[:], -1)
			if err != nil {
				if errors.Is(err, sys.EINTR) {
					continue
				}
				if !d.streaming.Load() || d.captureStopped.Load() || ctx.Err() != nil {
					return
				}
				yield(nil, fmt.Errorf("device: frames poll: %w", err))
				return
			}
			if !d.streaming.Load() || d.captureStopped.Load() || ctx.Err() != nil {
				return
			}
			if pollFDs[1].Revents != 0 {
				w.drain()
				if !d.streaming.Load() || d.captureStopped.Load() || ctx.Err() != nil {
					return
				}
			}
			if n == 0 || pollFDs[0].Revents == 0 {
				continue
			}
			ev := v4l2.PollEvent(uint16(pollFDs[0].Revents))
			if ev&(v4l2.PollErr|v4l2.PollHup|v4l2.PollNVal) != 0 && ev&v4l2.PollIn == 0 {
				yield(nil, fmt.Errorf("device: frames poll error event 0x%x", ev))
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
				yield(nil, fmt.Errorf("device: frames dequeue: %w", err))
				return
			}

			if !d.streaming.Load() || d.captureStopped.Load() {
				return
			}
			if isMPlane {
				if buff.Index >= uint32(len(d.buffersMPlane)) || len(d.buffersMPlane[buff.Index]) == 0 {
					return
				}
			} else if buff.Index >= uint32(len(d.buffers)) || d.buffers[buff.Index] == nil {
				return
			}

			isMapped := (ioMemType == v4l2.IOTypeUserPtr) || (buff.Flags&v4l2.BufFlagMapped != 0)
			hasError := buff.Flags&v4l2.BufFlagError != 0
			hasData := buff.BytesUsed > 0
			if isMPlane {
				hasData = false
				for _, pl := range buff.Planes {
					if pl.BytesUsed > 0 {
						hasData = true
						break
					}
				}
			}

			keepGoing := true
			if isMapped && !hasError && hasData {
				if isMPlane {
					n := len(buff.Planes)
					if n > len(d.buffersMPlane[buff.Index]) {
						n = len(d.buffersMPlane[buff.Index])
					}
					for p := range n {
						pl := buff.Planes[p]
						raw := d.buffersMPlane[buff.Index][p]
						start := pl.DataOffset
						end := pl.BytesUsed
						if end > uint32(len(raw)) {
							end = uint32(len(raw))
						}
						if start > end {
							start = end
						}
						planeSlices[p] = raw[start:end]
					}
					frame = Frame{
						Data:      planeSlices[0],
						Planes:    planeSlices[:n],
						Timestamp: v4l2.BufferTimestamp(buff.Timestamp, buff.Flags, d.config.timestampMode),
						Sequence:  buff.Sequence,
						Flags:     buff.Flags,
						Index:     buff.Index,
					}
				} else {
					frame = Frame{
						Data:      d.buffers[buff.Index][:buff.BytesUsed],
						Timestamp: v4l2.BufferTimestamp(buff.Timestamp, buff.Flags, d.config.timestampMode),
						Sequence:  buff.Sequence,
						Flags:     buff.Flags,
						Index:     buff.Index,
					}
				}
				checkedOut = int(buff.Index)
				keepGoing = yield(&frame, nil)
				checkedOut = -1
			} else if hasError {
				checkedOut = int(buff.Index)
				keepGoing = yield(nil, fmt.Errorf("device: buffer error flag: index=%d flags=0x%x", buff.Index, buff.Flags))
				checkedOut = -1
			}

			if !d.streaming.Load() || d.captureStopped.Load() {
				return
			}
			if err := d.queueBuffer(buff.Index); err != nil {
				if keepGoing {
					yield(nil, fmt.Errorf("device: frames requeue: %w", err))
				}
				return
			}
			if !keepGoing {
				return
			}
		}
	}
}
