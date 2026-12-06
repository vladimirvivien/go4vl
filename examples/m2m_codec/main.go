// m2m_codec demonstrates high-level stateful M2M encoding and decoding using
// device.OpenEncoder and device.OpenDecoder without external camera or file inputs.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vladimirvivien/go4vl/device"
	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

func main() {
	encFlag := flag.String("enc", "auto", "encoder device path (e.g., /dev/video11) or 'auto'")
	decFlag := flag.String("dec", "auto", "decoder device path (e.g., /dev/video10), 'auto', or 'none'")
	codecFlag := flag.String("codec", "h264", "compressed codec: h264, hevc, or fwht")
	pixFmtFlag := flag.String("pixfmt", "yu12", "raw pixel format: yu12 (I420) or nv12")
	width := flag.Uint("w", 320, "frame width")
	height := flag.Uint("h", 240, "frame height")
	numFrames := flag.Int("n", 30, "number of synthetic frames to encode")
	bitrate := flag.Uint("b", 1000000, "target bitrate in bits/sec")
	gopSize := flag.Uint("gop", 15, "GOP size (frames between keyframes)")
	outBitstream := flag.String("out-bitstream", "", "optional path to write encoded bitstream")
	outFrame := flag.String("out-frame", "", "optional path to write last decoded raw frame")
	timeout := flag.Duration("timeout", 15*time.Second, "overall pipeline timeout")
	flag.Parse()

	if *numFrames <= 0 {
		log.Fatalf("-n must be greater than 0 (got %d)", *numFrames)
	}

	codecFmt, codecName, err := parseCodecFlag(*codecFlag)
	if err != nil {
		log.Fatal(err)
	}
	rawFmt, rawName, err := parseRawFormatFlag(*pixFmtFlag)
	if err != nil {
		log.Fatal(err)
	}

	encPath := *encFlag
	if encPath == "auto" {
		var ok bool
		encPath, ok = discoverCodecDevice(true, codecFmt)
		if !ok {
			log.Fatalf("no V4L2 %s encoder found; check `v4l2-ctl --list-devices` or load vicodec (`sudo modprobe vicodec`) and pass -codec fwht", codecName)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	start := time.Now()
	chunks, encInFmt, encOutFmt, encElapsed, err := encodeSynthetic(ctx, encPath, codecFmt, rawFmt, uint32(*width), uint32(*height), *numFrames, uint32(*bitrate), uint32(*gopSize))
	if err != nil {
		log.Fatalf("encode stage failed: %v", err)
	}

	var totalEncodedBytes int
	var maxChunkSize int
	for _, ch := range chunks {
		totalEncodedBytes += len(ch)
		if len(ch) > maxChunkSize {
			maxChunkSize = len(ch)
		}
	}

	fmt.Printf("Encoder (%s): encoded %d %s (%dx%d) frames into %d %s chunks (%d bytes) in %v\n",
		encPath, *numFrames, rawName, encInFmt.Width, encInFmt.Height, len(chunks),
		codecName, totalEncodedBytes, encElapsed.Round(time.Millisecond))
	_ = encOutFmt

	if *outBitstream != "" {
		bitstream := make([]byte, 0, totalEncodedBytes)
		for _, ch := range chunks {
			bitstream = append(bitstream, ch...)
		}
		if err := os.WriteFile(*outBitstream, bitstream, 0o644); err != nil {
			log.Fatalf("write bitstream %s: %v", *outBitstream, err)
		}
		fmt.Printf("Saved encoded %s bitstream to %s\n", codecName, *outBitstream)
	}

	decPath := *decFlag
	if decPath == "none" {
		fmt.Printf("Decoder skipped (-dec=none); completed in %v\n", time.Since(start).Round(time.Millisecond))
		return
	}
	if decPath == "auto" {
		var ok bool
		decPath, ok = discoverCodecDevice(false, codecFmt)
		if !ok {
			fmt.Printf("No V4L2 %s decoder found; skipping decode stage\n", codecName)
			return
		}
	}

	decodedFrames, decOutFmt, resChanges, lastDecoded, decElapsed, err := decodeStream(ctx, decPath, codecFmt, rawFmt, chunks, maxChunkSize, *outFrame != "")
	if err != nil {
		log.Fatalf("decode stage failed: %v", err)
	}

	if *outFrame != "" && len(lastDecoded) > 0 {
		if err := os.WriteFile(*outFrame, lastDecoded, 0o644); err != nil {
			log.Fatalf("write decoded frame %s: %v", *outFrame, err)
		}
		fmt.Printf("Saved final decoded frame (%d bytes) to %s\n", len(lastDecoded), *outFrame)
	}

	fmt.Printf("Decoder (%s): decoded %d frames (%dx%d %s, resolutionChanges=%d) in %v\n",
		decPath, decodedFrames, decOutFmt.Width, decOutFmt.Height,
		fourCCToString(decOutFmt.PixelFormat), resChanges, decElapsed.Round(time.Millisecond))
	fmt.Printf("End-to-end M2M codec round-trip finished in %v\n", time.Since(start).Round(time.Millisecond))
}

func parseCodecFlag(raw string) (v4l2.FourCCType, string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "h264":
		return v4l2.PixelFmtH264, "H.264", nil
	case "hevc", "h265":
		return v4l2.PixelFmtHEVC, "HEVC", nil
	case "fwht":
		return v4l2.PixelFmtFWHT, "FWHT", nil
	default:
		return 0, "", fmt.Errorf("unsupported -codec %q (use h264, hevc, or fwht)", raw)
	}
}

func parseRawFormatFlag(raw string) (v4l2.FourCCType, string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yu12", "i420", "yuv420":
		return v4l2.PixelFmtYUV420, "YU12", nil
	case "nv12":
		return v4l2.PixelFmtNV12, "NV12", nil
	default:
		return 0, "", fmt.Errorf("unsupported -pixfmt %q (use yu12 or nv12)", raw)
	}
}

func fourCCToString(fcc v4l2.FourCCType) string {
	if fcc == 0 {
		return "none"
	}
	b := []byte{
		byte(fcc),
		byte(fcc >> 8),
		byte(fcc >> 16),
		byte(fcc >> 24),
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return fmt.Sprintf("0x%08x", fcc)
		}
	}
	return string(b)
}

func discoverCodecDevice(wantEncoder bool, wantCodec v4l2.FourCCType) (string, bool) {
	paths, err := device.GetAllDevicePaths()
	if err != nil {
		return "", false
	}
	for _, path := range paths {
		if !strings.HasPrefix(filepath.Base(path), "video") {
			continue
		}
		fd, err := v4l2.OpenDevice(path, sys.O_RDWR|sys.O_NONBLOCK|sys.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		cap, err := v4l2.GetCapability(fd)
		if err != nil || !cap.IsM2MSupported() {
			_ = v4l2.CloseDevice(fd)
			continue
		}
		outType := v4l2.BufTypeVideoOutput
		capType := v4l2.BufTypeVideoCapture
		if cap.IsM2MMPlaneSupported() {
			outType = v4l2.BufTypeVideoOutputMPlane
			capType = v4l2.BufTypeVideoCaptureMPlane
		}
		outCompressed, outMatches := inspectQueueFormats(fd, outType, wantCodec)
		capCompressed, capMatches := inspectQueueFormats(fd, capType, wantCodec)
		_ = v4l2.CloseDevice(fd)

		if wantEncoder && !outCompressed && capCompressed && capMatches {
			return path, true
		}
		if !wantEncoder && outCompressed && !capCompressed && outMatches {
			return path, true
		}
	}
	return "", false
}

func inspectQueueFormats(fd uintptr, bufType v4l2.BufType, wantCodec v4l2.FourCCType) (hasCompressed, matchesCodec bool) {
	descs, err := v4l2.GetAllFormatDescriptionsByType(fd, bufType)
	if err != nil {
		return false, false
	}
	for _, d := range descs {
		if d.Flags&v4l2.FmtDescFlagCompressed != 0 {
			hasCompressed = true
		}
		if d.PixelFormat == wantCodec {
			matchesCodec = true
		}
	}
	return hasCompressed, matchesCodec
}

func encodeSynthetic(
	ctx context.Context,
	encPath string,
	codecFmt, rawFmt v4l2.FourCCType,
	width, height uint32,
	numFrames int,
	bitrate, gopSize uint32,
) ([][]byte, v4l2.PixFormat, v4l2.PixFormat, time.Duration, error) {
	enc, err := device.OpenEncoder(encPath, device.EncoderConfig{
		InputFormat: v4l2.PixFormat{
			Width:       width,
			Height:      height,
			PixelFormat: rawFmt,
		},
		OutputFormat: v4l2.PixFormat{
			PixelFormat: codecFmt,
		},
		Bitrate:           bitrate,
		GOPSize:           gopSize,
		InputBufferCount:  4,
		OutputBufferCount: 4,
	})
	if err != nil {
		return nil, v4l2.PixFormat{}, v4l2.PixFormat{}, 0, err
	}
	defer enc.Close()

	if err := enc.Start(ctx); err != nil {
		return nil, v4l2.PixFormat{}, v4l2.PixFormat{}, 0, err
	}

	inFmt := enc.GetInputFormat()
	outFmt := enc.GetOutputFormat()
	frameW := max(inFmt.Width, width)
	frameH := max(inFmt.Height, height)
	frameSize := int(inFmt.SizeImage)
	if frameSize == 0 {
		frameSize = int(frameW) * int(frameH) * 3 / 2
	}

	// Produce frames on a separate goroutine so Output reads never deadlock against full queues.
	var prodWg sync.WaitGroup
	prodWg.Add(1)
	go func() {
		defer prodWg.Done()
		for i := range numFrames {
			raw := make([]byte, frameSize)
			fillSyntheticYUV(raw, int(frameW), int(frameH), rawFmt, i)
			select {
			case enc.GetInput() <- raw:
			case <-ctx.Done():
				return
			}
		}
		_ = enc.Drain()
	}()

	start := time.Now()
	var chunks [][]byte
	outCh := enc.GetOutput()
	errCh := enc.GetError()

readLoop:
	for {
		select {
		case pkt, ok := <-outCh:
			if !ok {
				break readLoop
			}
			chunks = append(chunks, pkt)
		case err, ok := <-errCh:
			if !ok {
				errCh = nil
				continue
			}
			if err != nil {
				prodWg.Wait()
				_ = enc.Stop()
				return nil, inFmt, outFmt, time.Since(start), err
			}
		case <-ctx.Done():
			prodWg.Wait()
			_ = enc.Stop()
			return nil, inFmt, outFmt, time.Since(start), ctx.Err()
		}
	}

	prodWg.Wait()
	if err := enc.Stop(); err != nil {
		return nil, inFmt, outFmt, time.Since(start), err
	}
	return chunks, inFmt, outFmt, time.Since(start), nil
}

func decodeStream(
	ctx context.Context,
	decPath string,
	codecFmt, rawFmt v4l2.FourCCType,
	chunks [][]byte,
	maxChunkSize int,
	keepLast bool,
) (int, v4l2.PixFormat, int, []byte, time.Duration, error) {
	dec, err := device.OpenDecoder(decPath, device.DecoderConfig{
		InputFormat: v4l2.PixFormat{
			PixelFormat: codecFmt,
			SizeImage:   uint32(maxChunkSize + 4096),
		},
		OutputFormat: v4l2.PixFormat{
			PixelFormat: rawFmt,
		},
		InputBufferCount:  4,
		OutputBufferCount: 4,
	})
	if err != nil {
		return 0, v4l2.PixFormat{}, 0, nil, 0, err
	}
	defer dec.Close()

	if err := dec.Start(ctx); err != nil {
		return 0, v4l2.PixFormat{}, 0, nil, 0, err
	}

	var prodWg sync.WaitGroup
	prodWg.Add(1)
	go func() {
		defer prodWg.Done()
		for _, ch := range chunks {
			select {
			case dec.GetInput() <- ch:
			case <-ctx.Done():
				return
			}
		}
		_ = dec.Drain()
	}()

	start := time.Now()
	decodedFrames := 0
	resChanges := 0
	var lastFrame []byte

	outCh := dec.GetOutput()
	resCh := dec.GetResolutionChanges()
	errCh := dec.GetError()

readLoop:
	for {
		select {
		case frame, ok := <-outCh:
			if !ok {
				break readLoop
			}
			if len(frame) > 0 {
				decodedFrames++
				if keepLast {
					lastFrame = frame
				}
			}
		case chg, ok := <-resCh:
			if !ok {
				resCh = nil
				continue
			}
			resChanges++
			fmt.Printf("Decoder (%s): source resolution change -> %dx%d %s\n",
				decPath, chg.Width, chg.Height, fourCCToString(chg.PixelFormat))
		case err, ok := <-errCh:
			if !ok {
				errCh = nil
				continue
			}
			if err != nil {
				prodWg.Wait()
				_ = dec.Stop()
				return decodedFrames, dec.GetOutputFormat(), resChanges, lastFrame, time.Since(start), err
			}
		case <-ctx.Done():
			prodWg.Wait()
			_ = dec.Stop()
			return decodedFrames, dec.GetOutputFormat(), resChanges, lastFrame, time.Since(start), ctx.Err()
		}
	}

	prodWg.Wait()
	outFmt := dec.GetOutputFormat()
	if err := dec.Stop(); err != nil {
		return decodedFrames, outFmt, resChanges, lastFrame, time.Since(start), err
	}
	return decodedFrames, outFmt, resChanges, lastFrame, time.Since(start), nil
}

func fillSyntheticYUV(buf []byte, width, height int, pixFmt v4l2.FourCCType, frameIdx int) {
	ySize := min(width*height, len(buf))
	barX := (frameIdx * 8) % max(width, 1)

	for row := range height {
		rowOff := row * width
		if rowOff >= ySize {
			break
		}
		for col := range width {
			idx := rowOff + col
			if idx >= ySize {
				break
			}
			val := byte((col*255/max(width-1, 1) + frameIdx*4) & 0xff)
			if col >= barX && col < barX+max(width/10, 4) {
				val = 235
			}
			buf[idx] = val
		}
	}

	uvStart := ySize
	if uvStart >= len(buf) {
		return
	}
	chroma := buf[uvStart:]
	if pixFmt == v4l2.PixelFmtNV12 {
		uVal := byte(96 + (frameIdx*3)%64)
		vVal := byte(160 - (frameIdx*3)%64)
		for i := 0; i+1 < len(chroma); i += 2 {
			chroma[i] = uVal
			chroma[i+1] = vVal
		}
		return
	}

	// Planar YUV 4:2:0 (YU12 / I420)
	half := len(chroma) / 2
	uVal := byte(96 + (frameIdx*3)%64)
	vVal := byte(160 - (frameIdx*3)%64)
	for i := range half {
		chroma[i] = uVal
	}
	for i := half; i < len(chroma); i++ {
		chroma[i] = vVal
	}
}
