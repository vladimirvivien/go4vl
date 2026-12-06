package device

import (
	"fmt"

	"github.com/vladimirvivien/go4vl/v4l2"
)

// GetCropCapability returns the cropping capabilities for video capture devices,
// including supported crop boundaries and default crop rectangle.
//
// Returns ErrorUnsupportedFeature if the device doesn't support video capture
// or cropping operations.
func (d *Device) GetCropCapability() (v4l2.CropCapability, error) {
	if !d.cap.IsVideoCaptureSupported() {
		return v4l2.CropCapability{}, v4l2.ErrorUnsupportedFeature
	}
	return d.cropCap, nil
}

// SetCropRect sets the crop rectangle for video capture, allowing selection of
// a sub-region of the full frame.
//
// Parameters:
//   - r: Rectangle specifying the crop region (left, top, width, height)
//
// Returns ErrorUnsupportedFeature if the device doesn't support cropping.
// The actual crop region may be adjusted by the driver to match hardware constraints.
func (d *Device) SetCropRect(r v4l2.Rect) error {
	if !d.cap.IsVideoCaptureSupported() {
		return v4l2.ErrorUnsupportedFeature
	}
	if err := v4l2.SetCropRect(d.fd, r); err != nil {
		return fmt.Errorf("device: %w", err)
	}
	return nil
}

// GetPixFormat returns the current pixel format configuration including
// frame dimensions, pixel format, field order, and other format parameters.
//
// The format is either explicitly set via SetPixFormat() or the device's
// default format queried during initialization.
func (d *Device) GetPixFormat() (v4l2.PixFormat, error) {
	if !d.cap.IsVideoCaptureSupported() && !d.cap.IsVideoOutputSupported() {
		return v4l2.PixFormat{}, v4l2.ErrorUnsupportedFeature
	}

	if d.config.pixFormat == (v4l2.PixFormat{}) {
		pixFmt, err := v4l2.GetPixFormatByType(d.fd, d.bufType)
		if err != nil {
			return v4l2.PixFormat{}, fmt.Errorf("device: %w", err)
		}
		d.config.pixFormat = pixFmt
	}

	return d.config.pixFormat, nil
}

// SetPixFormat configures the pixel format for video capture or output including
// frame dimensions, pixel encoding, and other format parameters.
func (d *Device) SetPixFormat(pixFmt v4l2.PixFormat) error {
	if !d.cap.IsVideoCaptureSupported() && !d.cap.IsVideoOutputSupported() {
		return v4l2.ErrorUnsupportedFeature
	}

	if err := v4l2.SetPixFormatByType(d.fd, d.bufType, pixFmt); err != nil {
		return fmt.Errorf("device: %w", err)
	}
	if actual, err := v4l2.GetPixFormatByType(d.fd, d.bufType); err == nil {
		d.config.pixFormat = actual
	} else {
		d.config.pixFormat = pixFmt
	}
	return nil
}

// GetPixFormatMPlane returns the current multi-planar pixel format configuration.
func (d *Device) GetPixFormatMPlane() (v4l2.PixFormatMPlane, error) {
	if !v4l2.IsMultiPlanar(d.bufType) {
		return v4l2.PixFormatMPlane{}, v4l2.ErrorUnsupportedFeature
	}
	if d.config.pixFormatMPlane == nil {
		mfmt, err := v4l2.GetPixFormatMPlane(d.fd, d.bufType)
		if err != nil {
			return v4l2.PixFormatMPlane{}, fmt.Errorf("device: %w", err)
		}
		d.config.pixFormatMPlane = &mfmt
		d.numPlanes = uint32(mfmt.NumPlanes)
	}
	return *d.config.pixFormatMPlane, nil
}

// SetPixFormatMPlane configures the multi-planar pixel format for video capture or output.
func (d *Device) SetPixFormatMPlane(pixFmt v4l2.PixFormatMPlane) error {
	if !v4l2.IsMultiPlanar(d.bufType) {
		return v4l2.ErrorUnsupportedFeature
	}
	actual, err := v4l2.SetPixFormatMPlane(d.fd, d.bufType, pixFmt)
	if err != nil {
		return fmt.Errorf("device: %w", err)
	}
	d.config.pixFormatMPlane = &actual
	d.numPlanes = uint32(actual.NumPlanes)
	return nil
}

// GetFormatDescription returns the format description at the specified index.
func (d *Device) GetFormatDescription(idx uint32) (v4l2.FormatDescription, error) {
	if !d.supportsVideoIO() {
		return v4l2.FormatDescription{}, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetFormatDescriptionByType(d.fd, d.bufType, idx)
}

// GetFormatDescriptions returns all pixel formats supported by the device.
func (d *Device) GetFormatDescriptions() ([]v4l2.FormatDescription, error) {
	if !d.supportsVideoIO() {
		return nil, v4l2.ErrorUnsupportedFeature
	}

	return v4l2.GetAllFormatDescriptionsByType(d.fd, d.bufType)
}
