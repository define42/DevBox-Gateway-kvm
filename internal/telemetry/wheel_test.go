package telemetry

import (
	"math"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestWheelWaitsForPublishedChangesOnSameConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		collector := New()
		viewer, other := collector.Connect(), collector.Connect()
		start := time.Now()
		at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }

		viewer.WheelInput(start, 3)
		viewer.WheelInput(at(4), 1)
		other.WheelFrame(at(5), at(6), true)
		viewer.WheelFrame(at(-2), at(7), true)
		viewer.WheelFrame(start, at(8), true)
		viewer.WheelFrame(at(10), at(9), true)
		viewer.WheelFrame(at(10), at(12), false)
		viewer.WheelFrame(at(13), at(14), false)
		first := collector.Snapshot().WheelLatency
		if first.Changed.Samples != 1 || *first.Changed.P50Ms != 12 || first.Changed.Merged != 3 ||
			first.Substantial.Samples != 0 || first.Substantial.P50Ms != nil || first.Substantial.P95Ms != nil {
			t.Fatalf("unexpected first observation: %+v", first)
		}

		// The second changed observation starts now. The substantial wait
		// still spans all five steps from the earliest receipt.
		viewer.WheelInput(at(15), 1)
		viewer.WheelFrame(at(18), at(20), true)
		viewer.WheelFrame(at(22), at(25), true)
		viewer.Close()
		want := &WheelLatencySnapshot{
			Changed:     WheelLatencyStats{P50Ms: new(5.0), P95Ms: new(12.0), Samples: 2, Merged: 3},
			Substantial: WheelLatencyStats{P50Ms: new(20.0), P95Ms: new(20.0), Samples: 1, Merged: 4},
		}
		if got := collector.Snapshot().WheelLatency; !reflect.DeepEqual(got, want) {
			t.Fatalf("independent wheel observations = %+v, want %+v", got, want)
		}
	})
}

func TestWheelTimeoutsAndResets(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		collector := New()
		viewer := collector.Connect()
		viewer.WheelInput(time.Now(), 1)
		time.Sleep(time.Second)
		// A fresh input must start a new wait even without a heartbeat.
		viewer.WheelInput(time.Now(), 1)
		time.Sleep(10 * time.Millisecond)
		viewer.WheelFrame(time.Now(), time.Now(), false)
		time.Sleep(990 * time.Millisecond)
		viewer.WheelFrame(time.Now(), time.Now(), true)
		viewer.WheelInput(time.Now(), 1)
		time.Sleep(time.Second)
		// Expire idle waits once on a heartbeat even with no sends.
		collector.Snapshot()
		viewer.WheelInput(time.Now(), 1)
		viewer.ResetWheel()
		time.Sleep(time.Second)
		viewer.WheelFrame(time.Now(), time.Now(), true)
		viewer.WheelInput(time.Now(), 1)
		viewer.Close()
		for _, c := range []*Connection{nil, viewer} {
			c.WheelInput(time.Now(), 1)
			time.Sleep(time.Second)
			c.WheelFrame(time.Now(), time.Now(), true)
			c.ResetWheel()
		}
		other := collector.Connect()
		other.WheelInput(time.Time{}, 5)
		other.WheelInput(time.Now(), 0)
		other.WheelInput(time.Now(), -1)
		time.Sleep(time.Second)
		want := &WheelLatencySnapshot{
			Changed:     WheelLatencyStats{P50Ms: new(10.0), P95Ms: new(10.0), Samples: 1, Timeouts: 2},
			Substantial: WheelLatencyStats{Timeouts: 3},
		}
		if got := collector.Snapshot().WheelLatency; !reflect.DeepEqual(got, want) {
			t.Fatalf("wheel timeouts = %+v, want %+v", got, want)
		}
	})
}

func TestWheelTimeoutBeforeReset(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		collector := New()
		viewer := collector.Connect()
		viewer.WheelInput(time.Now(), 1)
		time.Sleep(time.Second)
		viewer.ResetWheel()
		viewer.WheelInput(time.Now(), 1)
		time.Sleep(time.Second)
		viewer.Close()
		got := collector.Snapshot().WheelLatency
		if got.Changed.Timeouts != 2 || got.Substantial.Timeouts != 2 {
			t.Fatalf("reset dropped an expired wait: %+v", got)
		}
	})
}

func TestWheelPercentilesUseLast128AcrossViewers(t *testing.T) {
	t.Parallel()
	collector := New()
	viewers := []*Connection{collector.Connect(), collector.Connect()}
	start := time.Now()
	// Fill the ring with descending latencies. A snapshot must leave
	// insertion order intact so the next eight samples evict the slowest.
	for i := 136; i > 0; i-- {
		if i == 8 {
			collector.Snapshot()
		}
		viewer := viewers[i%2]
		viewer.WheelInput(start, 1)
		viewer.WheelFrame(start.Add(time.Nanosecond), start.Add(time.Duration(i)*time.Millisecond), true)
	}
	got := collector.Snapshot().WheelLatency
	for _, metric := range []WheelLatencyStats{got.Changed, got.Substantial} {
		if metric.Samples != 136 || *metric.P50Ms != 64 || *metric.P95Ms != 122 {
			t.Fatalf("unexpected rolling percentiles (%+v), want 64ms and 122ms after 136 samples", metric)
		}
	}
}

func TestWheelSnapshotValidation(t *testing.T) {
	t.Parallel()
	for _, metric := range []WheelLatencyStats{
		{P50Ms: new(1.0), P95Ms: new(1.0)},
		{Samples: 1},
		{Samples: 1, P50Ms: new(1.0)},
		{Samples: 1, P50Ms: new(-1.0), P95Ms: new(1.0)},
		{Samples: 1, P50Ms: new(1.0), P95Ms: new(1000.001)},
		{Samples: 1, P50Ms: new(1.0), P95Ms: new(0.0)},
		{Samples: 1, P50Ms: new(math.NaN()), P95Ms: new(1.0)},
		{Samples: 1, P50Ms: new(1.0), P95Ms: new(math.Inf(1))},
		{Samples: math.MaxUint64, P50Ms: new(1.0), P95Ms: new(1.0)},
		{Merged: math.MaxUint64},
		{Timeouts: math.MaxUint64},
	} {
		for _, wheel := range []*WheelLatencySnapshot{{Changed: metric}, {Substantial: metric}} {
			snapshot := Snapshot{Version: Version, Sequence: 1, WheelLatency: wheel}
			if err := snapshot.Validate(); err == nil {
				t.Fatalf("invalid wheel metric accepted: %+v", wheel)
			}
		}
	}
}

func TestWheelConcurrentObservation(t *testing.T) {
	t.Parallel()
	collector := New()
	viewer := collector.Connect()
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for range 100 {
				viewer.WheelInput(time.Now(), 2)
				viewer.WheelFrame(time.Now(), time.Now(), true)
				viewer.ResetWheel()
			}
		})
	}
	for range 20 {
		if err := collector.Snapshot().Validate(); err != nil {
			t.Fatalf("invalid concurrent snapshot: %v", err)
		}
	}
	viewer.Close()
	group.Wait()
	if viewer.wheelPending.Load() {
		t.Fatal("wheel wait survived close")
	}
}
