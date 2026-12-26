package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"tinygo.org/x/bluetooth"
)

const (
	findTimeout     = 10 * time.Second
	connectAttempts = 3
	linkAttempts    = 3
)

var errNotBattery = errors.New("this does not look like a battery with a JBD (XiaoXiang) board")

var (
	adapter    = bluetooth.DefaultAdapter
	notifyUUID = bluetooth.New16BitUUID(0xff01)
	writeUUID  = bluetooth.New16BitUUID(0xff02)
)

func enableBluetooth() error {
	if err := adapter.Enable(); err != nil {
		return fmt.Errorf("%w (check that Bluetooth is on and that your terminal is allowed to use it)", err)
	}
	return nil
}

// scanDevices calls found for each advertisement until it returns true, the
// timeout expires, or ctx is cancelled.
func scanDevices(ctx context.Context, timeout time.Duration, found func(bluetooth.ScanResult) bool) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The library must be told to stop exactly once.
	var once sync.Once
	stop := func() { once.Do(func() { adapter.StopScan() }) }
	defer context.AfterFunc(ctx, stop)()

	return adapter.Scan(func(_ *bluetooth.Adapter, r bluetooth.ScanResult) {
		if ctx.Err() == nil && found(r) {
			stop()
		}
	})
}

// fetch connects to the battery, reads the status and disconnects.
func fetch(ctx context.Context, address string, trace func(string, []byte)) (status, error) {
	var target *bluetooth.Address
	err := scanDevices(ctx, findTimeout, func(r bluetooth.ScanResult) bool {
		if target != nil || !strings.EqualFold(r.Address.String(), address) {
			return false
		}
		target = &r.Address
		return true
	})
	if err != nil {
		return status{}, fmt.Errorf("scanning: %w", err)
	}
	if ctx.Err() != nil {
		return status{}, ctx.Err()
	}
	if target == nil {
		return status{}, errors.New("device not found: check the address and close the phone app")
	}

	l, err := connectLink(ctx, *target)
	if err != nil {
		return status{}, err
	}
	defer disconnect(l.dev)
	defer l.close()
	return readStatus(ctx, l, trace)
}

// connectLink connects to the battery and prepares it for reading. A new
// connection sometimes stalls until discovery times out, only reconnecting helps then.
func connectLink(ctx context.Context, addr bluetooth.Address) (*bleLink, error) {
	var lastErr error
	for range linkAttempts {
		dev, err := connect(ctx, addr)
		if err != nil {
			return nil, fmt.Errorf("connecting: %w", err)
		}
		l, err := openLink(ctx, dev)
		if err == nil {
			return l, nil
		}
		disconnect(dev)
		if errors.Is(err, errNotBattery) {
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func connect(ctx context.Context, addr bluetooth.Address) (bluetooth.Device, error) {
	var lastErr error
	for range connectAttempts {
		if ctx.Err() != nil {
			return bluetooth.Device{}, ctx.Err()
		}
		dev, err := adapter.Connect(addr, bluetooth.ConnectionParams{})
		// On macOS a failed connection can come back as an empty device with no error.
		if err == nil && dev.Address == (bluetooth.Address{}) {
			err = errors.New("the device refused the connection")
		}
		if err == nil {
			return dev, nil
		}
		lastErr = err
	}
	return bluetooth.Device{}, lastErr
}

// disconnect waits for the connection to close, so that the battery can be found again.
func disconnect(dev bluetooth.Device) {
	dev.Disconnect()
	for range 30 {
		if up, err := dev.Connected(); err != nil || !up {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type bleLink struct {
	dev           bluetooth.Device
	notify, write bluetooth.DeviceCharacteristic
	notifications chan []byte
	noResponse    bool // the board only accepts writes without response
}

func openLink(ctx context.Context, dev bluetooth.Device) (*bleLink, error) {
	services, err := dev.DiscoverServices(nil)
	if err != nil {
		return nil, fmt.Errorf("discovering services: %w", err)
	}
	l := &bleLink{dev: dev, notifications: make(chan []byte, 64)}
	var haveNotify, haveWrite bool
	for _, svc := range services {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		chars, err := svc.DiscoverCharacteristics(nil)
		if err != nil {
			return nil, fmt.Errorf("discovering characteristics: %w", err)
		}
		for _, ch := range chars {
			switch ch.UUID() {
			case notifyUUID:
				l.notify, haveNotify = ch, true
			case writeUUID:
				l.write, haveWrite = ch, true
			}
		}
	}
	if !haveNotify || !haveWrite {
		return nil, errNotBattery
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	err = l.notify.EnableNotifications(func(data []byte) {
		// Never block here: this runs on the Bluetooth stack's own thread.
		select {
		case l.notifications <- bytes.Clone(data):
		default:
		}
	})
	if err != nil {
		return nil, fmt.Errorf("enabling notifications: %w", err)
	}
	return l, nil
}

func (l *bleLink) Notifications() <-chan []byte { return l.notifications }

func (l *bleLink) Write(p []byte) error {
	if !l.noResponse {
		_, err := l.write.Write(p)
		if err == nil {
			return nil
		}
		if up, connErr := l.dev.Connected(); connErr != nil || !up {
			return fmt.Errorf("the connection was lost: %w", err)
		}
		l.noResponse = true
	}
	_, err := l.write.WriteWithoutResponse(p)
	return err
}

func (l *bleLink) close() {
	// Without a connection this would only wait for a timeout.
	if up, err := l.dev.Connected(); err == nil && up {
		l.notify.EnableNotifications(nil)
	}
}
