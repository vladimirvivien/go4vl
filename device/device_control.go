package device

import (
	"fmt"

	"github.com/vladimirvivien/go4vl/v4l2"
)

// GetControl queries the device for information about the specified control id.
func (d *Device) GetControl(ctrlID v4l2.CtrlID) (v4l2.Control, error) {
	ctlr, err := v4l2.GetControl(d.fd, ctrlID)
	if err != nil {
		return v4l2.Control{}, fmt.Errorf("device: %s: %w", d.path, err)
	}
	return ctlr, nil
}

// SetControlValue updates the value of the specified control id.
func (d *Device) SetControlValue(ctrlID v4l2.CtrlID, val v4l2.CtrlValue) error {
	err := v4l2.SetControlValue(d.fd, ctrlID, val)
	if err != nil {
		return fmt.Errorf("device: %s: %w", d.path, err)
	}
	return nil
}

// QueryAllControls fetches all supported device controls and their current values.
func (d *Device) QueryAllControls() ([]v4l2.Control, error) {
	ctrls, err := v4l2.QueryAllControls(d.fd)
	if err != nil {
		return nil, fmt.Errorf("device: %s: %w", d.path, err)
	}
	return ctrls, nil
}

// SetControlBrightness is a convenience method for setting value for control v4l2.CtrlBrightness
func (d *Device) SetControlBrightness(val v4l2.CtrlValue) error {
	return d.SetControlValue(v4l2.CtrlBrightness, val)
}

// SetControlContrast is a convenience method for setting value for control v4l2.CtrlContrast
func (d *Device) SetControlContrast(val v4l2.CtrlValue) error {
	return d.SetControlValue(v4l2.CtrlContrast, val)
}

// SetControlSaturation is a convenience method for setting value for control v4l2.CtrlSaturation
func (d *Device) SetControlSaturation(val v4l2.CtrlValue) error {
	return d.SetControlValue(v4l2.CtrlSaturation, val)
}

// SetControlHue is a convenience method for setting value for control v4l2.CtrlHue
func (d *Device) SetControlHue(val v4l2.CtrlValue) error {
	return d.SetControlValue(v4l2.CtrlHue, val)
}

// GetExtControls retrieves multiple extended control values atomically.
//
// This method allows getting multiple control values in a single atomic operation,
// which is particularly useful for codec controls and compound controls.
//
// Example:
//
//	ctrls := v4l2.NewExtControls()
//	ctrls.Add(v4l2.NewExtControl(v4l2.CtrlBrightness))
//	ctrls.Add(v4l2.NewExtControl(v4l2.CtrlContrast))
//	if err := device.GetExtControls(ctrls); err != nil {
//	    return err
//	}
//	brightness := ctrls.GetControls()[0].GetValue()
//	contrast := ctrls.GetControls()[1].GetValue()
func (d *Device) GetExtControls(ctrls *v4l2.ExtControls) error {
	return v4l2.GetExtControls(d.fd, ctrls)
}

// SetExtControls sets multiple extended control values atomically.
//
// This method allows setting multiple control values in a single atomic operation.
// If any control fails, none of the controls are changed.
//
// Example:
//
//	ctrls := v4l2.NewExtControls()
//	ctrls.Add(v4l2.NewExtControlWithValue(v4l2.CtrlBrightness, 128))
//	ctrls.Add(v4l2.NewExtControlWithValue(v4l2.CtrlContrast, 100))
//	if err := device.SetExtControls(ctrls); err != nil {
//	    return err
//	}
func (d *Device) SetExtControls(ctrls *v4l2.ExtControls) error {
	return v4l2.SetExtControls(d.fd, ctrls)
}

// TryExtControls tests whether extended control values would be accepted without actually setting them.
//
// This is useful for validating control values before applying them.
//
// Example:
//
//	ctrls := v4l2.NewExtControls()
//	ctrls.Add(v4l2.NewExtControlWithValue(v4l2.CtrlBrightness, 128))
//	if err := device.TryExtControls(ctrls); err != nil {
//	    // Value would be rejected
//	    return err
//	}
//	// Value is valid, safe to apply
func (d *Device) TryExtControls(ctrls *v4l2.ExtControls) error {
	return v4l2.TryExtControls(d.fd, ctrls)
}

func (d *Device) setExtControlInt32(id v4l2.CtrlID, value int32) error {
	ctrls := v4l2.NewExtControls()
	ctrls.AddValue(id, value)
	return v4l2.SetExtControls(d.fd, ctrls)
}

func (d *Device) getExtControlInt32(id v4l2.CtrlID) (int32, error) {
	ctrls := v4l2.NewExtControls()
	ctrls.Add(v4l2.NewExtControl(id))
	if err := v4l2.GetExtControls(d.fd, ctrls); err != nil {
		return 0, err
	}
	return ctrls.GetControls()[0].GetValue(), nil
}

// High-level convenience methods for common controls

// SetBrightness sets the brightness control value.
//
// Example:
//
//	err := device.SetBrightness(128)
func (d *Device) SetBrightness(value int32) error {
	return d.setExtControlInt32(v4l2.CtrlBrightness, value)
}

// GetBrightness gets the current brightness value.
//
// Example:
//
//	brightness, err := device.GetBrightness()
func (d *Device) GetBrightness() (int32, error) {
	return d.getExtControlInt32(v4l2.CtrlBrightness)
}

// SetContrast sets the contrast control value.
//
// Example:
//
//	err := device.SetContrast(100)
func (d *Device) SetContrast(value int32) error {
	return d.setExtControlInt32(v4l2.CtrlContrast, value)
}

// GetContrast gets the current contrast value.
//
// Example:
//
//	contrast, err := device.GetContrast()
func (d *Device) GetContrast() (int32, error) {
	return d.getExtControlInt32(v4l2.CtrlContrast)
}

// SetSaturation sets the saturation control value.
//
// Example:
//
//	err := device.SetSaturation(64)
func (d *Device) SetSaturation(value int32) error {
	return d.setExtControlInt32(v4l2.CtrlSaturation, value)
}

// GetSaturation gets the current saturation value.
//
// Example:
//
//	saturation, err := device.GetSaturation()
func (d *Device) GetSaturation() (int32, error) {
	return d.getExtControlInt32(v4l2.CtrlSaturation)
}

// SetHue sets the hue control value.
//
// Example:
//
//	err := device.SetHue(0)
func (d *Device) SetHue(value int32) error {
	return d.setExtControlInt32(v4l2.CtrlHue, value)
}

// GetHue gets the current hue value.
//
// Example:
//
//	hue, err := device.GetHue()
func (d *Device) GetHue() (int32, error) {
	return d.getExtControlInt32(v4l2.CtrlHue)
}
