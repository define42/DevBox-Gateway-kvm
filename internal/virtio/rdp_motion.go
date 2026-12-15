package virtio

import (
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/rdp/avc"
)

// Reserve a quarter of the fast frame interval for scheduling jitter.
const rdpFastFrameBudget = 3 * time.Second / (4 * avc.FrameRate)

// The frame writer owns this history. A rolling window of six substantial
// updates in 220 ms admits sustained video even with some scheduling jitter.
// The longer hold bridges brief pauses without waking an idle writer.
type rdpMotion struct {
	recent [6]struct {
		start time.Time
		work  time.Duration
	}
	next              int
	until             time.Time
	wheelBlockedUntil time.Time
}

// Count actual changed 16x16 blocks, since a guest can publish the entire
// scanout for a cursor blink. Require at least 1/16 of the picture.
func substantialChange(changed, total int) bool {
	return total > 0 && changed >= 4 && changed*16 >= total
}

func (m *rdpMotion) observe(start, sent time.Time, changed, total int) {
	elapsed := sent.Sub(start)
	// A single slow write, even for a small update, suppresses the wheel
	// boost without changing drag pacing or the sustained-motion average.
	if elapsed > rdpFastFrameBudget {
		m.wheelBlockedUntil = sent.Add(250 * time.Millisecond)
	}
	if !substantialChange(changed, total) {
		return
	}
	m.recent[m.next].start = start
	m.recent[m.next].work = elapsed
	m.next = (m.next + 1) % len(m.recent)
	if oldest := m.recent[m.next].start; oldest.IsZero() || start.Sub(oldest) > 220*time.Millisecond {
		return
	}

	// Average capture through socket write over the same frames, including
	// expensive ones. This also works with telemetry disabled.
	var work time.Duration
	for _, frame := range m.recent {
		work += frame.work
	}
	if work <= rdpFastFrameBudget*time.Duration(len(m.recent)) {
		m.until = start.Add(300 * time.Millisecond)
	}
}

func (m *rdpMotion) wheelAllowed() bool {
	return m.wheelBlockedUntil.IsZero() || !time.Now().Before(m.wheelBlockedUntil)
}

func (m *rdpMotion) active() bool {
	return !m.until.IsZero() && time.Now().Before(m.until)
}
