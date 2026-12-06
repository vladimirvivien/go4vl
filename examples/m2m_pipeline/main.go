// m2m_pipeline demonstrates low-level V4L2 memory-to-memory (M2M) streaming
// using v4l2.M2MSession and v4l2.Poller in a single event-driven goroutine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vladimirvivien/go4vl/v4l2"
	sys "golang.org/x/sys/unix"
)

func main() {
	devPath := flag.String("d", "auto", "V4L2 M2M device path (or 'auto' to discover)")
	width := flag.Uint("w", 640, "frame width")
	height := flag.Uint("h", 480, "frame height")
	inFmtFlag := flag.String("in-fmt", "", "optional OUTPUT FourCC or alias (e.g., RGB3, YUYV, YU12, NV12)")
	outFmtFlag := flag.String("out-fmt", "", "optional CAPTURE FourCC or alias (e.g., RGB3, YUYV, YU12, NV12)")
	numFrames := flag.Int("n", 10, "number of frames to process")
	bufCount := flag.Uint("b", 4, "MMAP buffers per queue")
	outFile := flag.String("o", "", "optional file path for the last processed CAPTURE frame")
	timeout := flag.Duration("timeout", 10*time.Second, "pipeline timeout")
	listOnly := flag.Bool("list", false, "inspect capabilities and formats without streaming")
	flag.Parse()

	if !*listOnly && *numFrames <= 0 {
		log.Fatalf("-n must be greater than 0 (got %d)", *numFrames)
	}
	if *bufCount == 0 {
		log.Fatalf("-b must be greater than 0")
	}

	wantInFmt, err := parseFourCCFlag(*inFmtFlag)
	if err != nil {
		log.Fatalf("invalid -in-fmt: %v", err)
	}
	wantOutFmt, err := parseFourCCFlag(*outFmtFlag)
	if err != nil {
		log.Fatalf("invalid -out-fmt: %v", err)
	}

	targetPath := *devPath
	if targetPath == "auto" {
		var ok bool
		targetPath, ok = discoverM2MDevice()
		if !ok {
			log.Fatal("no V4L2 M2M device found; pass -d /dev/videoX or load vim2m (sudo modprobe vim2m)")
		}
	}

	sess, err := v4l2.OpenM2M(targetPath)
	if err != nil {
		log.Fatalf("open M2M %s: %v", targetPath, err)
	}
	defer sess.Close()

	cap := sess.Capability()
	outType, capType := queueTypesForCap(cap)

	fmt.Printf("M2M Device: %s (%s, driver=%s, bus=%s, mplane=%v)\n",
		targetPath, cap.Card, cap.Driver, cap.BusInfo, cap.IsM2MMPlaneSupported())

	if *listOnly {
		printQueueInfo(sess.Fd(), "OUTPUT ", outType)
		printQueueInfo(sess.Fd(), "CAPTURE", capType)
		return
	}

	inW, inH, inFmt, outPlanes, err := configureQueueFormat(sess.Fd(), outType, uint32(*width), uint32(*height), wantInFmt)
	if err != nil {
		log.Fatalf("configure OUTPUT format: %v", err)
	}
	capW, capH, capFmt, capPlanes, err := configureQueueFormat(sess.Fd(), capType, uint32(*width), uint32(*height), wantOutFmt)
	if err != nil {
		log.Fatalf("configure CAPTURE format: %v", err)
	}

	fmt.Printf("Negotiated OUTPUT : %dx%d %s (planes=%d)\n", inW, inH, formatFourCC(inFmt), outPlanes)
	fmt.Printf("Negotiated CAPTURE: %dx%d %s (planes=%d)\n", capW, capH, formatFourCC(capFmt), capPlanes)

	if err := sess.SetupOutput(v4l2.M2MQueueConfig{
		BufType:   outType,
		Memory:    v4l2.IOTypeMMAP,
		Count:     uint32(*bufCount),
		NumPlanes: outPlanes,
	}); err != nil {
		log.Fatalf("setup OUTPUT queue: %v", err)
	}
	if err := sess.SetupCapture(v4l2.M2MQueueConfig{
		BufType:   capType,
		Memory:    v4l2.IOTypeMMAP,
		Count:     uint32(*bufCount),
		NumPlanes: capPlanes,
	}); err != nil {
		log.Fatalf("setup CAPTURE queue: %v", err)
	}

	// Best-effort event subscriptions; some transform drivers do not emit codec events.
	_ = sess.SubscribeSourceChange()
	_ = sess.SubscribeEOS()

	for i := uint32(0); i < sess.Capture.Count; i++ {
		if err := queueCaptureBuffer(sess, i); err != nil {
			log.Fatalf("pre-queue CAPTURE buffer %d: %v", i, err)
		}
	}

	if err := sess.StartOutput(); err != nil {
		log.Fatalf("start OUTPUT queue: %v", err)
	}
	if err := sess.StartCapture(); err != nil {
		log.Fatalf("start CAPTURE queue: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	start := time.Now()
	totalBytes, lastFrame, err := runPollLoop(ctx, sess, *numFrames, *outFile != "")
	if err != nil {
		log.Fatalf("m2m pipeline failed: %v", err)
	}
	elapsed := time.Since(start)

	if *outFile != "" && len(lastFrame) > 0 {
		if err := os.WriteFile(*outFile, lastFrame, 0o644); err != nil {
			log.Fatalf("write %s: %v", *outFile, err)
		}
		fmt.Printf("Saved final CAPTURE frame (%d bytes) to %s\n", len(lastFrame), *outFile)
	}

	fps := float64(*numFrames) / elapsed.Seconds()
	fmt.Printf("Processed %d frames (%d bytes) in %v (%.1f fps)\n",
		*numFrames, totalBytes, elapsed.Round(time.Millisecond), fps)
}

func queueTypesForCap(cap v4l2.Capability) (outType, capType v4l2.BufType) {
	if cap.IsM2MMPlaneSupported() {
		return v4l2.BufTypeVideoOutputMPlane, v4l2.BufTypeVideoCaptureMPlane
	}
	return v4l2.BufTypeVideoOutput, v4l2.BufTypeVideoCapture
}

func parseFourCCFlag(raw string) (v4l2.FourCCType, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	switch strings.ToLower(s) {
	case "rgb24", "rgb3":
		return v4l2.PixelFmtRGB24, nil
	case "bgr24", "bgr3":
		return v4l2.PixelFmtBGR24, nil
	case "yuyv":
		return v4l2.PixelFmtYUYV, nil
	case "yu12", "i420", "yuv420":
		return v4l2.PixelFmtYUV420, nil
	case "nv12":
		return v4l2.PixelFmtNV12, nil
	}
	if len(s) != 4 {
		return 0, fmt.Errorf("expected 4-character FourCC code, got %q", raw)
	}
	return v4l2.FourCCType(s[0]) |
		v4l2.FourCCType(s[1])<<8 |
		v4l2.FourCCType(s[2])<<16 |
		v4l2.FourCCType(s[3])<<24, nil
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

func formatFourCC(fcc v4l2.FourCCType) string {
	code := fourCCToString(fcc)
	if desc, ok := v4l2.PixelFormats[fcc]; ok {
		return fmt.Sprintf("%s (%s)", code, desc)
	}
	return code
}

func discoverM2MDevice() (string, bool) {
	paths, err := filepath.Glob("/dev/video*")
	if err != nil || len(paths) == 0 {
		return "", false
	}
	sort.Slice(paths, func(i, j int) bool {
		ni, ei := strconv.Atoi(strings.TrimPrefix(paths[i], "/dev/video"))
		nj, ej := strconv.Atoi(strings.TrimPrefix(paths[j], "/dev/video"))
		if ei == nil && ej == nil {
			return ni < nj
		}
		return paths[i] < paths[j]
	})

	fallback := ""
	for _, path := range paths {
		sess, err := v4l2.OpenM2M(path)
		if err != nil {
			continue
		}
		outType, capType := queueTypesForCap(sess.Capability())
		outHasRaw := hasUncompressedFormat(sess.Fd(), outType)
		capHasRaw := hasUncompressedFormat(sess.Fd(), capType)
		_ = sess.Close()

		if outHasRaw && capHasRaw {
			return path, true
		}
		if fallback == "" {
			fallback = path
		}
	}
	return fallback, fallback != ""
}

func hasUncompressedFormat(fd uintptr, bufType v4l2.BufType) bool {
	descs, err := v4l2.GetAllFormatDescriptionsByType(fd, bufType)
	if err != nil {
		return false
	}
	for _, d := range descs {
		if d.Flags&v4l2.FmtDescFlagCompressed == 0 {
			return true
		}
	}
	return false
}

func printQueueInfo(fd uintptr, label string, bufType v4l2.BufType) {
	descs, err := v4l2.GetAllFormatDescriptionsByType(fd, bufType)
	if err != nil {
		fmt.Printf("%s formats: error (%v)\n", label, err)
	} else {
		fmt.Printf("%s formats (%d):\n", label, len(descs))
		for _, d := range descs {
			tag := "raw"
			if d.Flags&v4l2.FmtDescFlagCompressed != 0 {
				tag = "compressed"
			}
			fmt.Printf("  [%d] %s - %s [%s]\n", d.Index, fourCCToString(d.PixelFormat), d.Description, tag)
		}
	}

	if v4l2.IsMultiPlanar(bufType) {
		if cur, err := v4l2.GetPixFormatMPlane(fd, bufType); err == nil {
			fmt.Printf("%s active : %dx%d %s (planes=%d)\n",
				label, cur.Width, cur.Height, formatFourCC(cur.PixelFormat), cur.NumPlanes)
		}
		return
	}
	if cur, err := v4l2.GetPixFormatByType(fd, bufType); err == nil {
		fmt.Printf("%s active : %dx%d %s (size=%dB)\n",
			label, cur.Width, cur.Height, formatFourCC(cur.PixelFormat), cur.SizeImage)
	}
}

func pickDefaultFormat(fd uintptr, bufType v4l2.BufType) v4l2.FourCCType {
	descs, err := v4l2.GetAllFormatDescriptionsByType(fd, bufType)
	if err != nil || len(descs) == 0 {
		return 0
	}
	for _, d := range descs {
		if d.Flags&v4l2.FmtDescFlagCompressed == 0 {
			return d.PixelFormat
		}
	}
	return descs[0].PixelFormat
}

func configureQueueFormat(fd uintptr, bufType v4l2.BufType, width, height uint32, wantFmt v4l2.FourCCType) (uint32, uint32, v4l2.FourCCType, uint32, error) {
	defaultFmt := pickDefaultFormat(fd, bufType)

	if v4l2.IsMultiPlanar(bufType) {
		mfmt, err := v4l2.GetPixFormatMPlane(fd, bufType)
		if err != nil {
			mfmt = v4l2.PixFormatMPlane{NumPlanes: 1}
		}
		if wantFmt != 0 {
			mfmt.PixelFormat = wantFmt
		} else if mfmt.PixelFormat == 0 && defaultFmt != 0 {
			mfmt.PixelFormat = defaultFmt
		}
		mfmt.Width = width
		mfmt.Height = height
		if mfmt.NumPlanes == 0 {
			mfmt.NumPlanes = 1
		}
		// Zero size/stride so the driver recomputes canonical layout for the new geometry.
		mfmt.PlaneFmt = [v4l2.MaxPlanes]v4l2.PlanePixFormat{}

		actual, err := v4l2.SetPixFormatMPlane(fd, bufType, mfmt)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		planes := uint32(actual.NumPlanes)
		if planes == 0 {
			planes = 1
		}
		return actual.Width, actual.Height, actual.PixelFormat, planes, nil
	}

	pix, err := v4l2.GetPixFormatByType(fd, bufType)
	if err != nil {
		pix = v4l2.PixFormat{}
	}
	if wantFmt != 0 {
		pix.PixelFormat = wantFmt
	} else if pix.PixelFormat == 0 && defaultFmt != 0 {
		pix.PixelFormat = defaultFmt
	}
	pix.Width = width
	pix.Height = height
	pix.BytesPerLine = 0
	pix.SizeImage = 0

	if err := v4l2.SetPixFormatByType(fd, bufType, pix); err != nil {
		return 0, 0, 0, 0, err
	}
	actual, err := v4l2.GetPixFormatByType(fd, bufType)
	if err != nil {
		return pix.Width, pix.Height, pix.PixelFormat, 1, nil
	}
	return actual.Width, actual.Height, actual.PixelFormat, 1, nil
}

func queueCaptureBuffer(sess *v4l2.M2MSession, idx uint32) error {
	if int(idx) >= len(sess.Capture.Planes) {
		return fmt.Errorf("capture buffer index %d out of range", idx)
	}
	bufPlanes := sess.Capture.Planes[idx]
	if v4l2.IsMultiPlanar(sess.Capture.BufType) {
		planes := make([]v4l2.Plane, len(bufPlanes))
		for p, raw := range bufPlanes {
			planes[p] = v4l2.Plane{Length: uint32(len(raw))}
		}
		_, err := sess.QueueCapture(v4l2.Buffer{
			Index:  idx,
			Planes: planes,
		})
		return err
	}
	_, err := sess.QueueCapture(v4l2.Buffer{Index: idx})
	return err
}

func fillAndQueueOutput(sess *v4l2.M2MSession, idx uint32, frameNum int) error {
	if int(idx) >= len(sess.Output.Planes) {
		return fmt.Errorf("output buffer index %d out of range", idx)
	}
	bufPlanes := sess.Output.Planes[idx]
	for p, slice := range bufPlanes {
		fillPattern(slice, frameNum+p*31)
	}

	if v4l2.IsMultiPlanar(sess.Output.BufType) {
		planes := make([]v4l2.Plane, len(bufPlanes))
		for p, slice := range bufPlanes {
			planes[p] = v4l2.Plane{
				BytesUsed: uint32(len(slice)),
				Length:    uint32(len(slice)),
			}
		}
		_, err := sess.QueueOutput(v4l2.Buffer{
			Index:  idx,
			Planes: planes,
		})
		return err
	}

	var used uint32
	if len(bufPlanes) > 0 {
		used = uint32(len(bufPlanes[0]))
	}
	_, err := sess.QueueOutput(v4l2.Buffer{
		Index:     idx,
		BytesUsed: used,
	})
	return err
}

func fillPattern(buf []byte, seed int) {
	if len(buf) == 0 {
		return
	}
	// Populate with an animated byte ramp without importing extra image helpers.
	base := byte((seed * 17) & 0xff)
	for i := range buf {
		buf[i] = base + byte(i&0x3f)
	}
}

func extractCaptureBytes(sess *v4l2.M2MSession, buf v4l2.Buffer, copyData bool) (int, []byte) {
	if int(buf.Index) >= len(sess.Capture.Planes) {
		return 0, nil
	}
	mapped := sess.Capture.Planes[buf.Index]

	if v4l2.IsMultiPlanar(sess.Capture.BufType) {
		n := min(len(buf.Planes), len(mapped))
		total := 0
		for p := range n {
			start, end := clampPlaneBounds(buf.Planes[p], len(mapped[p]))
			total += end - start
		}
		if !copyData || total == 0 {
			return total, nil
		}
		out := make([]byte, total)
		off := 0
		for p := range n {
			start, end := clampPlaneBounds(buf.Planes[p], len(mapped[p]))
			if end > start {
				copy(out[off:], mapped[p][start:end])
				off += end - start
			}
		}
		return total, out
	}

	if len(mapped) == 0 {
		return 0, nil
	}
	n := min(int(buf.BytesUsed), len(mapped[0]))
	if !copyData || n == 0 {
		return n, nil
	}
	out := make([]byte, n)
	copy(out, mapped[0][:n])
	return n, out
}

func clampPlaneBounds(pl v4l2.Plane, rawLen int) (start, end int) {
	end = min(int(pl.BytesUsed), rawLen)
	start = min(int(pl.DataOffset), end)
	return start, end
}

func runPollLoop(ctx context.Context, sess *v4l2.M2MSession, targetFrames int, saveLast bool) (uint64, []byte, error) {
	poller, err := v4l2.NewPoller()
	if err != nil {
		return 0, nil, fmt.Errorf("create poller: %w", err)
	}
	defer poller.Close()

	submitted := 0
	completed := 0
	outInFlight := 0
	freeOut := make([]uint32, 0, sess.Output.Count)

	initial := min(targetFrames, int(sess.Output.Count))
	for i := range initial {
		if err := fillAndQueueOutput(sess, uint32(i), submitted); err != nil {
			return 0, nil, fmt.Errorf("initial OUTPUT queue %d: %w", i, err)
		}
		submitted++
		outInFlight++
	}

	desiredEvents := func() v4l2.PollEvent {
		ev := v4l2.PollIn | v4l2.PollPri
		if outInFlight > 0 {
			ev |= v4l2.PollOut
		}
		return ev
	}

	registered := desiredEvents()
	if err := poller.Add(sess.Fd(), registered); err != nil {
		return 0, nil, fmt.Errorf("poller add: %w", err)
	}

	results := make([]v4l2.PollResult, 4)
	var totalBytes uint64
	var lastFrame []byte

	for completed < targetFrames {
		// Only watch PollOut while OUTPUT buffers are queued; level-triggered epoll
		// otherwise wakes continuously once all OUTPUT buffers return to userspace.
		want := desiredEvents()
		if want != registered {
			if err := poller.Modify(sess.Fd(), want); err != nil {
				return totalBytes, lastFrame, fmt.Errorf("poller modify: %w", err)
			}
			registered = want
		}

		n, err := poller.Wait(ctx, results, 500*time.Millisecond)
		if err != nil {
			return totalBytes, lastFrame, fmt.Errorf("wait (completed %d/%d): %w", completed, targetFrames, err)
		}
		if n == 0 {
			continue
		}

		for _, res := range results[:n] {
			progressed := false

			if res.Events&v4l2.PollPri != 0 {
				for {
					ev, err := v4l2.PollForEvent(sess.Fd())
					if err != nil {
						return totalBytes, lastFrame, fmt.Errorf("poll event: %w", err)
					}
					if ev == nil {
						break
					}
					progressed = true
					switch {
					case v4l2.IsEOSEvent(ev):
						fmt.Println("Event: EOS")
					case v4l2.IsResolutionChangeEvent(ev):
						fmt.Println("Event: source resolution change")
					}
				}
			}

			if res.Events&v4l2.PollOut != 0 {
				for {
					buf, err := sess.DequeueOutput()
					if err != nil {
						if errors.Is(err, sys.EAGAIN) {
							break
						}
						return totalBytes, lastFrame, fmt.Errorf("dequeue OUTPUT: %w", err)
					}
					progressed = true
					if outInFlight > 0 {
						outInFlight--
					}
					freeOut = append(freeOut, buf.Index)
				}

				for len(freeOut) > 0 && submitted < targetFrames {
					idx := freeOut[0]
					freeOut = freeOut[1:]
					if err := fillAndQueueOutput(sess, idx, submitted); err != nil {
						return totalBytes, lastFrame, fmt.Errorf("queue OUTPUT %d: %w", idx, err)
					}
					submitted++
					outInFlight++
				}
			}

			if res.Events&v4l2.PollIn != 0 {
				for {
					buf, err := sess.DequeueCapture()
					if err != nil {
						if errors.Is(err, sys.EAGAIN) {
							break
						}
						return totalBytes, lastFrame, fmt.Errorf("dequeue CAPTURE: %w", err)
					}
					progressed = true
					copyThis := saveLast && completed+1 == targetFrames
					size, data := extractCaptureBytes(sess, buf, copyThis)
					totalBytes += uint64(size)
					if copyThis {
						lastFrame = data
					}
					completed++

					if completed < targetFrames {
						if err := queueCaptureBuffer(sess, buf.Index); err != nil {
							return totalBytes, lastFrame, fmt.Errorf("requeue CAPTURE %d: %w", buf.Index, err)
						}
					} else {
						break
					}
				}
			}

			if res.Events&(v4l2.PollErr|v4l2.PollHup) != 0 && !progressed {
				return totalBytes, lastFrame, fmt.Errorf("device reported poll error mask 0x%x", res.Events)
			}
		}
	}

	return totalBytes, lastFrame, nil
}
