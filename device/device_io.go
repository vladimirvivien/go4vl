package device

import (
	"fmt"

	"github.com/vladimirvivien/go4vl/v4l2"
)

// GetVideoInputIndex returns the currently selected video input index.
// Video devices may have multiple inputs (e.g., composite, S-Video, HDMI).
//
// Returns ErrorUnsupportedFeature if the device doesn't support video capture
// or input selection.
func (d *Device) GetVideoInputIndex() (int32, error) {
	if !d.cap.IsVideoCaptureSupported() {
		return 0, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetCurrentVideoInputIndex(d.fd)
}

// GetVideoInputInfo returns information about a specific video input.
//
// Parameters:
//   - index: Zero-based index of the input to query
//
// The returned InputInfo includes the input name, type, and supported standards.
// Returns ErrorUnsupportedFeature if the device doesn't support video capture.
func (d *Device) GetVideoInputInfo(index uint32) (v4l2.InputInfo, error) {
	if !d.cap.IsVideoCaptureSupported() {
		return v4l2.InputInfo{}, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetVideoInputInfo(d.fd, index)
}

// SetVideoInputIndex sets the currently selected video input index.
//
// Parameters:
//   - index: Zero-based index of the input to select
//
// Returns ErrorUnsupportedFeature if the device doesn't support video capture
// or input selection.
func (d *Device) SetVideoInputIndex(index int32) error {
	if !d.cap.IsVideoCaptureSupported() {
		return v4l2.ErrorUnsupportedFeature
	}

	return v4l2.SetVideoInputIndex(d.fd, index)
}

// GetVideoInputDescriptions returns all video inputs supported by the device.
// Each input description includes the input name, type, and capabilities.
//
// This is useful for discovering input options before calling SetVideoInputIndex().
//
// Returns ErrorUnsupportedFeature if the device doesn't support video capture.
//
// Example:
//
//	inputs, err := dev.GetVideoInputDescriptions()
//	for _, in := range inputs {
//	    log.Printf("Input %d: %s (type=%d, status=%s)\n",
//	        in.GetIndex(), in.GetName(), in.GetInputType(),
//	        v4l2.InputStatuses[in.GetStatus()])
//	}
func (d *Device) GetVideoInputDescriptions() ([]v4l2.InputInfo, error) {
	if !d.cap.IsVideoCaptureSupported() {
		return nil, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetAllVideoInputInfo(d.fd)
}

// GetVideoInputStatus returns the current status of the selected video input.
// The status includes signal detection, power status, and color information.
//
// Returns ErrorUnsupportedFeature if the device doesn't support video capture
// or input status queries.
func (d *Device) GetVideoInputStatus() (v4l2.InputStatus, error) {
	if !d.cap.IsVideoCaptureSupported() {
		return 0, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.QueryInputStatus(d.fd)
}

// GetVideoOutputIndex returns the currently selected video output index.
// Video devices may have multiple outputs (e.g., HDMI, DisplayPort, composite).
//
// Returns ErrorUnsupportedFeature if the device doesn't support video output
// or output selection.
func (d *Device) GetVideoOutputIndex() (int32, error) {
	if !d.cap.IsVideoOutputSupported() {
		return 0, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetCurrentVideoOutputIndex(d.fd)
}

// SetVideoOutputIndex sets the currently selected video output index.
//
// Parameters:
//   - index: Zero-based index of the output to select
//
// Returns ErrorUnsupportedFeature if the device doesn't support video output
// or output selection.
func (d *Device) SetVideoOutputIndex(index int32) error {
	if !d.cap.IsVideoOutputSupported() {
		return v4l2.ErrorUnsupportedFeature
	}

	return v4l2.SetVideoOutputIndex(d.fd, index)
}

// GetVideoOutputInfo returns information about a specific video output.
//
// Parameters:
//   - index: Zero-based index of the output to query
//
// The returned OutputInfo includes the output name, type, and supported standards.
// Returns ErrorUnsupportedFeature if the device doesn't support video output.
func (d *Device) GetVideoOutputInfo(index uint32) (v4l2.OutputInfo, error) {
	if !d.cap.IsVideoOutputSupported() {
		return v4l2.OutputInfo{}, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetVideoOutputInfo(d.fd, index)
}

// GetVideoOutputDescriptions returns all video outputs supported by the device.
// Each output description includes the output name, type, and capabilities.
//
// This is useful for discovering output options before calling SetVideoOutputIndex().
//
// Returns ErrorUnsupportedFeature if the device doesn't support video output.
//
// Example:
//
//	outputs, err := dev.GetVideoOutputDescriptions()
//	for _, out := range outputs {
//	    log.Printf("Output %d: %s (type=%d)\n",
//	        out.GetIndex(), out.GetName(), out.GetOutputType())
//	}
func (d *Device) GetVideoOutputDescriptions() ([]v4l2.OutputInfo, error) {
	if !d.cap.IsVideoOutputSupported() {
		return nil, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetAllVideoOutputInfo(d.fd)
}

// GetVideoOutputStatus returns the current status of the selected video output.
// The status includes power and signal information.
//
// Returns ErrorUnsupportedFeature if the device doesn't support video output
// or output status queries.
func (d *Device) GetVideoOutputStatus() (v4l2.OutputStatus, error) {
	if !d.cap.IsVideoOutputSupported() {
		return 0, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.QueryOutputStatus(d.fd)
}

// GetAudioInfo returns information about a specific audio input.
//
// Parameters:
//   - index: Zero-based index of the audio input to query
//
// The returned AudioInfo includes the audio input name, capabilities, and mode.
// This can be used to enumerate available audio inputs associated with the device.
//
// Example:
//
//	audio, err := dev.GetAudioInfo(0)
//	if err == nil {
//	    log.Printf("Audio: %s, Stereo: %v\n", audio.GetName(), audio.IsStereo())
//	}
func (d *Device) GetAudioInfo(index uint32) (v4l2.AudioInfo, error) {
	return v4l2.GetAudioInfo(d.fd, index)
}

// GetAudioDescriptions returns all audio inputs supported by the device.
// Each audio description includes the audio name, capabilities, and modes.
//
// This is useful for discovering available audio inputs before selecting one.
//
// Example:
//
//	audios, err := dev.GetAudioDescriptions()
//	for _, audio := range audios {
//	    log.Printf("Audio %d: %s, Stereo: %v, AVL: %v\n",
//	        audio.GetIndex(), audio.GetName(),
//	        audio.IsStereo(), audio.HasAVL())
//	}
func (d *Device) GetAudioDescriptions() ([]v4l2.AudioInfo, error) {
	return v4l2.GetAllAudioInfo(d.fd)
}

// GetCurrentAudio returns the currently selected audio input.
//
// Returns the audio input configuration including index, name, and capabilities.
func (d *Device) GetCurrentAudio() (v4l2.AudioInfo, error) {
	return v4l2.GetCurrentAudio(d.fd)
}

// SetAudio sets the current audio input by index.
//
// Parameters:
//   - index: Zero-based index of the audio input to select
//
// Example:
//
//	// Select the first audio input
//	err := dev.SetAudio(0)
func (d *Device) SetAudio(index uint32) error {
	return v4l2.SetAudio(d.fd, index)
}

// SetAudioMode sets the audio mode for the current audio input.
//
// Parameters:
//   - mode: Audio mode to set (e.g., v4l2.AudioModeAVL for Automatic Volume Level)
//
// Example:
//
//	// Enable Automatic Volume Level
//	err := dev.SetAudioMode(v4l2.AudioModeAVL)
func (d *Device) SetAudioMode(mode v4l2.AudioMode) error {
	return v4l2.SetAudioMode(d.fd, mode)
}

// GetAudioOutInfo returns information about a specific audio output.
//
// Parameters:
//   - index: Zero-based index of the audio output to query
//
// The returned AudioOutInfo includes the audio output name, capabilities, and mode.
// This can be used to enumerate available audio outputs associated with the device.
//
// Example:
//
//	audioOut, err := dev.GetAudioOutInfo(0)
//	if err == nil {
//	    log.Printf("Audio Out: %s, Stereo: %v\n", audioOut.GetName(), audioOut.IsStereo())
//	}
func (d *Device) GetAudioOutInfo(index uint32) (v4l2.AudioOutInfo, error) {
	return v4l2.GetAudioOutInfo(d.fd, index)
}

// GetAudioOutDescriptions returns all audio outputs supported by the device.
// Each audio output description includes the name, capabilities, and modes.
//
// This is useful for discovering available audio outputs before selecting one.
//
// Example:
//
//	audioOuts, err := dev.GetAudioOutDescriptions()
//	for _, audioOut := range audioOuts {
//	    log.Printf("Audio Out %d: %s, Stereo: %v, AVL: %v\n",
//	        audioOut.GetIndex(), audioOut.GetName(),
//	        audioOut.IsStereo(), audioOut.HasAVL())
//	}
func (d *Device) GetAudioOutDescriptions() ([]v4l2.AudioOutInfo, error) {
	return v4l2.GetAllAudioOutInfo(d.fd)
}

// GetCurrentAudioOut returns the currently selected audio output.
//
// Returns the audio output configuration including index, name, and capabilities.
func (d *Device) GetCurrentAudioOut() (v4l2.AudioOutInfo, error) {
	return v4l2.GetCurrentAudioOut(d.fd)
}

// SetAudioOut sets the current audio output by index.
//
// Parameters:
//   - index: Zero-based index of the audio output to select
//
// Example:
//
//	// Select the first audio output
//	err := dev.SetAudioOut(0)
func (d *Device) SetAudioOut(index uint32) error {
	return v4l2.SetAudioOut(d.fd, index)
}

// SetAudioOutMode sets the audio mode for the current audio output.
//
// Parameters:
//   - mode: Audio mode to set (e.g., v4l2.AudioModeAVL for Automatic Volume Level)
//
// Example:
//
//	// Enable Automatic Volume Level on audio output
//	err := dev.SetAudioOutMode(v4l2.AudioModeAVL)
func (d *Device) SetAudioOutMode(mode v4l2.AudioMode) error {
	return v4l2.SetAudioOutMode(d.fd, mode)
}

// GetStandard returns the currently selected video standard.
//
// Video standards define the analog video signal format (PAL, NTSC, SECAM, etc.)
// used by legacy analog video devices like TV tuners and composite video inputs.
//
// Returns the current standard ID, which may be a combination of multiple standards.
//
// Note: Modern digital devices (HDMI, etc.) use DV timings instead. This method
// will return an error for devices that don't support analog standards.
//
// Example:
//
//	stdId, err := dev.GetStandard()
//	if err == nil {
//	    log.Printf("Current standard: %s", v4l2.StdNames[stdId])
//	}
func (d *Device) GetStandard() (v4l2.StdId, error) {
	return v4l2.GetStandard(d.fd)
}

// SetStandard sets the video standard for analog video devices.
//
// Parameters:
//   - stdId: Standard identifier (e.g., v4l2.StdPAL, v4l2.StdNTSC, v4l2.StdSECAM)
//
// The standard ID may be a single standard or a set of standards (OR'd together).
// The driver will choose the best match if multiple standards are specified.
//
// Note: Changing the standard may also change the current video format.
//
// Example:
//
//	// Set to PAL-B/G (common in Western Europe)
//	err := dev.SetStandard(v4l2.StdPAL_BG)
//
//	// Set to NTSC-M (USA)
//	err := dev.SetStandard(v4l2.StdNTSC_M)
func (d *Device) SetStandard(stdId v4l2.StdId) error {
	return v4l2.SetStandard(d.fd, stdId)
}

// QueryStandard auto-detects the video standard from the current input signal.
//
// This method senses which of the supported standards is currently being received.
// Returns a set of all detected standards.
//
// Note: The device must support standard detection for this to work.
// Returns an error (typically ENOLINK) if no signal is detected.
//
// Example:
//
//	detected, err := dev.QueryStandard()
//	if err == nil {
//	    log.Printf("Detected standard: %s", v4l2.StdNames[detected])
//	    // Now set it
//	    dev.SetStandard(detected)
//	}
func (d *Device) QueryStandard() (v4l2.StdId, error) {
	return v4l2.QueryStandard(d.fd)
}

// EnumerateStandard retrieves information about a video standard by index.
//
// Parameters:
//   - index: Zero-based index of the standard to query
//
// Returns detailed information about the standard including name, frame rate,
// and line count.
//
// Example:
//
//	std, err := dev.EnumerateStandard(0)
//	if err == nil {
//	    log.Printf("Standard 0: %s", std)
//	}
func (d *Device) EnumerateStandard(index uint32) (v4l2.Standard, error) {
	return v4l2.EnumStandard(d.fd, index)
}

// GetAllStandards enumerates all supported video standards for the device.
//
// Returns a slice of all standards supported by this device.
// Returns an empty slice if the device doesn't support analog standards
// (e.g., digital-only devices like HDMI capture cards).
//
// Example:
//
//	standards, err := dev.GetAllStandards()
//	for _, std := range standards {
//	    log.Printf("Standard %d: %s (%.2f fps, %d lines)\n",
//	        std.Index(), std.Name(), std.FrameRate(), std.FrameLines())
//	}
func (d *Device) GetAllStandards() ([]v4l2.Standard, error) {
	return v4l2.GetAllStandards(d.fd)
}

// IsStandardSupported checks if a specific video standard is supported.
//
// Parameters:
//   - stdId: Standard identifier to check
//
// Returns true if the device supports the specified standard.
//
// Example:
//
//	if supported, _ := dev.IsStandardSupported(v4l2.StdPAL); supported {
//	    log.Println("PAL is supported")
//	}
func (d *Device) IsStandardSupported(stdId v4l2.StdId) (bool, error) {
	return v4l2.IsStandardSupported(d.fd, stdId)
}

// GetStreamParam returns the current streaming parameters including
// capture/output timing, buffer settings, and capability flags.
//
// For capture devices, this includes the frame interval (FPS) and capture modes.
// Returns ErrorUnsupportedFeature if the device doesn't support streaming parameters.
func (d *Device) GetStreamParam() (v4l2.StreamParam, error) {
	if !d.supportsVideoIO() {
		return v4l2.StreamParam{}, v4l2.ErrorUnsupportedFeature
	}
	return v4l2.GetStreamParam(d.fd, d.bufType)
}

// SetStreamParam configures streaming parameters for the device.
//
// Parameters:
//   - param: Stream parameters including timing and buffer settings
//
// This is typically used to set frame timing parameters. For simpler FPS control,
// use SetFrameRate() instead.
//
// Returns ErrorUnsupportedFeature if the device doesn't support streaming parameters.
func (d *Device) SetStreamParam(param v4l2.StreamParam) error {
	if !d.supportsVideoIO() {
		return v4l2.ErrorUnsupportedFeature
	}
	return v4l2.SetStreamParam(d.fd, d.bufType, param)
}

// SetFrameRate sets the frames per second (FPS) for video capture or output.
func (d *Device) SetFrameRate(fps uint32) error {
	if !d.cap.IsStreamingSupported() {
		return fmt.Errorf("set frame rate: %w", v4l2.ErrorUnsupportedFeature)
	}

	var param v4l2.StreamParam
	switch d.bufType {
	case v4l2.BufTypeVideoCapture, v4l2.BufTypeVideoCaptureMPlane:
		param.Capture = v4l2.CaptureParam{TimePerFrame: v4l2.Fract{Numerator: 1, Denominator: fps}}
	case v4l2.BufTypeVideoOutput, v4l2.BufTypeVideoOutputMPlane:
		param.Output = v4l2.OutputParam{TimePerFrame: v4l2.Fract{Numerator: 1, Denominator: fps}}
	default:
		return v4l2.ErrorUnsupportedFeature
	}
	if err := d.SetStreamParam(param); err != nil {
		return fmt.Errorf("device: set fps: %w", err)
	}
	d.config.fps = fps
	return nil
}

// GetFrameRate returns the current frames per second (FPS) setting.
func (d *Device) GetFrameRate() (uint32, error) {
	if d.config.fps == 0 {
		param, err := d.GetStreamParam()
		if err != nil {
			return 0, fmt.Errorf("device: frame rate: %w", err)
		}
		switch d.bufType {
		case v4l2.BufTypeVideoCapture, v4l2.BufTypeVideoCaptureMPlane:
			d.config.fps = param.Capture.TimePerFrame.Denominator
		case v4l2.BufTypeVideoOutput, v4l2.BufTypeVideoOutputMPlane:
			d.config.fps = param.Output.TimePerFrame.Denominator
		default:
			return 0, v4l2.ErrorUnsupportedFeature
		}
	}

	return d.config.fps, nil
}

// GetMediaInfo returns media controller information for devices that support
// the Media Controller API, used for complex video pipelines.
//
// Returns an error if the device doesn't support the Media Controller API.
// Most simple webcams don't support this feature.
func (d *Device) GetMediaInfo() (v4l2.MediaDeviceInfo, error) {
	return v4l2.GetMediaDeviceInfo(d.fd)
}
