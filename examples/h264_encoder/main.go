// h264_encoder demonstrates hardware H.264 encoding using the V4L2 stateful codec API.
//
// Usage:
//
//	./h264_encoder -e /dev/video11 -c /dev/video0 -o output.h264 -t 10
//	./h264_encoder -e /dev/video11 -synthetic -pixfmt yu12 -w 640 -h 480 -o output.h264 -t 5
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/vladimirvivien/go4vl/device"
	"github.com/vladimirvivien/go4vl/v4l2"
)

var (
	encoderPath = flag.String("e", "/dev/video11", "encoder device path")
	cameraPath  = flag.String("c", "/dev/video0", "camera device path")
	outputFile  = flag.String("o", "output.h264", "output file path")
	duration    = flag.Int("t", 10, "recording duration in seconds")
	width       = flag.Uint("w", 1280, "video width")
	height      = flag.Uint("h", 720, "video height")
	fps         = flag.Uint("f", 30, "frames per second")
	bitrate     = flag.Uint("b", 2000000, "bitrate in bits per second")
	pixFmtFlag  = flag.String("pixfmt", "nv12", "raw pixel format: nv12 or yu12")
	synthetic   = flag.Bool("synthetic", false, "generate synthetic test frames instead of opening a camera")
)

func main() {
	flag.Parse()

	fmt.Println("H.264 Hardware Encoder Example")
	fmt.Println("==============================")
	fmt.Println()

	rawFmt, err := parsePixFormat(*pixFmtFlag)
	if err != nil {
		fmt.Printf("Invalid pixel format: %v\n", err)
		os.Exit(1)
	}

	if _, err := os.Stat(*encoderPath); os.IsNotExist(err) {
		fmt.Printf("Encoder device %s not found.\n", *encoderPath)
		fmt.Println("\nHardware encoders are typically available at:")
		fmt.Println("  - Raspberry Pi (VideoCore): /dev/video11")
		fmt.Println("  - Rockchip RK3399: /dev/video1 (rkvenc)")
		fmt.Println("  - Inspect nodes with: v4l2-ctl --list-devices")
		os.Exit(1)
	}

	var camera *device.Device
	if !*synthetic {
		camera, err = openCamera(rawFmt)
		if err != nil {
			fmt.Printf("Failed to open camera: %v\n", err)
			os.Exit(1)
		}
		defer camera.Close()

		fmt.Printf("Camera: %s\n", camera.Capability().Card)
		fmt.Printf("  Format: %dx%d\n", *width, *height)
	} else {
		fmt.Printf("Source: synthetic %dx%d @ %d fps\n", *width, *height, *fps)
	}

	encoder, err := openEncoder(rawFmt)
	if err != nil {
		fmt.Printf("Failed to open encoder: %v\n", err)
		os.Exit(1)
	}
	defer encoder.Close()

	fmt.Printf("Encoder: %s\n", encoder.Capability().Card)
	fmt.Printf("  Input: %s\n", v4l2.PixelFormats[encoder.GetInputFormat().PixelFormat])
	fmt.Printf("  Output: %s\n", v4l2.PixelFormats[encoder.GetOutputFormat().PixelFormat])
	fmt.Printf("  Bitrate: %d bps\n", *bitrate)

	outFile, err := os.Create(*outputFile)
	if err != nil {
		fmt.Printf("Failed to create output file: %v\n", err)
		os.Exit(1)
	}
	defer outFile.Close()

	fmt.Printf("\nOutput: %s\n", *outputFile)
	fmt.Printf("Duration: %d seconds\n", *duration)
	fmt.Println()

	captureCtx, captureCancel := context.WithTimeout(context.Background(), time.Duration(*duration)*time.Second)
	defer captureCancel()

	// Keep an outer encoder context with drain headroom after capture stops.
	encCtx, encCancel := context.WithTimeout(context.Background(), time.Duration(*duration)*time.Second+5*time.Second)
	defer encCancel()

	sigChan := make(chan os.Signal, 2)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		fmt.Println("\nInterrupted, draining encoder...")
		captureCancel()
		<-sigChan
		fmt.Println("\nSecond interrupt, stopping immediately...")
		encCancel()
	}()

	if err := runEncoder(captureCtx, encCtx, encCancel, camera, encoder, rawFmt, outFile); err != nil {
		fmt.Printf("Encoding failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("\nEncoding complete!")

	if info, err := outFile.Stat(); err == nil {
		fmt.Printf("Output file size: %.2f MB\n", float64(info.Size())/(1024*1024))
	}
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

func openCamera(pixFmt v4l2.FourCCType) (*device.Device, error) {
	return device.Open(*cameraPath,
		device.WithPixFormat(v4l2.PixFormat{
			Width:       uint32(*width),
			Height:      uint32(*height),
			PixelFormat: pixFmt,
		}),
		device.WithFPS(uint32(*fps)),
		device.WithBufferSize(4),
	)
}

func openEncoder(pixFmt v4l2.FourCCType) (*device.Encoder, error) {
	return device.OpenEncoder(*encoderPath, device.EncoderConfig{
		InputFormat: v4l2.PixFormat{
			Width:       uint32(*width),
			Height:      uint32(*height),
			PixelFormat: pixFmt,
		},
		OutputFormat: v4l2.PixFormat{
			PixelFormat: v4l2.PixelFmtH264,
		},
		Bitrate:           uint32(*bitrate),
		InputBufferCount:  4,
		OutputBufferCount: 4,
	})
}

func runEncoder(
	captureCtx, encCtx context.Context,
	encCancel context.CancelFunc,
	camera *device.Device,
	encoder *device.Encoder,
	rawFmt v4l2.FourCCType,
	outFile *os.File,
) error {
	if camera != nil {
		if err := camera.Start(captureCtx); err != nil {
			return fmt.Errorf("start camera: %w", err)
		}
		defer camera.Stop()
	}

	if err := encoder.Start(encCtx); err != nil {
		return fmt.Errorf("start encoder: %w", err)
	}
	defer encoder.Stop()

	var frameCount atomic.Int64
	prodErrCh := make(chan error, 1)

	inFmt := encoder.GetInputFormat()
	frameW := int(max(inFmt.Width, uint32(*width)))
	frameH := int(max(inFmt.Height, uint32(*height)))
	frameSize := int(inFmt.SizeImage)
	if frameSize == 0 {
		frameSize = frameW * frameH * 3 / 2
	}

	// Produce frames in a separate goroutine so GetInput sends never block GetOutput reads.
	var prodWg sync.WaitGroup
	prodWg.Add(1)
	go func() {
		defer prodWg.Done()
		defer func() {
			if err := encoder.Drain(); err != nil && encCtx.Err() == nil {
				select {
				case prodErrCh <- fmt.Errorf("drain encoder: %w", err):
				default:
				}
			}
		}()

		if camera != nil {
			for frame, err := range camera.Frames(captureCtx) {
				if err != nil {
					if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
						prodErrCh <- fmt.Errorf("camera capture: %w", err)
					}
					return
				}
				raw := frame.Clone().Data
				select {
				case encoder.GetInput() <- raw:
					frameCount.Add(1)
				case <-captureCtx.Done():
					return
				case <-encCtx.Done():
					return
				}
			}
			return
		}

		frameInterval := time.Second / time.Duration(max(*fps, 1))
		ticker := time.NewTicker(frameInterval)
		defer ticker.Stop()

		for i := 0; ; i++ {
			raw := make([]byte, frameSize)
			fillSyntheticFrame(raw, frameW, frameH, rawFmt, i)

			select {
			case encoder.GetInput() <- raw:
				frameCount.Add(1)
			case <-captureCtx.Done():
				return
			case <-encCtx.Done():
				return
			}

			select {
			case <-ticker.C:
			case <-captureCtx.Done():
				return
			case <-encCtx.Done():
				return
			}
		}
	}()

	fmt.Println("Encoding... (Ctrl+C to stop)")

	var bytesWritten int64
	startTime := time.Now()
	encOutCh := encoder.GetOutput()
	encErrCh := encoder.GetError()

readLoop:
	for {
		select {
		case encoded, ok := <-encOutCh:
			if !ok {
				break readLoop
			}
			n, err := outFile.Write(encoded)
			if err != nil {
				encCancel()
				prodWg.Wait()
				return fmt.Errorf("write output: %w", err)
			}
			bytesWritten += int64(n)

			elapsed := time.Since(startTime).Seconds()
			count := frameCount.Load()
			if count > 0 && elapsed > 0 {
				fpsRate := float64(count) / elapsed
				fmt.Printf("\rFrames: %d, FPS: %.1f, Encoded: %.2f MB  ",
					count, fpsRate, float64(bytesWritten)/(1024*1024))
			}

		case err := <-prodErrCh:
			encCancel()
			prodWg.Wait()
			return err

		case err, ok := <-encErrCh:
			if !ok {
				encErrCh = nil
				continue
			}
			if err != nil {
				encCancel()
				prodWg.Wait()
				return fmt.Errorf("encoder error: %w", err)
			}

		case <-encCtx.Done():
			prodWg.Wait()
			return nil
		}
	}

	prodWg.Wait()
	return nil
}

func fillSyntheticFrame(buf []byte, width, height int, pixFmt v4l2.FourCCType, idx int) {
	ySize := min(width*height, len(buf))
	barX := (idx * 10) % max(width, 1)
	for row := range height {
		off := row * width
		if off >= ySize {
			break
		}
		for col := range width {
			p := off + col
			if p >= ySize {
				break
			}
			val := byte((col*255/max(width-1, 1) + idx*4) & 0xff)
			if col >= barX && col < barX+max(width/12, 4) {
				val = 235
			}
			buf[p] = val
		}
	}
	if ySize >= len(buf) {
		return
	}
	chroma := buf[ySize:]
	uVal := byte(96 + (idx*3)%64)
	vVal := byte(160 - (idx*3)%64)
	if pixFmt == v4l2.PixelFmtNV12 {
		for i := 0; i+1 < len(chroma); i += 2 {
			chroma[i] = uVal
			chroma[i+1] = vVal
		}
		return
	}
	half := len(chroma) / 2
	for i := range half {
		chroma[i] = uVal
	}
	for i := half; i < len(chroma); i++ {
		chroma[i] = vVal
	}
}
