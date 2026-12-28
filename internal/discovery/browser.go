package discovery

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Browser owns the live device list and publishes snapshots to subscribers.
// Each subscriber receives the current list immediately, then only changes.
type Browser struct {
	mu          sync.Mutex
	devices     []Device
	subscribers map[chan []Device]struct{}
	refresh     atomic.Bool
}

// Refresh starts a new query series soon, for a user looking at the list. It
// must not be called periodically: continuous discovery backs off by design.
func (b *Browser) Refresh() { b.refresh.Store(true) }

func (b *Browser) Snapshot() []Device {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Device{}, b.devices...)
}

func (b *Browser) Subscribe() (<-chan []Device, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subscribers == nil {
		b.subscribers = make(map[chan []Device]struct{})
	}
	ch := make(chan []Device, 1)
	b.subscribers[ch] = struct{}{}
	ch <- append([]Device{}, b.devices...)
	return ch, func() { b.mu.Lock(); defer b.mu.Unlock(); delete(b.subscribers, ch) }
}

func (b *Browser) publish(devices []Device) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.Equal(b.devices, devices) {
		return
	}
	b.devices = slices.Clone(devices)
	for ch := range b.subscribers {
		select {
		case <-ch:
		default:
		}
		ch <- append([]Device{}, devices...)
	}
}

// Run listens continuously. Queries back off, records are refreshed shortly
// before they expire, and sockets reopen when network interfaces change.
func (b *Browser) Run(ctx context.Context) {
	r := newRecords()
	for ctx.Err() == nil {
		if _, err := discover(ctx, "", r, b); err != nil {
			b.publish(nil)
			timer := time.NewTimer(3 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

// Find uses the shared discovery stream, including devices already cached.
func (b *Browser) Find(ctx context.Context, id string) (Device, error) {
	updates, unsubscribe := b.Subscribe()
	defer unsubscribe()
	for {
		select {
		case <-ctx.Done():
			return Device{}, ctx.Err()
		case devices := <-updates:
			for _, device := range devices {
				if device.ID == id {
					return device, nil
				}
			}
		}
	}
}
