# High-Level M2M Codec Round-Trip (`m2m_codec`)

Encodes synthetic YUV frames with `device.OpenEncoder` and decodes the resulting compressed bitstream back to raw frames with `device.OpenDecoder` using the high-level stateful codec API.

This example runs self-contained without a camera or external input file, demonstrating separate producer/consumer goroutines, `Drain()` flushing, `GetResolutionChanges()` events, and idempotent `Stop()`/`Close()` teardown.

## Prerequisites

- Linux kernel 5.10+ with a stateful V4L2 M2M codec:
  - Raspberry Pi 4 VideoCore: `/dev/video11` (H.264 encoder) and `/dev/video10` (H.264 decoder)
  - Or the virtual kernel codec driver `vicodec` (supports FWHT):

    ```bash
    sudo modprobe vicodec
    ```

- Go 1.26+

## Build and Run

```bash
CGO_ENABLED=0 go build -o m2m_codec ./examples/m2m_codec

# Auto-discover H.264 encoder and decoder devices
./m2m_codec

# Run with virtual kernel codec driver (vicodec)
./m2m_codec -codec fwht -pixfmt yu12 -n 20

# Explicitly specify Raspberry Pi H.264 encoder and decoder devices
./m2m_codec -enc /dev/video11 -dec /dev/video10 -pixfmt yu12 -w 640 -h 480 -n 30

# Encode only and save the Annex-B bitstream
./m2m_codec -dec none -out-bitstream out.h264
```

## Flags

| Flag | Default | Description |
|---|---|---|
| `-enc` | `auto` | Encoder device path (e.g., `/dev/video11`) or `auto` |
| `-dec` | `auto` | Decoder device path, `auto`, or `none` to skip decoding |
| `-codec` | `h264` | Compressed codec: `h264`, `hevc`, or `fwht` |
| `-pixfmt` | `yu12` | Raw pixel format: `yu12` (`I420`) or `nv12` |
| `-w` | `320` | Frame width |
| `-h` | `240` | Frame height |
| `-n` | `30` | Number of synthetic frames to encode |
| `-b` | `1000000` | Target bitrate (bits/sec) |
| `-gop` | `15` | Frames between keyframes |
| `-out-bitstream` | `""` | Optional file path to save the encoded bitstream |
| `-out-frame` | `""` | Optional file path to save the last decoded raw frame |
| `-timeout` | `15s` | Overall pipeline timeout |

## Concurrency Model

- **Separate producer and consumer goroutines:** One goroutine feeds frames or compressed chunks into `GetInput()` while the main goroutine reads `GetOutput()`, preventing channel stalls when hardware queues fill.
- **Immutable input slices:** Each synthetic frame uses its own backing slice before entering `GetInput()`.
- **Graceful draining:** Calling `Drain()` after the final input item flushes trailing buffers inside the hardware pipeline until the `GetOutput()` channel closes on EOS.

## See Also

- [Codecs & M2M Guide](../../docs/guides/codecs-m2m.md)
- [Low-Level M2M Pipeline Example](../m2m_pipeline/)
- [H.264 Encoder Example](../h264_encoder/) & [H.264 Decoder Example](../h264_decoder/)
