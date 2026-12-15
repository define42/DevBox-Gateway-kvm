package virtio

import (
	"image"
	"testing"
	"testing/synctest"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/rdp"
	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
)

// Use real conversion, change masks and encoding. Advance the clock at the
// transport boundary to control exactly when each encoded frame is delivered.
func TestRDPWheelPublicationToSend(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		collector := telemetry.New()
		w := &rdpFrameWriter{
			width: 64, height: 64, graphics: true, session: &rdp.Session{Width: 64, Height: 64, BitsPerPixel: 32},
			stats: rdpFrameStats{telemetry: collector.Connect()},
		}
		defer w.shutdown()
		if _, err := w.ensureAVC(); err != nil {
			t.Fatal(err)
		}
		display := newFramebuffer()
		defer display.shutdown()
		img := image.NewRGBA(image.Rect(0, 0, 64, 64))
		publish := func() {
			t.Helper()
			if err := display.flushDamage(64, 64, img, []image.Rectangle{img.Rect}); err != nil {
				t.Fatal(err)
			}
		}
		deliver := func(force bool) {
			t.Helper()
			w.lastFrame = time.Now()
			if _, err := w.captureAVC(display, force); err != nil {
				t.Fatal(err)
			}
			data, err := w.avc.EncodePrepared()
			if err != nil || len(data) == 0 {
				t.Fatalf("encode produced %d bytes, err=%v", len(data), err)
			}
			time.Sleep(time.Millisecond)
			if !force {
				w.observeAVCSend(time.Now())
			}
		}
		publish()
		deliver(true)
		img.Pix[0] = 255
		if err := display.Flush(64, 64, img); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
		w.stats.telemetry.WheelInput(time.Now(), 1)
		time.Sleep(2 * time.Millisecond)
		deliver(false) // Captured after input but published before it.
		publish()
		if sent, err := w.writeGraphics(display); !sent || err != nil {
			t.Fatalf("unchanged capture should advance without a payload: sent=%v err=%v", sent, err)
		}
		img.Pix[4] = 255
		publish()
		// No transport. A real payload that wasn't sent must not count.
		if sent, err := w.writeGraphics(display); sent || err != nil {
			t.Fatalf("unexpected transport-less send: sent=%v err=%v", sent, err)
		}
		deliver(true)
		if got := collector.Snapshot().WheelLatency; got.Changed.Samples != 0 || got.Substantial.Samples != 0 {
			t.Fatalf("ineligible send counted: %+v", got)
		}

		time.Sleep(5 * time.Millisecond)
		img.Pix[8] = 255
		publish()
		deliver(false)
		got := collector.Snapshot().WheelLatency
		if got.Changed.Samples != 1 || *got.Changed.P50Ms != 10 || got.Substantial.Samples != 0 {
			t.Fatalf("single pixel result = %+v, want changed only at 10 ms", got)
		}
		time.Sleep(19 * time.Millisecond)
		for i := range img.Pix {
			img.Pix[i] = 255
		}
		publish()
		deliver(false)
		got = collector.Snapshot().WheelLatency
		if got.Changed.Samples != 1 || *got.Changed.P50Ms != 10 ||
			got.Substantial.Samples != 1 || *got.Substantial.P50Ms != 30 {
			t.Fatalf("full update result = %+v, want 10 ms and 30 ms", got)
		}
	})
}

func TestRDPWheelDisplayReset(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		collector := telemetry.New()
		v := &rdpViewer{interaction: newRDPInteraction(), telemetry: collector.Connect(), refresh: make(chan struct{}, 1)}
		defer v.telemetry.Close()
		input := []rdp.InputEvent{{Kind: rdp.InputPointer, Buttons: 8}}
		session := &rdp.Session{Width: 128, Height: 128, BitsPerPixel: 32}
		v.observeInput(session, time.Now(), input) // Bitmap only.
		if v.interaction.fast(true) {
			t.Fatal("bitmap wheel primed H.264 pacing")
		}
		arm := func() {
			v.telemetry.WheelInput(time.Now(), v.interaction.observe(input))
			time.Sleep(time.Millisecond)
		}
		arm()
		control := make([]byte, 22)
		control[2], control[14] = 7, 35
		v.displayControl(control)
		if !v.suppressed.Load() || v.interaction.fast(true) {
			t.Fatal("minimization retained wheel pacing")
		}
		control[18] = 1
		v.displayControl(control)
		if v.suppressed.Load() || len(v.refresh) != 1 {
			t.Fatal("showing the desktop did not request a refresh")
		}
		v.telemetry.WheelFrame(time.Now(), time.Now(), true)
		arm()
		w := &rdpFrameWriter{session: session, interaction: v.interaction, stats: rdpFrameStats{telemetry: v.telemetry}}
		if err := w.updateSize(); err != nil {
			t.Fatal(err)
		}
		v.telemetry.WheelFrame(time.Now(), time.Now(), true)
		if got := collector.Snapshot().WheelLatency; *got != (telemetry.WheelLatencySnapshot{}) {
			t.Fatalf("display reset leaked pending samples: %+v", got)
		}
	})
}
