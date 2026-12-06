//go:build integration

package test

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/vladimirvivien/go4vl/device"
	"github.com/vladimirvivien/go4vl/v4l2"
)

// Common codec device paths to check
var codecDevicePaths = []string{
	"/dev/video10", // Raspberry Pi decoder
	"/dev/video11", // Raspberry Pi encoder
	"/dev/video0",  // Rockchip decoder
	"/dev/video1",  // Rockchip encoder
}

func hasCompressedFormat(fd uintptr, bufType v4l2.BufType) bool {
	descs, err := v4l2.GetAllFormatDescriptionsByType(fd, bufType)
	if err != nil {
		return false
	}
	for _, d := range descs {
		if d.Flags&v4l2.FmtDescFlagCompressed != 0 {
			return true
		}
	}
	return false
}

func classifyCodecNode(fd uintptr, cap v4l2.Capability) (isEncoder, isDecoder bool) {
	if !cap.IsM2MSupported() {
		return false, false
	}
	outType := v4l2.BufTypeVideoOutput
	capType := v4l2.BufTypeVideoCapture
	if cap.IsM2MMPlaneSupported() {
		outType = v4l2.BufTypeVideoOutputMPlane
		capType = v4l2.BufTypeVideoCaptureMPlane
	}
	outCompressed := hasCompressedFormat(fd, outType)
	capCompressed := hasCompressedFormat(fd, capType)
	return !outCompressed && capCompressed, outCompressed && !capCompressed
}

// findCodecDevice searches for a codec device
func findCodecDevice(t *testing.T, wantEncoder bool) string {
	t.Helper()

	for _, path := range codecDevicePaths {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			continue
		}

		fd, err := v4l2.OpenDevice(path, 0, 0)
		if err != nil {
			continue
		}

		cap, err := v4l2.GetCapability(fd)
		if err != nil {
			v4l2.CloseDevice(fd)
			continue
		}

		isEnc, isDec := classifyCodecNode(fd, cap)
		v4l2.CloseDevice(fd)

		if wantEncoder && isEnc {
			return path
		}
		if !wantEncoder && isDec {
			return path
		}
	}

	return ""
}

// TestCodec_EncoderCapabilityCheck tests encoder capability detection
func TestCodec_EncoderCapabilityCheck(t *testing.T) {
	encoderPath := findCodecDevice(t, true)
	if encoderPath == "" {
		t.Skip("No encoder device found - skipping test")
	}

	fd, err := v4l2.OpenDevice(encoderPath, 0, 0)
	if err != nil {
		t.Fatalf("Failed to open encoder device: %v", err)
	}
	defer v4l2.CloseDevice(fd)

	cap, err := v4l2.GetCapability(fd)
	if err != nil {
		t.Fatalf("Failed to get capabilities: %v", err)
	}

	t.Logf("Encoder device: %s", encoderPath)
	t.Logf("  Driver: %s", cap.Driver)
	t.Logf("  Card: %s", cap.Card)

	if !cap.IsM2MSupported() {
		t.Error("Encoder should support M2M")
	}
	if !cap.IsEncoderSupported() {
		t.Error("Device should be detected as encoder")
	}

	t.Log("Encoder capabilities verified")
}

// TestCodec_DecoderCapabilityCheck tests decoder capability detection
func TestCodec_DecoderCapabilityCheck(t *testing.T) {
	decoderPath := findCodecDevice(t, false)
	if decoderPath == "" {
		t.Skip("No decoder device found - skipping test")
	}

	fd, err := v4l2.OpenDevice(decoderPath, 0, 0)
	if err != nil {
		t.Fatalf("Failed to open decoder device: %v", err)
	}
	defer v4l2.CloseDevice(fd)

	cap, err := v4l2.GetCapability(fd)
	if err != nil {
		t.Fatalf("Failed to get capabilities: %v", err)
	}

	t.Logf("Decoder device: %s", decoderPath)
	t.Logf("  Driver: %s", cap.Driver)
	t.Logf("  Card: %s", cap.Card)

	if !cap.IsM2MSupported() {
		t.Error("Decoder should support M2M")
	}
	if !cap.IsDecoderSupported() {
		t.Error("Device should be detected as decoder")
	}

	t.Log("Decoder capabilities verified")
}

// TestCodec_EncoderCommands tests encoder command support
func TestCodec_EncoderCommands(t *testing.T) {
	encoderPath := findCodecDevice(t, true)
	if encoderPath == "" {
		t.Skip("No encoder device found - skipping test")
	}

	fd, err := v4l2.OpenDevice(encoderPath, 2, 0) // O_RDWR
	if err != nil {
		t.Fatalf("Failed to open encoder device: %v", err)
	}
	defer v4l2.CloseDevice(fd)

	commands := []struct {
		name string
		cmd  uint32
	}{
		{"START", v4l2.EncCmdStart},
		{"STOP", v4l2.EncCmdStop},
		{"PAUSE", v4l2.EncCmdPause},
		{"RESUME", v4l2.EncCmdResume},
	}

	for _, tc := range commands {
		t.Run(tc.name, func(t *testing.T) {
			cmd := v4l2.NewEncoderCmd(tc.cmd)
			err := v4l2.TryEncoderCmd(fd, cmd)
			if err != nil {
				t.Logf("TRY_ENCODER_CMD %s: %v (may not be supported)", tc.name, err)
			} else {
				t.Logf("TRY_ENCODER_CMD %s: supported", tc.name)
			}
		})
	}
}

// TestCodec_DecoderCommands tests decoder command support
func TestCodec_DecoderCommands(t *testing.T) {
	decoderPath := findCodecDevice(t, false)
	if decoderPath == "" {
		t.Skip("No decoder device found - skipping test")
	}

	fd, err := v4l2.OpenDevice(decoderPath, 2, 0) // O_RDWR
	if err != nil {
		t.Fatalf("Failed to open decoder device: %v", err)
	}
	defer v4l2.CloseDevice(fd)

	commands := []struct {
		name string
		cmd  uint32
	}{
		{"START", v4l2.DecCmdStart},
		{"STOP", v4l2.DecCmdStop},
		{"PAUSE", v4l2.DecCmdPause},
		{"RESUME", v4l2.DecCmdResume},
		{"FLUSH", v4l2.DecCmdFlush},
	}

	for _, tc := range commands {
		t.Run(tc.name, func(t *testing.T) {
			cmd := v4l2.NewDecoderCmd(tc.cmd)
			err := v4l2.TryDecoderCmd(fd, cmd)
			if err != nil {
				t.Logf("TRY_DECODER_CMD %s: %v (may not be supported)", tc.name, err)
			} else {
				t.Logf("TRY_DECODER_CMD %s: supported", tc.name)
			}
		})
	}
}

// TestCodec_StateMachineTransitions tests the codec state machine
func TestCodec_StateMachineTransitions(t *testing.T) {
	t.Run("Encoder", func(t *testing.T) {
		sm := v4l2.NewCodecStateMachine(v4l2.CodecTypeEncoder)

		steps := []struct {
			action string
			fn     func() error
			expect v4l2.CodecState
		}{
			{"Initialize", sm.Initialize, v4l2.CodecStateInitialized},
			{"Start", sm.Start, v4l2.CodecStateStreaming},
			{"Pause", sm.Pause, v4l2.CodecStatePaused},
			{"Resume", sm.Resume, v4l2.CodecStateStreaming},
			{"StartDrain", sm.StartDrain, v4l2.CodecStateDraining},
			{"CompleteDrain", sm.CompleteDrain, v4l2.CodecStateStopped},
		}

		for _, step := range steps {
			if err := step.fn(); err != nil {
				t.Errorf("%s failed: %v", step.action, err)
			}
			if sm.GetState() != step.expect {
				t.Errorf("After %s: expected %s, got %s", step.action, step.expect, sm.GetState())
			}
		}
	})

	t.Run("Decoder", func(t *testing.T) {
		sm := v4l2.NewCodecStateMachine(v4l2.CodecTypeDecoder)

		sm.Initialize()
		sm.Start()

		if err := sm.StartFlush(); err != nil {
			t.Errorf("StartFlush failed: %v", err)
		}
		if sm.GetState() != v4l2.CodecStateFlushing {
			t.Errorf("Expected Flushing state, got %s", sm.GetState())
		}

		if err := sm.CompleteFlush(); err != nil {
			t.Errorf("CompleteFlush failed: %v", err)
		}
		if sm.GetState() != v4l2.CodecStateStreaming {
			t.Errorf("Expected Streaming state after flush, got %s", sm.GetState())
		}
	})
}

// TestCodec_FormatHelpers tests M2M format helper functions
func TestCodec_FormatHelpers(t *testing.T) {
	codecPath := findCodecDevice(t, true)
	if codecPath == "" {
		codecPath = findCodecDevice(t, false)
	}
	if codecPath == "" {
		t.Skip("No codec device found - skipping test")
	}

	fd, err := v4l2.OpenDevice(codecPath, 2, 0) // O_RDWR
	if err != nil {
		t.Fatalf("Failed to open codec device: %v", err)
	}
	defer v4l2.CloseDevice(fd)

	cap, err := v4l2.GetCapability(fd)
	if err != nil {
		t.Fatalf("Failed to get capability: %v", err)
	}

	t.Run("GetOutputFormat", func(t *testing.T) {
		if cap.IsM2MMPlaneSupported() {
			mfmt, err := v4l2.GetPixFormatMPlane(fd, v4l2.BufTypeVideoOutputMPlane)
			if err != nil {
				t.Logf("GetPixFormatMPlane(OUTPUT): %v", err)
			} else {
				t.Logf("Output format (MPLANE): %dx%d, %s, planes=%d",
					mfmt.Width, mfmt.Height, v4l2.PixelFormats[mfmt.PixelFormat], mfmt.NumPlanes)
			}
			return
		}
		fmt, err := v4l2.GetPixFormatOutput(fd)
		if err != nil {
			t.Logf("GetPixFormatOutput: %v (may not be configured yet)", err)
		} else {
			t.Logf("Output format: %dx%d, %s",
				fmt.Width, fmt.Height, v4l2.PixelFormats[fmt.PixelFormat])
		}
	})

	t.Run("GetCaptureFormat", func(t *testing.T) {
		if cap.IsM2MMPlaneSupported() {
			mfmt, err := v4l2.GetPixFormatMPlane(fd, v4l2.BufTypeVideoCaptureMPlane)
			if err != nil {
				t.Logf("GetPixFormatMPlane(CAPTURE): %v", err)
			} else {
				t.Logf("Capture format (MPLANE): %dx%d, %s, planes=%d",
					mfmt.Width, mfmt.Height, v4l2.PixelFormats[mfmt.PixelFormat], mfmt.NumPlanes)
			}
			return
		}
		fmt, err := v4l2.GetPixFormatCapture(fd)
		if err != nil {
			t.Logf("GetPixFormatCapture: %v (may not be configured yet)", err)
		} else {
			t.Logf("Capture format: %dx%d, %s",
				fmt.Width, fmt.Height, v4l2.PixelFormats[fmt.PixelFormat])
		}
	})
}

// TestCodec_EventHelpers tests codec event helper functions
func TestCodec_EventHelpers(t *testing.T) {
	codecPath := findCodecDevice(t, false)
	if codecPath == "" {
		codecPath = findCodecDevice(t, true)
	}
	if codecPath == "" {
		t.Skip("No codec device found - skipping test")
	}

	fd, err := v4l2.OpenDevice(codecPath, 2, 0) // O_RDWR
	if err != nil {
		t.Fatalf("Failed to open codec device: %v", err)
	}
	defer v4l2.CloseDevice(fd)

	t.Run("SubscribeSourceChange", func(t *testing.T) {
		err := v4l2.SubscribeSourceChangeEvent(fd)
		if err != nil {
			t.Logf("Subscribe source change: %v (may not be supported)", err)
		} else {
			t.Log("Subscribed to source change events")
			v4l2.UnsubscribeSourceChangeEvent(fd)
		}
	})

	t.Run("SubscribeEOS", func(t *testing.T) {
		err := v4l2.SubscribeEOSEvent(fd)
		if err != nil {
			t.Logf("Subscribe EOS: %v (may not be supported)", err)
		} else {
			t.Log("Subscribed to EOS events")
			v4l2.UnsubscribeEOSEvent(fd)
		}
	})
}

func TestCodec_EncoderDecoderPipeline(t *testing.T) {
	encoderPath := findCodecDevice(t, true)
	if encoderPath == "" {
		t.Skip("No hardware encoder device found - skipping pipeline test")
	}

	enc, err := device.OpenEncoder(encoderPath, device.EncoderConfig{
		InputFormat: v4l2.PixFormat{
			Width:       320,
			Height:      240,
			PixelFormat: v4l2.PixelFmtYUV420,
		},
		OutputFormat: v4l2.PixFormat{
			PixelFormat: v4l2.PixelFmtH264,
		},
		Bitrate:           500000,
		InputBufferCount:  4,
		OutputBufferCount: 4,
	})
	if err != nil {
		t.Fatalf("OpenEncoder(%s): %v", encoderPath, err)
	}
	defer enc.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := enc.Start(ctx); err != nil {
		t.Fatalf("Encoder.Start: %v", err)
	}

	inFmt := enc.GetInputFormat()
	frameSize := int(inFmt.SizeImage)
	if frameSize == 0 {
		frameSize = int(inFmt.Width) * int(inFmt.Height) * 3 / 2
	}

	const numFrames = 10
	go func() {
		for i := range numFrames {
			raw := make([]byte, frameSize)
			for j := 0; j < len(raw); j++ {
				raw[j] = byte((i*17 + j) % 251)
			}
			select {
			case enc.GetInput() <- raw:
			case <-ctx.Done():
				return
			}
		}
		close(enc.GetInput())
	}()

	var h264Stream []byte
	var chunks [][]byte
	encOutCh := enc.GetOutput()
	encErrCh := enc.GetError()
readEnc:
	for {
		select {
		case chunk, ok := <-encOutCh:
			if !ok {
				break readEnc
			}
			chunks = append(chunks, chunk)
			h264Stream = append(h264Stream, chunk...)
		case err, ok := <-encErrCh:
			if !ok {
				encErrCh = nil
				continue
			}
			if err != nil {
				t.Fatalf("Encoder error: %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("timed out encoding frames: %v", ctx.Err())
		}
	}

	if len(h264Stream) == 0 {
		t.Fatal("expected non-empty H.264 encoded stream")
	}
	if !bytes.Contains(h264Stream, []byte{0x00, 0x00, 0x00, 0x01}) && !bytes.Contains(h264Stream, []byte{0x00, 0x00, 0x01}) {
		t.Fatalf("encoded stream missing H.264 Annex-B start code (%d bytes)", len(h264Stream))
	}
	t.Logf("Encoded %d frames into %d chunks (%d bytes H.264)", numFrames, len(chunks), len(h264Stream))

	if err := enc.Stop(); err != nil {
		t.Fatalf("Encoder.Stop #1: %v", err)
	}
	if err := enc.Stop(); err != nil {
		t.Fatalf("Encoder.Stop #2: %v", err)
	}

	decoderPath := findCodecDevice(t, false)
	if decoderPath == "" {
		return
	}

	dec, err := device.OpenDecoder(decoderPath, device.DecoderConfig{
		InputFormat: v4l2.PixFormat{
			PixelFormat: v4l2.PixelFmtH264,
			SizeImage:   uint32(len(h264Stream) + 4096),
		},
		OutputFormat: v4l2.PixFormat{
			PixelFormat: v4l2.PixelFmtYUV420,
		},
		InputBufferCount:  4,
		OutputBufferCount: 4,
	})
	if err != nil {
		t.Fatalf("OpenDecoder(%s): %v", decoderPath, err)
	}
	defer dec.Close()

	decCtx, decCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer decCancel()

	if err := dec.Start(decCtx); err != nil {
		t.Fatalf("Decoder.Start: %v", err)
	}

	go func() {
		for _, ch := range chunks {
			select {
			case dec.GetInput() <- ch:
			case <-decCtx.Done():
				return
			}
		}
		_ = dec.Drain()
	}()

	decodedFrames := 0
	decOutCh := dec.GetOutput()
	decResCh := dec.GetResolutionChanges()
	decErrCh := dec.GetError()
readDec:
	for {
		select {
		case frame, ok := <-decOutCh:
			if !ok {
				break readDec
			}
			if len(frame) > 0 {
				decodedFrames++
			}
		case chg, ok := <-decResCh:
			if !ok {
				decResCh = nil
				continue
			}
			t.Logf("Decoder resolution change: %dx%d (fmt=0x%x)", chg.Width, chg.Height, chg.PixelFormat)
		case err, ok := <-decErrCh:
			if !ok {
				decErrCh = nil
				continue
			}
			if err != nil {
				t.Fatalf("Decoder error: %v", err)
			}
		case <-decCtx.Done():
			t.Fatalf("timed out decoding stream: %v", decCtx.Err())
		}
	}

	if decodedFrames == 0 {
		t.Fatal("expected at least 1 decoded frame from hardware decoder")
	}
	t.Logf("Decoded %d raw frames", decodedFrames)

	if err := dec.Stop(); err != nil {
		t.Fatalf("Decoder.Stop #1: %v", err)
	}
	if err := dec.Stop(); err != nil {
		t.Fatalf("Decoder.Stop #2: %v", err)
	}
}
