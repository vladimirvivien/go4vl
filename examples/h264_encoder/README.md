# H.264 Hardware Encoder Example

Encodes video frames to H.264 Annex B using `device.OpenEncoder` from either a V4L2 camera or a built-in synthetic frame generator.

## Hardware & Software Prerequisites

| Platform | Encoder Device | Driver |
|---|---|---|
| Raspberry Pi 4/5 | `/dev/video11` | `bcm2835-codec` |
| Rockchip RK3399 | `/dev/video1` | `rkvenc` |

- Linux kernel 5.10+ with a stateful H.264 M2M encoder
- A V4L2 camera device (or `-synthetic` to generate test frames)
- Go 1.26+

Inspect available encoder nodes and formats:

```bash
v4l2-ctl --list-devices
v4l2-ctl -d /dev/video11 --all
v4l2-ctl -d /dev/video11 --list-formats --list-formats-out
```

## Build

```bash
CGO_ENABLED=0 go build -o h264_encoder ./examples/h264_encoder
```

## Usage

```bash
# Encode from a camera for 10 seconds
./h264_encoder -e /dev/video11 -c /dev/video0 -o output.h264 -t 10

# Encode synthetic YUV420 frames without a camera
./h264_encoder -e /dev/video11 -synthetic -pixfmt yu12 -w 640 -h 480 -o output.h264 -t 5

# Custom resolution and bitrate from camera
./h264_encoder -e /dev/video11 -c /dev/video0 -o output.h264 \
    -w 1920 -h 1080 -f 30 -b 4000000 -t 30
```

### Flags

| Flag | Default | Description |
|---|---|---|
| `-e` | `/dev/video11` | Encoder device path |
| `-c` | `/dev/video0` | Camera device path (ignored when `-synthetic` is set) |
| `-o` | `output.h264` | Output Annex B H.264 file path |
| `-t` | `10` | Recording duration in seconds |
| `-w` | `1280` | Video width |
| `-h` | `720` | Video height |
| `-f` | `30` | Frames per second |
| `-b` | `2000000` | Bitrate in bits per second |
| `-pixfmt` | `nv12` | Raw input pixel format (`nv12` or `yu12`) |
| `-synthetic` | `false` | Generate synthetic test frames instead of capturing from a camera |

## Output Playback

```bash
ffplay output.h264
ffmpeg -i output.h264 -c copy output.mp4
```

## Concurrency & Shutdown Flow

1. `camera.Frames(captureCtx)` (or the synthetic generator) runs in a dedicated producer goroutine sending cloned raw frames to `encoder.GetInput()`.
2. When `captureCtx` expires or `SIGINT` arrives, the producer calls `encoder.Drain()` (`V4L2_ENC_CMD_STOP`).
3. The main goroutine consumes `encoder.GetOutput()` until the channel closes on EOS, then calls `encoder.Stop()` and `encoder.Close()`.

## See Also

- [Codecs & M2M Guide](../../docs/guides/codecs-m2m.md)
- [M2M Codec Round-Trip Example](../m2m_codec/)
- [H.264 Decoder Example](../h264_decoder/)
