# Codecs & Memory-to-Memory Pipelines

V4L2 memory-to-memory (`M2M`) devices accept frames from userspace on an `OUTPUT` queue, process them in hardware (scaling, color conversion, ISP filtering, encoding, or decoding), and return results on a `CAPTURE` queue using a single file descriptor. `go4vl` exposes both channel-driven stateful codecs in package `device` and direct dual-queue control in package `v4l2`.

![Dual-Queue M2M and Stateless Codec MediaRequest Pipeline](../assets/images/m2m-stateless-request.png)

## Choosing between `device` and `v4l2` for M2M

Pick the abstraction level that matches your workload:

```mermaid
flowchart LR
    AppOut["Application Input"] -->|"QBUF (OUTPUT Queue)"| M2M["Hardware Engine (/dev/videoX)"]
    M2M -->|"DQBUF / POLLOUT"| AppOut
    M2M -->|"DQBUF / POLLIN (CAPTURE Queue)"| AppCap["Application Output"]
    AppCap -->|"QBUF (Recycle CAPTURE)"| M2M
    M2M -.->|"POLLPRI (SOURCE_CHANGE / EOS)"| AppCtrl["Event Handling"]
```

| Layer | Entry Points | Concurrency & I/O Model | Best Used For | Examples |
|---|---|---|---|---|
| **High-level stateful (`device`)** | `device.OpenEncoder`, `device.OpenDecoder` | Managed `eventfd` + `poll` workers feeding `GetInput()` / `GetOutput()` channels | Stateful H.264/HEVC/FWHT encoding and decoding | `examples/m2m_codec/`, `examples/h264_encoder/`, `examples/h264_decoder/` |
| **Low-level M2M (`v4l2`)** | `v4l2.OpenM2M`, `v4l2.M2MSession`, `v4l2.Poller` | Single-goroutine `epoll` loop with direct access to `MMAP` planes and `DMA-BUF` FDs | Image scalers, color-space converters, ISPs, and custom zero-copy pipelines | `examples/m2m_pipeline/` |
| **Stateless codecs (`v4l2`)** | `v4l2.M2MSession`, `v4l2.AllocMediaRequest`, `v4l2.ExtControls` | Atomic per-frame syntax controls bound to `MediaRequest` FDs | Stateless decoders (`rpi-hevc-dec`, Hantro, Cedrus, RKVDPU) | `examples/media_request/`, `examples/stateless_hevc/` |

## High-level stateful codecs (`device.Encoder` / `device.Decoder`)

`device.OpenEncoder` and `device.OpenDecoder` wrap `v4l2.M2MSession` behind typed channels, auto-detecting single-planar vs `M2M_MPLANE` queues (`IsM2MMPlaneSupported()`), recycling `OUTPUT` buffer indices in FIFO order, handling `V4L2_EVENT_SOURCE_CHANGE` / `V4L2_EVENT_EOS`, and shutting down idempotently on `Stop()` or `Close()`.

### Stateful encoding with `device.Encoder`

Run your frame producer and packet consumer in separate goroutines so `GetInput()` sends never stall when hardware queues fill. Call `Drain()` after sending the last frame so the encoder issues `V4L2_ENC_CMD_STOP` and closes `GetOutput()` once trailing packets finish flushing:

```go
enc, err := device.OpenEncoder("/dev/video11", device.EncoderConfig{
	InputFormat: v4l2.PixFormat{
		Width:       1280,
		Height:      720,
		PixelFormat: v4l2.PixelFmtYUV420,
	},
	OutputFormat: v4l2.PixFormat{
		PixelFormat: v4l2.PixelFmtH264,
	},
	Bitrate: 2_000_000,
	GOPSize: 30,
})
if err != nil {
	log.Fatal(err)
}
defer enc.Close()

if err := enc.Start(ctx); err != nil {
	log.Fatal(err)
}

go func() {
	for _, rawFrame := range rawFrames {
		select {
		case enc.GetInput() <- rawFrame:
		case <-ctx.Done():
			return
		}
	}
	_ = enc.Drain() // Flushes queued frames before closing GetOutput().
}()

outCh := enc.GetOutput()
errCh := enc.GetError()
for outCh != nil {
	select {
	case pkt, ok := <-outCh:
		if !ok {
			outCh = nil
			continue
		}
		writeH264(pkt)
	case err, ok := <-errCh:
		if !ok {
			errCh = nil
			continue
		}
		if err != nil {
			log.Fatal(err)
		}
	}
}
_ = enc.Stop()
```

### Stateful decoding with `device.Decoder`

Stateful decoders discover stream dimensions from compressed bitstream headers and emit resolution updates on `dec.GetResolutionChanges()`. When reading chunks into a temporary slice, copy each chunk into its own slice before sending to `dec.GetInput()` so subsequent reads do not overwrite queued bytes:

```go
dec, err := device.OpenDecoder("/dev/video10", device.DecoderConfig{
	InputFormat: v4l2.PixFormat{
		PixelFormat: v4l2.PixelFmtH264,
		SizeImage:   65536,
	},
	OutputFormat: v4l2.PixFormat{
		PixelFormat: v4l2.PixelFmtNV12,
	},
	InputBufferCount:  8,
	OutputBufferCount: 4,
})
if err != nil {
	log.Fatal(err)
}
defer dec.Close()

if err := dec.Start(ctx); err != nil {
	log.Fatal(err)
}

go func() {
	for _, chunk := range h264Chunks {
		select {
		case dec.GetInput() <- chunk:
		case <-ctx.Done():
			return
		}
	}
	_ = dec.Drain() // Signals V4L2_DEC_CMD_STOP and drains decoded frames.
}()

outCh := dec.GetOutput()
resCh := dec.GetResolutionChanges()
errCh := dec.GetError()
for outCh != nil {
	select {
	case frame, ok := <-outCh:
		if !ok {
			outCh = nil
			continue
		}
		processDecodedFrame(frame)
	case chg, ok := <-resCh:
		if !ok {
			resCh = nil
			continue
		}
		log.Printf("stream geometry: %dx%d (0x%x)", chg.Width, chg.Height, chg.PixelFormat)
	case err, ok := <-errCh:
		if !ok {
			errCh = nil
			continue
		}
		if err != nil {
			log.Fatal(err)
		}
	}
}
_ = dec.Stop()
```

Keep these rules in mind for both `Encoder` and `Decoder`:

* **Do not share mutable slices across sends:** Once you push a byte slice into `GetInput()`, do not overwrite its elements.
* **Handle closed error/event channels:** Set closed channel variables (`errCh`, `resCh`) to `nil` inside your `select` loop so you wait cleanly until `GetOutput()` closes on EOS.
* **Seek with `Flush()`:** Call `dec.Flush()` (`V4L2_DEC_CMD_FLUSH`) during decoder playback to discard pending compressed data before feeding a new keyframe.

See `examples/m2m_codec/`, `examples/h264_encoder/`, and `examples/h264_decoder/`.

## Low-level dual-queue M2M (`v4l2.M2MSession` + `v4l2.Poller`)

Use `v4l2.OpenM2M` when driving hardware scalers, pixel-format converters, ISPs, zero-copy `DMA-BUF` pipelines, or stateless decoders without background goroutines. `M2MSession` pairs `sess.Output` (`M2MQueue`) and `sess.Capture` (`M2MQueue`) on one non-blocking file descriptor.

### 1. Open, check capabilities, and negotiate queue formats

```go
sess, err := v4l2.OpenM2M("/dev/video12")
if err != nil {
	log.Fatal(err)
}
defer sess.Close()

outType := v4l2.BufTypeVideoOutput
capType := v4l2.BufTypeVideoCapture
if sess.Capability().IsM2MMPlaneSupported() {
	outType = v4l2.BufTypeVideoOutputMPlane
	capType = v4l2.BufTypeVideoCaptureMPlane
}

// Negotiate formats before SetupOutput/SetupCapture (example uses MPLANE).
_, _ = v4l2.SetPixFormatMPlane(sess.Fd(), outType, v4l2.PixFormatMPlane{
	Width: 640, Height: 480, PixelFormat: v4l2.PixelFmtYUV420, NumPlanes: 1,
})
_, _ = v4l2.SetPixFormatMPlane(sess.Fd(), capType, v4l2.PixFormatMPlane{
	Width: 640, Height: 480, PixelFormat: v4l2.PixelFmtRGB24, NumPlanes: 1,
})
```

### 2. Allocate queues, pre-queue `CAPTURE`, and start streaming

`SetupOutput` and `SetupCapture` call `VIDIOC_REQBUFS`, map `MMAP` planes into `sess.Output.Planes[bufIdx][planeIdx]` and `sess.Capture.Planes[bufIdx][planeIdx]`, and automatically roll back partial queue allocations on error:

```go
if err := sess.SetupOutput(v4l2.M2MQueueConfig{BufType: outType, Memory: v4l2.IOTypeMMAP, Count: 4}); err != nil {
	log.Fatal(err)
}
if err := sess.SetupCapture(v4l2.M2MQueueConfig{BufType: capType, Memory: v4l2.IOTypeMMAP, Count: 4}); err != nil {
	log.Fatal(err)
}

for i := uint32(0); i < sess.Capture.Count; i++ {
	if _, err := sess.QueueCapture(v4l2.Buffer{Index: i}); err != nil { // populate Planes for MPLANE
		log.Fatal(err)
	}
}

_ = sess.SubscribeSourceChange()
_ = sess.SubscribeEOS()
_ = sess.StartOutput()
_ = sess.StartCapture()
```

To share zero-copy DMA buffers with downstream GPU or display pipelines, call `sess.ExportOutputDMABuf(index, plane, flags)` or `sess.ExportCaptureDMABuf(index, plane, flags)` (`VIDIOC_EXPBUF`), or pass `Memory: v4l2.IOTypeDMABuf` in `M2MQueueConfig` and supply `DMABufFD` plane descriptors to `QueueOutput` / `QueueCapture`.

### 3. Multiplex queues in a single `v4l2.Poller` loop

In Linux V4L2 M2M drivers, `POLLIN` signals processed `CAPTURE` buffers, `POLLOUT` signals returned `OUTPUT` buffers, and `POLLPRI` signals queued `V4L2_EVENT_*` notifications. Watch `PollOut` only while `OUTPUT` buffers remain queued in the driver so level-triggered `epoll` does not spin once all `OUTPUT` slots return to userspace:

```go
poller, err := v4l2.NewPoller()
if err != nil {
	log.Fatal(err)
}
defer poller.Close()

events := v4l2.PollIn | v4l2.PollOut | v4l2.PollPri
_ = poller.Add(sess.Fd(), events)
results := make([]v4l2.PollResult, 4)

for completed < targetFrames {
	// Call poller.Modify(sess.Fd(), v4l2.PollIn|v4l2.PollPri) when outInFlight == 0.
	n, err := poller.Wait(ctx, results, 500*time.Millisecond)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range results[:n] {
		if r.Events&v4l2.PollPri != 0 {
			ev, _ := v4l2.PollForEvent(sess.Fd()) // returns (nil, nil) on ENOENT / EAGAIN
			if v4l2.IsEOSEvent(ev) {
				break
			}
		}
		if r.Events&v4l2.PollOut != 0 {
			for {
				buf, derr := sess.DequeueOutput()
				if errors.Is(derr, sys.EAGAIN) {
					break
				}
				fillPlaneAndRequeueOutput(sess, buf.Index)
			}
		}
		if r.Events&v4l2.PollIn != 0 {
			for {
				buf, derr := sess.DequeueCapture()
				if errors.Is(derr, sys.EAGAIN) {
					break
				}
				consumeCaptureBuffer(sess, buf)
				_, _ = sess.QueueCapture(v4l2.Buffer{Index: buf.Index})
			}
		}
	}
}
```

When driving stateful codecs directly via `M2MSession`, use `v4l2.StartEncoder`, `v4l2.StopEncoder`, `v4l2.StartDecoder`, `v4l2.StopDecoder`, and `v4l2.FlushDecoder` for drain and seek control, and finish with `defer sess.Close()`. See `examples/m2m_pipeline/`.

## Stateless decoding with `MediaRequest` and compound codec controls

Stateless decoders (such as Raspberry Pi 4/5 `rpi-hevc-dec`, Hantro, Cedrus, and RKVDPU) require userspace parsers to supply per-frame codec syntax headers alongside compressed slice data atomically via the Linux Media Request API (`/dev/media*`).

`go4vl` includes checked-in compound UAPI structs and `ExtControls` helpers across seven stateless codec families:

* **HEVC:** `AddHEVCSPS`, `AddHEVCPPS`, `AddHEVCSliceParams`, `AddHEVCScalingMatrix`, `AddHEVCDecodeParams`
* **H.264:** `AddH264SPS`, `AddH264PPS`, `AddH264ScalingMatrix`, `AddH264SliceParams`, `AddH264DecodeParams`, `AddH264PredWeights`
* **VP9:** `AddVP9Frame`, `AddVP9CompressedHdr`
* **VP8:** `AddVP8Frame`
* **AV1:** `AddAV1Sequence`, `AddAV1TileGroupEntry`, `AddAV1Frame`, `AddAV1FilmGrain`
* **MPEG2:** `AddMPEG2Sequence`, `AddMPEG2Picture`, `AddMPEG2Quantization`
* **FWHT:** `AddFWHTParams`

Validate compound controls with `VIDIOC_TRY_EXT_CTRLS` first, bind them to an allocated `MediaRequest` FD, attach the same `req.Fd()` to the `OUTPUT` slice buffer (`RequestFD` with `BufFlagRequestFD`), queue the request atomically, wait for completion, and recycle the request with `Reinit()`:

```go
req, err := v4l2.AllocMediaRequest(mediaFD)
if err != nil {
	log.Fatal(err)
}
defer req.Close()

ctrls := v4l2.NewExtControls()
_ = ctrls.AddHEVCSPS(&v4l2.ControlHEVCSPS{
	Pic_width_in_luma_samples:  1920,
	Pic_height_in_luma_samples: 1080,
	Chroma_format_idc:          1,
})
_ = ctrls.AddHEVCPPS(&v4l2.ControlHEVCPPS{})
_ = ctrls.AddHEVCDecodeParams(&v4l2.ControlHEVCDecodeParams{})

if err := v4l2.TryExtControls(videoFD, ctrls); err != nil {
	log.Fatalf("try hevc controls: %v", err)
}

ctrls.SetRequestFD(req.Fd())
if err := v4l2.SetExtControls(videoFD, ctrls); err != nil {
	log.Fatalf("bind request controls: %v", err)
}

// Queue matching compressed slice buffer with buf.RequestFD = req.Fd() and
// buf.Flags = v4l2.BufFlagRequestFD, then submit atomically:
if err := req.Queue(); err != nil {
	log.Fatalf("queue request: %v", err)
}
_, _ = req.Wait(ctx, time.Second)
_ = req.Reinit()
```

Note that `TryExtControls` validates driver parameter constraints before binding to `MediaRequest` via `SetExtControls`, preventing rejected slice setups on drivers such as `rpi-hevc-dec`. See `examples/media_request/` and `examples/stateless_hevc/`.

## Testing M2M pipelines with virtual drivers and hardware

You can exercise both M2M tiers without dedicated camera or codec hardware using standard Linux kernel test drivers:

```bash
# Low-level M2M frame transform test driver (vim2m)
sudo modprobe vim2m
CGO_ENABLED=0 go run ./examples/m2m_pipeline -d auto -w 640 -h 480 -in-fmt RGB3 -out-fmt YUYV -n 10

# High-level stateful codec test driver (vicodec supports FWHT)
sudo modprobe vicodec
CGO_ENABLED=0 go run ./examples/m2m_codec -codec fwht -pixfmt yu12 -n 20
```

On hardware platforms such as Raspberry Pi 4 (VideoCore `bcm2835-codec` and `bcm2835-isp`), list active nodes and run directly against `/dev/video10`–`/dev/video12`:

```bash
v4l2-ctl --list-devices
CGO_ENABLED=0 go run ./examples/m2m_codec -enc /dev/video11 -dec /dev/video10 -pixfmt yu12 -n 30
CGO_ENABLED=0 go run ./examples/m2m_pipeline -d /dev/video12 -w 640 -h 480 -n 20
```
