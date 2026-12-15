package virtio

import (
	"sync"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/rdp"
)

const (
	rdpDragTimeout   = 150 * time.Millisecond
	rdpWheelBoost    = 220 * time.Millisecond
	rdpWheelBurstGap = 500 * time.Millisecond
)

// rdpInteraction belongs to one connection. Input wakes the writer on pacing
// changes without taking the framebuffer's pixel lock or polling while idle.
type rdpInteraction struct {
	mu         sync.Mutex
	dragUntil  time.Time
	wheelUntil time.Time
	lastWheel  time.Time
	x, y       uint16
	absolute   bool
	left       bool
	changed    chan struct{}
}

func newRDPInteraction() *rdpInteraction {
	return &rdpInteraction{changed: make(chan struct{}, 1)}
}

func (a *rdpInteraction) notification() <-chan struct{} {
	if a == nil {
		return nil
	}

	return a.changed
}

func (a *rdpInteraction) fast(wheelAllowed bool) bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()

	return now.Before(a.dragUntil) || (wheelAllowed && now.Before(a.wheelUntil))
}

func (a *rdpInteraction) resetWheel() {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastWheel = time.Time{}
	a.wheelUntil = time.Time{}
}

// observe returns the number of full wheel steps without held buttons. Each
// step has a synthetic release in the same batch, which must leave the boost intact.
func (a *rdpInteraction) observe(events []rdp.InputEvent) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	wasDragging := now.Before(a.dragUntil)
	steps := 0
	for _, event := range events {
		var moved bool
		switch event.Kind {
		case rdp.InputPointer:
			moved = a.absolute && a.left && (event.X != a.x || event.Y != a.y)
			a.x, a.y, a.absolute = event.X, event.Y, true
		case rdp.InputRelativePointer:
			moved = event.DX != 0 || event.DY != 0
			a.absolute = false
		default:
			continue
		}
		a.left = event.Buttons&1 != 0
		wheel := event.Buttons&(8|16) != 0
		if !a.left {
			a.dragUntil = time.Time{}
		} else if moved && !wheel {
			a.dragUntil = now.Add(rdpDragTimeout)
		}
		if wheel && event.Buttons&7 == 0 {
			steps++
		}
	}

	// Only the onset gets a head start. Sustained scrolling must qualify
	// through the same actual changes and processing budget as video.
	onset := steps > 0 && (a.lastWheel.IsZero() || now.Sub(a.lastWheel) > rdpWheelBurstGap)
	if onset {
		a.wheelUntil = now.Add(rdpWheelBoost)
	}
	if steps > 0 {
		a.lastWheel = now
	}
	if onset || wasDragging != now.Before(a.dragUntil) {
		select {
		case a.changed <- struct{}{}:
		default:
		}
	}

	return steps
}
