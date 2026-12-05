package device

import (
	"context"
	"fmt"

	"github.com/vladimirvivien/go4vl/v4l2"
)

// Decoder represents a V4L2 stateful video decoder device.
// It provides a high-level interface for hardware-accelerated video decoding.
//
// Decoders accept compressed video (e.g., H.264, HEVC) on the input channel
// and produce raw video frames (e.g., NV12, YUV420) on the output channel.
//
// # Dynamic Resolution Changes
//
// V4L2 decoders can signal resolution changes mid-stream. When this happens:
//  1. The decoder signals via GetResolutionChanges() channel
//  2. Application should stop reading, handle the change, and continue
//
// # Usage
//
//	dec, err := device.OpenDecoder("/dev/video10", device.DecoderConfig{
//	    InputFormat: v4l2.PixFormat{
//	        PixelFormat: v4l2.PixelFmtH264,
//	    },
//	    OutputFormat: v4l2.PixFormat{
//	        PixelFormat: v4l2.PixelFmtNV12,
//	    },
//	})
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer dec.Close()
//
//	if err := dec.Start(ctx); err != nil {
//	    log.Fatal(err)
//	}
//
//	// Send encoded data
//	dec.GetInput() <- encodedData
//
//	// Receive decoded frames
//	frame := <-dec.GetOutput()
//
// # Concurrency Safety
//
// The Decoder is safe for concurrent use:
//   - GetInput() returns a channel for sending data (multiple writers OK)
//   - GetOutput() returns a channel for receiving frames (multiple readers OK)
//   - Start/Stop/Flush/Drain/Close should be called from a single goroutine
type Decoder struct {
	codec  *m2mCodec
	config DecoderConfig
}

// ResolutionChange describes a detected resolution change in the stream.
type ResolutionChange struct {
	// Width is the new frame width
	Width uint32
	// Height is the new frame height
	Height uint32
	// PixelFormat is the new output pixel format
	PixelFormat v4l2.FourCCType
}

// DecoderConfig holds configuration for opening a decoder device.
type DecoderConfig struct {
	// InputFormat specifies the compressed video format (e.g., H.264, HEVC).
	// PixelFormat is required.
	InputFormat v4l2.PixFormat

	// OutputFormat specifies the raw video output format (e.g., NV12, I420).
	// PixelFormat defaults to NV12 if not set. Width/Height are set by decoder.
	OutputFormat v4l2.PixFormat

	// InputBufferCount is the number of input buffers to allocate.
	// Default is 8 if not specified (decoders typically need more input buffers).
	InputBufferCount uint32

	// OutputBufferCount is the number of output buffers to allocate.
	// Default is 4 if not specified.
	OutputBufferCount uint32
}

// OpenDecoder opens a V4L2 decoder device and configures it for decoding.
//
// Parameters:
//   - path: Device path (e.g., "/dev/video10")
//   - config: Decoder configuration
//
// Returns:
//   - *Decoder: Configured decoder ready for Start()
//   - error: If the device cannot be opened or configured
//
// The decoder must be started with Start() before sending data.
// Call Close() when done to release resources.
func OpenDecoder(path string, config DecoderConfig) (*Decoder, error) {
	fd, err := v4l2.OpenDevice(path, openDeviceFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("decoder open: %w", err)
	}

	sess, err := v4l2.NewM2M(fd)
	if err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("decoder open: %w", err)
	}

	cap := sess.Capability()
	if !cap.IsDecoderSupported() {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("decoder open: device %s is not a decoder", path)
	}
	if !cap.IsStreamingSupported() {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("decoder open: device does not support streaming")
	}

	inputBufCount := config.InputBufferCount
	if inputBufCount == 0 {
		inputBufCount = 8 // Decoders typically need more input buffers
	}
	outputBufCount := config.OutputBufferCount
	if outputBufCount == 0 {
		outputBufCount = 4
	}

	outBufType := v4l2.BufTypeVideoOutput
	if cap.IsM2MMPlaneSupported() {
		outBufType = v4l2.BufTypeVideoOutputMPlane
	}

	actualInput, inPlanes, err := setM2MFormat(fd, outBufType, config.InputFormat)
	if err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("decoder open: set input format: %w", err)
	}

	sm := v4l2.NewCodecStateMachine(v4l2.CodecTypeDecoder)
	if err := sm.Initialize(); err != nil {
		_ = v4l2.CloseDevice(fd)
		return nil, fmt.Errorf("decoder open: %w", err)
	}

	backend := newV4L2M2MBackend(sess, true, config.OutputFormat, inPlanes, 0)
	codec := &m2mCodec{
		path:                  path,
		backend:               backend,
		stateMachine:          sm,
		isDecoder:             true,
		inputFormat:           actualInput,
		desiredInputBufCount:  inputBufCount,
		desiredOutputBufCount: outputBufCount,
	}

	return &Decoder{
		codec:  codec,
		config: config,
	}, nil
}

// Start begins decoding. Call this after OpenDecoder and before sending data.
//
// Parameters:
//   - ctx: Context for cancellation
//
// Returns:
//   - error: If decoding cannot be started
//
// After Start returns successfully:
//   - Send compressed data to GetInput()
//   - Receive decoded frames from GetOutput()
//   - Monitor GetResolutionChanges() for resolution changes
//   - Monitor GetError() for streaming errors
func (dec *Decoder) Start(ctx context.Context) error {
	if dec.codec == nil {
		return fmt.Errorf("decoder start: uninitialized decoder")
	}
	return dec.codec.start(ctx)
}

// Flush flushes the decoder for seeking.
// This discards all pending data and resets the decoder state.
func (dec *Decoder) Flush() error {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.flush()
}

// Drain signals the decoder to finish decoding all queued data.
// Call this before Stop() for a clean shutdown.
//
// After Drain():
//   - No new data should be sent to GetInput()
//   - Continue reading from GetOutput() until the channel closes
//   - The decoder will signal EOS when all data is decoded
func (dec *Decoder) Drain() error {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.drain()
}

// Stop stops the decoder immediately without draining.
// Use Drain() first for a graceful shutdown.
func (dec *Decoder) Stop() error {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.stop()
}

// Close closes the decoder and releases all resources.
func (dec *Decoder) Close() error {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.close()
}

// GetInput returns a channel for sending compressed data to decode.
// Data should be in the configured input format (e.g., H.264 NAL units).
func (dec *Decoder) GetInput() chan<- []byte {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.getInput()
}

// GetOutput returns a channel for receiving decoded frames.
// Frames are in the configured output format (e.g., NV12).
func (dec *Decoder) GetOutput() <-chan []byte {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.getOutput()
}

// GetError returns a channel for receiving decoding errors.
func (dec *Decoder) GetError() <-chan error {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.getError()
}

// GetResolutionChanges returns a channel for resolution change notifications.
// The decoder signals on this channel when the stream resolution changes.
func (dec *Decoder) GetResolutionChanges() <-chan ResolutionChange {
	if dec.codec == nil {
		return nil
	}
	return dec.codec.getResolutionChanges()
}

// GetState returns the current decoder state.
func (dec *Decoder) GetState() v4l2.CodecState {
	if dec.codec == nil || dec.codec.stateMachine == nil {
		return v4l2.CodecStateUninitialized
	}
	return dec.codec.stateMachine.GetState()
}

// GetInputFormat returns the configured input format.
func (dec *Decoder) GetInputFormat() v4l2.PixFormat {
	if dec.codec == nil {
		return v4l2.PixFormat{}
	}
	return dec.codec.getInputFormat()
}

// GetOutputFormat returns the current output format.
// This may change during decoding due to resolution changes.
func (dec *Decoder) GetOutputFormat() v4l2.PixFormat {
	if dec.codec == nil {
		return v4l2.PixFormat{}
	}
	return dec.codec.getOutputFormat()
}

// Fd returns the underlying file descriptor.
func (dec *Decoder) Fd() uintptr {
	if dec.codec == nil || dec.codec.backend == nil {
		return 0
	}
	return dec.codec.backend.fd()
}

// Capability returns the device capabilities.
func (dec *Decoder) Capability() v4l2.Capability {
	if dec.codec == nil || dec.codec.backend == nil {
		return v4l2.Capability{}
	}
	return dec.codec.backend.cap()
}
