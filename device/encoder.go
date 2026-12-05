package device

import (
	"context"
	"fmt"

	"github.com/vladimirvivien/go4vl/v4l2"
)

// Encoder represents a V4L2 stateful video encoder device.
// It provides a high-level interface for hardware-accelerated video encoding.
//
// Encoders accept raw video frames (e.g., NV12, YUV420) on the input channel
// and produce compressed video (e.g., H.264, HEVC) on the output channel.
//
// # Usage
//
//	enc, err := device.OpenEncoder("/dev/video11", device.EncoderConfig{
//	    InputFormat: v4l2.PixFormat{
//	        Width:       1920,
//	        Height:      1080,
//	        PixelFormat: v4l2.PixelFmtNV12,
//	    },
//	    OutputFormat: v4l2.PixFormat{
//	        PixelFormat: v4l2.PixelFmtH264,
//	    },
//	    Bitrate: 4000000, // 4 Mbps
//	})
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer enc.Close()
//
//	if err := enc.Start(ctx); err != nil {
//	    log.Fatal(err)
//	}
//
//	// Send frames to encode
//	enc.GetInput() <- rawFrame
//
//	// Receive encoded data
//	encodedData := <-enc.GetOutput()
//
// # Concurrency Safety
//
// The Encoder is safe for concurrent use:
//   - GetInput() returns a channel for sending frames (multiple writers OK)
//   - GetOutput() returns a channel for receiving encoded data (multiple readers OK)
//   - Start/Stop/Drain/Close should be called from a single goroutine
type Encoder struct {
	codec  *m2mCodec
	config EncoderConfig
}

// EncoderConfig holds configuration for opening an encoder device.
type EncoderConfig struct {
	// InputFormat specifies the raw video format (e.g., NV12, I420).
	// Width and Height are required. PixelFormat defaults to NV12 if not set.
	InputFormat v4l2.PixFormat

	// OutputFormat specifies the compressed video format (e.g., H.264, HEVC).
	// PixelFormat is required. Width/Height are inherited from InputFormat.
	OutputFormat v4l2.PixFormat

	// Bitrate in bits per second (e.g., 4000000 for 4 Mbps).
	// If zero, the driver's default is used.
	Bitrate uint32

	// GOPSize is the number of frames between keyframes.
	// If zero, the driver's default is used.
	GOPSize uint32

	// Profile specifies the encoding profile (codec-specific).
	// For H.264: 66=Baseline, 77=Main, 100=High
	Profile uint32

	// Level specifies the encoding level (codec-specific).
	Level uint32

	// InputBufferCount is the number of input buffers to allocate.
	// Default is 4 if not specified.
	InputBufferCount uint32

	// OutputBufferCount is the number of output buffers to allocate.
	// Default is 4 if not specified.
	OutputBufferCount uint32
}

// OpenEncoder opens a V4L2 encoder device and configures it for encoding.
//
// Parameters:
//   - path: Device path (e.g., "/dev/video11")
//   - config: Encoder configuration
//
// Returns:
//   - *Encoder: Configured encoder ready for Start()
//   - error: If the device cannot be opened or configured
//
// The encoder must be started with Start() before sending frames.
// Call Close() when done to release resources.
func OpenEncoder(path string, config EncoderConfig) (*Encoder, error) {
	fd, err := v4l2.OpenDevice(path, openDeviceFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("encoder open: %w", err)
	}

	sess, err := v4l2.NewM2M(fd)
	if err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("encoder open: device %s is not an encoder: %w", path, err)
	}

	cap := sess.Capability()
	if !cap.IsEncoderSupported() {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("encoder open: device %s is not an encoder", path)
	}
	if !cap.IsStreamingSupported() {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("encoder open: device does not support streaming")
	}

	inputBufCount := config.InputBufferCount
	if inputBufCount == 0 {
		inputBufCount = 4
	}
	outputBufCount := config.OutputBufferCount
	if outputBufCount == 0 {
		outputBufCount = 4
	}

	outBufType := v4l2.BufTypeVideoOutput
	capBufType := v4l2.BufTypeVideoCapture
	if cap.IsM2MMPlaneSupported() {
		outBufType = v4l2.BufTypeVideoOutputMPlane
		capBufType = v4l2.BufTypeVideoCaptureMPlane
	}

	inFmt := config.InputFormat
	if inFmt.PixelFormat == 0 {
		inFmt.PixelFormat = v4l2.PixelFmtNV12
	}
	actualInput, inPlanes, err := setM2MFormat(fd, outBufType, inFmt)
	if err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("encoder open: set input format: %w", err)
	}

	outFmt := config.OutputFormat
	if outFmt.Width == 0 {
		outFmt.Width = actualInput.Width
	}
	if outFmt.Height == 0 {
		outFmt.Height = actualInput.Height
	}
	actualOutput, capPlanes, err := setM2MFormat(fd, capBufType, outFmt)
	if err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("encoder open: set output format: %w", err)
	}

	applyEncoderControls(fd, config)

	sm := v4l2.NewCodecStateMachine(v4l2.CodecTypeEncoder)
	if err := sm.Initialize(); err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("encoder open: %w", err)
	}

	backend := newV4L2M2MBackend(sess, false, actualOutput, inPlanes, capPlanes)
	codec := &m2mCodec{
		path:                  path,
		backend:               backend,
		stateMachine:          sm,
		isDecoder:             false,
		inputFormat:           actualInput,
		outputFormat:          actualOutput,
		desiredInputBufCount:  inputBufCount,
		desiredOutputBufCount: outputBufCount,
	}

	return &Encoder{
		codec:  codec,
		config: config,
	}, nil
}

// Start begins encoding. Call this after OpenEncoder and before sending frames.
//
// Parameters:
//   - ctx: Context for cancellation
//
// Returns:
//   - error: If encoding cannot be started
//
// After Start returns successfully:
//   - Send raw frames to GetInput()
//   - Receive encoded data from GetOutput()
//   - Monitor GetError() for streaming errors
func (enc *Encoder) Start(ctx context.Context) error {
	if enc.codec == nil {
		return fmt.Errorf("encoder start: uninitialized encoder")
	}
	return enc.codec.start(ctx)
}

// Drain signals the encoder to finish encoding all queued frames.
// Call this before Stop() for a clean shutdown.
//
// After Drain():
//   - No new frames should be sent to GetInput()
//   - Continue reading from GetOutput() until the channel closes
//   - The encoder will signal EOS when all frames are encoded
func (enc *Encoder) Drain() error {
	if enc.codec == nil {
		return nil
	}
	return enc.codec.drain()
}

// Stop stops the encoder immediately without draining.
// Use Drain() first for a graceful shutdown.
func (enc *Encoder) Stop() error {
	if enc.codec == nil {
		return nil
	}
	return enc.codec.stop()
}

// Close closes the encoder and releases all resources.
func (enc *Encoder) Close() error {
	if enc.codec == nil {
		return nil
	}
	return enc.codec.close()
}

// GetInput returns a channel for sending raw frames to encode.
// Frames should be in the configured input format (e.g., NV12).
func (enc *Encoder) GetInput() chan<- []byte {
	if enc.codec == nil {
		return nil
	}
	return enc.codec.getInput()
}

// GetOutput returns a channel for receiving encoded data.
// Data is in the configured output format (e.g., H.264 NAL units).
func (enc *Encoder) GetOutput() <-chan []byte {
	if enc.codec == nil {
		return nil
	}
	return enc.codec.getOutput()
}

// GetError returns a channel for receiving encoding errors.
func (enc *Encoder) GetError() <-chan error {
	if enc.codec == nil {
		return nil
	}
	return enc.codec.getError()
}

// GetState returns the current encoder state.
func (enc *Encoder) GetState() v4l2.CodecState {
	if enc.codec == nil || enc.codec.stateMachine == nil {
		return v4l2.CodecStateUninitialized
	}
	return enc.codec.stateMachine.GetState()
}

// GetInputFormat returns the configured input format.
func (enc *Encoder) GetInputFormat() v4l2.PixFormat {
	if enc.codec == nil {
		return v4l2.PixFormat{}
	}
	return enc.codec.getInputFormat()
}

// GetOutputFormat returns the configured output format.
func (enc *Encoder) GetOutputFormat() v4l2.PixFormat {
	if enc.codec == nil {
		return v4l2.PixFormat{}
	}
	return enc.codec.getOutputFormat()
}

// Fd returns the underlying file descriptor.
func (enc *Encoder) Fd() uintptr {
	if enc.codec == nil || enc.codec.backend == nil {
		return 0
	}
	return enc.codec.backend.fd()
}

// Capability returns the device capabilities.
func (enc *Encoder) Capability() v4l2.Capability {
	if enc.codec == nil || enc.codec.backend == nil {
		return v4l2.Capability{}
	}
	return enc.codec.backend.cap()
}
