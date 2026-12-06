# H.264 Hardware Decoder Example

Decodes an Annex B H.264 bitstream to raw YUV frames using `device.OpenDecoder`.

## Hardware & Software Prerequisites

| Platform | Decoder Device | Driver |
|---|---|---|
| Raspberry Pi 4/5 | `/dev/video10` | `bcm2835-codec` |
| Rockchip RK3399 | `/dev/video0` | `rkvdec` |

- Linux kernel 5.10+ with a stateful H.264 M2M decoder
- An Annex B H.264 input file
- Go 1.26+

Inspect available decoder nodes and formats:

```bash
v4l2-ctl --list-devices
v4l2-ctl -d /dev/video10 --all
v4l2-ctl -d /dev/video10 --list-formats --list-formats-out
```

## Build

```bash
CGO_ENABLED=0 go build -o h264_decoder ./examples/h264_decoder
```

## Usage

```bash
# Decode all frames as NV12
./h264_decoder -d /dev/video10 -i input.h264 -o frames/

# Decode the first 100 frames as YUV420 (YU12)
./h264_decoder -d /dev/video10 -i input.h264 -pixfmt yu12 -o frames/ -n 100
```

### Flags

| Flag | Default | Description |
|---|---|---|
| `-d` | `/dev/video10` | Decoder device path |
| `-i` | `input.h264` | Input Annex B H.264 file |
| `-o` | `frames` | Output directory for decoded frames |
| `-n` | `0` | Max frames to decode (`0` = all) |
| `-s` | `65536` | Read chunk size in bytes |
| `-pixfmt` | `nv12` | Output raw pixel format (`nv12` or `yu12`) |

## Viewing Output Frames

```bash
ffplay -f rawvideo -pix_fmt nv12 -s 1280x720 frames/frame_0000.raw
ffmpeg -f rawvideo -pix_fmt nv12 -s 1280x720 -framerate 30 \
    -i 'frames/frame_%04d.raw' -c:v libx264 output.mp4
```

Generate a test Annex B H.264 file from any video:

```bash
ffmpeg -i video.mp4 -c:v copy -bsf:v h264_mp4toannexb input.h264
```

## Concurrency & Drain Behavior

1. The file-reader goroutine copies each chunk into an independent byte slice before sending it to `decoder.GetInput()`.
2. At `io.EOF`, the reader calls `decoder.Drain()` (`V4L2_DEC_CMD_STOP`) so queued compressed buffers flush to `decoder.GetOutput()` before the output channel closes.
3. The main goroutine listens concurrently for decoded frames on `decoder.GetOutput()`, geometry updates on `decoder.GetResolutionChanges()`, and errors on `decoder.GetError()`.

## See Also

- [Codecs & M2M Guide](../../docs/guides/codecs-m2m.md)
- [M2M Codec Round-Trip Example](../m2m_codec/)
- [H.264 Encoder Example](../h264_encoder/)
