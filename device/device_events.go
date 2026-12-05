package device

import "github.com/vladimirvivien/go4vl/v4l2"

// SubscribeEvent subscribes to V4L2 events.
//
// Events allow applications to be notified of device state changes such as
// control value changes, end of stream, source resolution changes, etc.
//
// After subscribing, use DequeueEvent() to retrieve events from the device.
//
// Example - Subscribe to control change events:
//
//	sub := v4l2.NewControlEventSubscription(v4l2.CtrlBrightness)
//	sub.SetFlags(v4l2.EventSubFlagSendInitial)
//	if err := device.SubscribeEvent(sub); err != nil {
//	    return err
//	}
//
// Example - Subscribe to all events:
//
//	sub := v4l2.NewEventSubscription(v4l2.EventAll)
//	if err := device.SubscribeEvent(sub); err != nil {
//	    return err
//	}
func (d *Device) SubscribeEvent(sub *v4l2.EventSubscription) error {
	return v4l2.SubscribeEvent(d.fd, sub)
}

// UnsubscribeEvent unsubscribes from V4L2 events.
//
// The subscription parameter should match the original subscription.
//
// Example:
//
//	sub := v4l2.NewEventSubscription(v4l2.EventCtrl)
//	if err := device.UnsubscribeEvent(sub); err != nil {
//	    return err
//	}
func (d *Device) UnsubscribeEvent(sub *v4l2.EventSubscription) error {
	return v4l2.UnsubscribeEvent(d.fd, sub)
}

// DequeueEvent retrieves a pending event from the device.
//
// This method blocks until an event is available or an error occurs.
// To use non-blocking event retrieval, use select() or poll() on the device file descriptor.
//
// Returns the event and nil on success, or nil and an error if no event is available.
//
// Example:
//
//	event, err := device.DequeueEvent()
//	if err != nil {
//	    return err
//	}
//	switch event.GetType() {
//	case v4l2.EventCtrl:
//	    ctrlData := event.GetCtrlData()
//	    fmt.Printf("Control changed: ID=%d, Value=%d\n", event.GetID(), ctrlData.Value)
//	case v4l2.EventEOS:
//	    fmt.Println("End of stream")
//	}
func (d *Device) DequeueEvent() (*v4l2.Event, error) {
	return v4l2.DequeueEvent(d.fd)
}
