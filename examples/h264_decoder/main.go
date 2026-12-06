// h264_decoder demonstrates hardware H.264 decoding using the V4L2 stateful codec API.
//
// Usage:
//
//	./h264_decoder -d /dev/video10 -i input.h264 -o frames/
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vladimirvivien/go4vl/device"
	"github.com/vladimirvivien/go4vl/v4l2"
)

var (
	decoderPath = flag.String("d", "/dev/video10", "decoder device path")
	inputFile   = flag.String("i", "input.h264", "input H.264 file")
	outputDir   = flag.String("o", "frames", "output directory for decoded frames")
	maxFrames   = flag.Int("n", 0, "max frames to decode (0 = all)")
	chunkSize   = flag.Int("s", 65536, "read chunk size in bytes")
	pixFmtFlag  = flag.String("pixfmt", "nv12", "decoded raw pixel format: nv12 or yu12")
)

func main() {
	flag.Parse()

	fmt.Println("H.264 Hardware Decoder Example")
	fmt.Println("==============================")
	fmt.Println()

	rawFmt, err := parsePixFormat(*pixFmtFlag)
	if err != nil {
		fmt.Printf("Invalid pixel format: %v\n", err)
		os.Exit(1)
	}

	if _, err := os.Stat(*decoderPath); os.IsNotExist(err) {
		fmt.Printf("Decoder device %s not found.\n", *decoderPath)
		fmt.Println("\nHardware decoders are typically available at:")
		fmt.Println("  - Raspberry Pi (VideoCore): /dev/video10")
		fmt.Println("  - Rockchip RK3399: /dev/video0 (rkvdec)")
		fmt.Println("  - Inspect nodes with: v4l2-ctl --list-devices")
		os.Exit(1)
	}

	if _, err := os.Stat(*inputFile); os.IsNotExist(err) {
		fmt.Printf("Input file %s not found.\n", *inputFile)
		os.Exit(1)
	}

	if err := os.MkdirAll(*outputDir, 0o755); err != nil {
		fmt.Printf("Failed to create output directory: %v\n", err)
		os.Exit(1)
	}

	inFile, err := os.Open(*inputFile)
	if err != nil {
		fmt.Printf("Failed to open input file: %v\n", err)
		os.Exit(1)
	}
	defer inFile.Close()

	fileInfo, _ := inFile.Stat()
	fmt.Printf("Input: %s (%.2f MB)\n", *inputFile, float64(fileInfo.Size())/(1024*1024))

	decoder, err := openDecoder(rawFmt)
	if err != nil {
		fmt.Printf("Failed to open decoder: %v\n", err)
		os.Exit(1)
	}
	defer decoder.Close()

	fmt.Printf("Decoder: %s\n", decoder.Capability().Card)
	fmt.Printf("Output: %s/\n", *outputDir)
	fmt.Println()

	decCtx, decCancel := context.WithCancel(context.Background())
	defer decCancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		fmt.Println("\nInterrupted, stopping...")
		decCancel()
	}()

	if err := runDecoder(decCtx, decoder, inFile); err != nil {
		fmt.Printf("Decoding failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("\nDecoding complete!")
}

func parsePixFormat(raw string) (v4l2.FourCCType, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "nv12":
		return v4l2.PixelFmtNV12, nil
	case "yu12", "i420", "yuv420":
		return v4l2.PixelFmtYUV420, nil
	default:
		return 0, fmt.Errorf("unsupported -pixfmt %q (use nv12 or yu12)", raw)
	}
}

func openDecoder(rawFmt v4l2.FourCCType) (*device.Decoder, error) {
	return device.OpenDecoder(*decoderPath, device.DecoderConfig{
		InputFormat: v4l2.PixFormat{
			PixelFormat: v4l2.PixelFmtH264,
			SizeImage:   uint32(max(*chunkSize, 65536)),
		},
		OutputFormat: v4l2.PixFormat{
			PixelFormat: rawFmt,
		},
		InputBufferCount:  8,
		OutputBufferCount: 4,
	})
}

func runDecoder(decCtx context.Context, decoder *device.Decoder, inFile *os.File) error {
	if err := decoder.Start(decCtx); err != nil {
		return fmt.Errorf("start decoder: %w", err)
	}
	defer decoder.Stop()

	readCtx, readCancel := context.WithCancel(decCtx)
	defer readCancel()

	var bytesRead atomic.Int64
	readErrCh := make(chan error, 1)

	fmt.Println("Decoding... (Ctrl+C to stop)")

	var prodWg sync.WaitGroup
	prodWg.Add(1)
	go func() {
		defer prodWg.Done()
		chunk := make([]byte, max(*chunkSize, 1024))
		for {
			n, err := inFile.Read(chunk)
			if n > 0 {
				bytesRead.Add(int64(n))
				// Copy each chunk before sending so subsequent reads do not overwrite queued bytes.
				data := make([]byte, n)
				copy(data, chunk[:n])

				select {
				case decoder.GetInput() <- data:
				case <-readCtx.Done():
					return
				}
			}
			if err == io.EOF {
				if derr := decoder.Drain(); derr != nil && readCtx.Err() == nil {
					readErrCh <- fmt.Errorf("drain decoder: %w", derr)
				}
				return
			}
			if err != nil {
				readErrCh <- fmt.Errorf("read input: %w", err)
				return
			}
		}
	}()

	frameCount := 0
	startTime := time.Now()
	decOutCh := decoder.GetOutput()
	decResCh := decoder.GetResolutionChanges()
	decErrCh := decoder.GetError()

readLoop:
	for {
		select {
		case <-decCtx.Done():
			break readLoop

		case err := <-readErrCh:
			readCancel()
			prodWg.Wait()
			return err

		case frame, ok := <-decOutCh:
			if !ok {
				break readLoop
			}
			if len(frame) == 0 {
				continue
			}

			if err := saveFrame(frame, frameCount); err != nil {
				readCancel()
				prodWg.Wait()
				return fmt.Errorf("save frame: %w", err)
			}
			frameCount++

			elapsed := time.Since(startTime).Seconds()
			if elapsed > 0 {
				fpsRate := float64(frameCount) / elapsed
				fmt.Printf("\rFrames: %d, FPS: %.1f, Read: %.2f MB  ",
					frameCount, fpsRate, float64(bytesRead.Load())/(1024*1024))
			}

			if *maxFrames > 0 && frameCount >= *maxFrames {
				fmt.Printf("\nReached max frames limit (%d)\n", *maxFrames)
				readCancel()
				break readLoop
			}

		case change, ok := <-decResCh:
			if !ok {
				decResCh = nil
				continue
			}
			fmt.Printf("\nResolution change: %dx%d (%s)\n",
				change.Width, change.Height,
				v4l2.PixelFormats[change.PixelFormat])

		case err, ok := <-decErrCh:
			if !ok {
				decErrCh = nil
				continue
			}
			if err != nil {
				readCancel()
				prodWg.Wait()
				return fmt.Errorf("decoder error: %w", err)
			}
		}
	}

	readCancel()
	prodWg.Wait()
	return nil
}

func saveFrame(data []byte, index int) error {
	filename := filepath.Join(*outputDir, fmt.Sprintf("frame_%04d.raw", index))
	return os.WriteFile(filename, data, 0o644)
}
