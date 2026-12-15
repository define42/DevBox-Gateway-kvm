package telemetry

import (
	"math"
	"slices"
	"time"
)

const (
	wheelWindowSize = 128
	wheelTimeout    = time.Second
)

// WheelLatencySnapshot aggregates server-side observations over all viewers.
// Each input can complete once per metric, on that viewer's own sends only.
type WheelLatencySnapshot struct {
	Changed     WheelLatencyStats `json:"changed"`
	Substantial WheelLatencyStats `json:"substantial"`
}

// WheelLatencyStats exposes rolling percentiles and worker-lifetime counters.
// The percentiles are null until the first successful observation.
type WheelLatencyStats struct {
	P50Ms    *float64 `json:"p50Ms"`
	P95Ms    *float64 `json:"p95Ms"`
	Samples  uint64   `json:"samples"`
	Merged   uint64   `json:"merged"`
	Timeouts uint64   `json:"timeouts"`
}

func (w *WheelLatencySnapshot) Validate() error {
	if w != nil && (!w.Changed.valid() || !w.Substantial.valid()) {
		return ErrSnapshot
	}

	return nil
}

func (s WheelLatencyStats) valid() bool {
	if s.Samples > math.MaxInt64 || s.Merged > math.MaxInt64 || s.Timeouts > math.MaxInt64 {
		return false
	}
	if s.Samples == 0 {
		return s.P50Ms == nil && s.P95Ms == nil
	}

	return s.P50Ms != nil && s.P95Ms != nil && finiteNonnegative(*s.P50Ms) && finiteNonnegative(*s.P95Ms) &&
		*s.P50Ms <= *s.P95Ms && *s.P95Ms <= float64(wheelTimeout/time.Millisecond)
}

// MonotonicAfter permits rolling percentiles to fall while rejecting counter
// resets or disappearing telemetry within a worker generation.
func (w *WheelLatencySnapshot) MonotonicAfter(previous *WheelLatencySnapshot) bool {
	return previous == nil || w != nil && w.Changed.advances(previous.Changed) &&
		w.Substantial.advances(previous.Substantial)
}

func (s WheelLatencyStats) advances(previous WheelLatencyStats) bool {
	return s.Samples >= previous.Samples && s.Merged >= previous.Merged && s.Timeouts >= previous.Timeouts
}

// Only the worker holds individual durations. Snapshot sorts a private copy
// after releasing the membership lock, preserving the ring's eviction order.
type wheelCounters struct {
	changed, substantial wheelWindow
}

type wheelWindow struct {
	recent                    [wheelWindowSize]time.Duration
	samples, merged, timeouts uint64
	next                      int
}

func (w *wheelWindow) snapshot() WheelLatencyStats {
	stats := WheelLatencyStats{Samples: w.samples, Merged: w.merged, Timeouts: w.timeouts}
	if w.samples != 0 {
		values := w.recent[:min(w.samples, wheelWindowSize)]
		slices.Sort(values)
		// Nearest rank: ceil(percent * count / 100), indexed from one.
		percentile := func(percent int) *float64 {
			rank := (percent*len(values) + 99) / 100

			return new(float64(values[rank-1]) / float64(time.Millisecond))
		}
		stats.P50Ms, stats.P95Ms = percentile(50), percentile(95)
	}

	return stats
}

func (w *wheelWindow) expire(start *time.Time, now time.Time) {
	if !start.IsZero() && now.Sub(*start) >= wheelTimeout {
		w.timeouts = boundedSum(w.timeouts, 1)
		*start = time.Time{}
	}
}

func (w *wheelWindow) input(start *time.Time, received time.Time, steps int) {
	w.expire(start, received)
	if start.IsZero() {
		*start = received
		steps--
	} else if received.Before(*start) {
		*start = received
	}
	w.merged = boundedSum(w.merged, uint64(steps))
}

func (w *wheelWindow) frame(start *time.Time, published, sent time.Time) {
	if start.IsZero() || !published.After(*start) || sent.Before(published) {
		return
	}
	w.recent[w.next] = sent.Sub(*start)
	w.next = (w.next + 1) % wheelWindowSize
	w.samples = boundedSum(w.samples, 1)
	*start = time.Time{}
}

// WheelInput starts independent waits for the next changed and substantial
// frames. Extra steps share each pending wait's earliest receipt time.
func (c *Connection) WheelInput(received time.Time, steps int) {
	if c == nil || received.IsZero() || steps <= 0 {
		return
	}
	c.collector.mu.Lock()
	defer c.collector.mu.Unlock()
	if c.closed.Load() {
		return
	}
	c.collector.wheel.changed.input(&c.wheelChanged, received, steps)
	c.collector.wheel.substantial.input(&c.wheelSubstantial, received, steps)
	c.wheelPending.Store(true)
}

// WheelFrame observes a successfully sent desktop change. A frame published
// before input but queued for encoding or delivery cannot complete the wait.
func (c *Connection) WheelFrame(published, sent time.Time, substantial bool) {
	if c == nil || !c.wheelPending.Load() {
		return
	}
	c.collector.mu.Lock()
	defer c.collector.mu.Unlock()
	if c.closed.Load() {
		return
	}
	c.expireWheelLocked(sent)
	c.collector.wheel.changed.frame(&c.wheelChanged, published, sent)
	if substantial {
		c.collector.wheel.substantial.frame(&c.wheelSubstantial, published, sent)
	}
	c.wheelPending.Store(!c.wheelChanged.IsZero() || !c.wheelSubstantial.IsZero())
}

func (c *Connection) expireWheelLocked(now time.Time) {
	c.collector.wheel.changed.expire(&c.wheelChanged, now)
	c.collector.wheel.substantial.expire(&c.wheelSubstantial, now)
	if c.wheelChanged.IsZero() && c.wheelSubstantial.IsZero() {
		c.wheelPending.Store(false)
	}
}

// ResetWheel discards pending observations on a session or display reset.
func (c *Connection) ResetWheel() {
	if c == nil {
		return
	}
	c.collector.mu.Lock()
	c.resetWheelLocked()
	c.collector.mu.Unlock()
}

func (c *Connection) resetWheelLocked() {
	// A reset can arrive between the one-second deadline and the next
	// heartbeat. Only cancel waits that have not already timed out.
	c.expireWheelLocked(time.Now())
	c.wheelChanged, c.wheelSubstantial = time.Time{}, time.Time{}
	c.wheelPending.Store(false)
}
