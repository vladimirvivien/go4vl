# Low-Level M2M Pipeline (`m2m_pipeline`)

Processes frames through a V4L2 memory-to-memory (`M2M`) transform device using `v4l2.M2MSession` and `v4l2.Poller` in a single goroutine.

This example uses only the low-level `v4l2` package—opening the node, negotiating single-planar or `MPLANE` formats on both queues, mapping `MMAP` buffers, and multiplexing `PollOut` (`OUTPUT`), `PollIn` (`CAPTURE`), and `PollPri` (`V4L2_EVENT_*`) via `epoll`.

## Prerequisites

- Linux kernel 5.10+ with a V4L2 M2M device:
  - Hardware scaler, CSC, or ISP (for example, Raspberry Pi `bcm2835-isp` at `/dev/video12`)
  - Or the virtual kernel test driver `vim2m`:

    ```bash
    sudo modprobe vim2m
    ```

- Go 1.26+

## Build and Run

```bash
CGO_ENABLED=0 go build -o m2m_pipeline ./examples/m2m_pipeline

# Auto-discover a V4L2 M2M device and process 10 frames (default)
./m2m_pipeline

# Inspect capabilities and OUTPUT/CAPTURE formats without streaming
./m2m_pipeline -d /dev/video0 -list

# Run explicitly with vim2m and save the final processed frame
./m2m_pipeline -d /dev/video0 -w 640 -h 480 -in-fmt RGB3 -out-fmt YUYV -n 30 -o out.yuyv

# Run on a multi-planar hardware ISP/scaler (e.g., Raspberry Pi)
./m2m_pipeline -d /dev/video12 -w 640 -h 480 -n 20
```

## Flags

| Flag | Default | Description |
|---|---|---|
| `-d` | `auto` | V4L2 M2M device path, or `auto` to discover an M2M node |
| `-w` | `640` | Frame width |
| `-h` | `480` | Frame height |
| `-in-fmt` | Driver default | Optional `OUTPUT` FourCC (`RGB3`, `YUYV`, `YU12`, `NV12`) |
| `-out-fmt` | Driver default | Optional `CAPTURE` FourCC (`RGB3`, `YUYV`, `YU12`, `NV12`) |
| `-n` | `10` | Number of frames to process |
| `-b` | `4` | `MMAP` buffers per queue |
| `-o` | `""` | Optional output file path for the final `CAPTURE` frame |
| `-timeout` | `10s` | Total pipeline timeout |
| `-list` | `false` | Print capabilities and queue formats, then exit |

## How It Works

1. Opens the M2M node with `v4l2.OpenM2M` and selects single-planar vs `MPLANE` queue types via `Capability.IsM2MMPlaneSupported()`.
2. Negotiates formats on both `OUTPUT` and `CAPTURE` queues via `SetPixFormatMPlane` or `SetPixFormatByType`.
3. Allocates and maps `MMAP` buffers with `SetupOutput` and `SetupCapture`.
4. Pre-queues all `CAPTURE` buffers and calls `StartOutput` and `StartCapture`.
5. Registers the FD in `v4l2.Poller` and dynamically enables `PollOut` only while `OUTPUT` buffers remain queued, draining completed `OUTPUT`, `CAPTURE`, and `PollPri` events until `-n` frames complete.
6. Calls `sess.Close()` on exit to stop both queues and unmap all buffers.

## See Also

- [Codecs & M2M Guide](../../docs/guides/codecs-m2m.md)
- [High-Level M2M Codec Example](../m2m_codec/)
