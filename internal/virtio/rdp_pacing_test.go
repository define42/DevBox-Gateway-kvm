package virtio

import (
	"bytes"
	"image"
	"image/color"
	"testing"
	"testing/synctest"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/rdp"
	"github.com/define42/DevBox-Gateway-kvm/internal/rdp/avc"
)

func TestRDPLinearDisplayFixedPacing(t *testing.T) {
	t.Parallel()
	d := newRDPTestDisplayWithConfig(t, RDPConfig{H264: true})
	if got := d.linearInterval; got != time.Second/30 {
		t.Fatalf("linear capture interval = %v, want 30 FPS", got)
	}
}

func TestRDPAdaptiveMotion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &rdpFrameWriter{graphics: true, session: &rdp.Session{}}
		const base, fast = time.Second / 30, time.Second / 60
		check := func(want time.Duration) {
			t.Helper()
			if got := w.frameInterval(); got != want {
				t.Fatalf("frame interval = %v, want %v", got, want)
			}
		}
		for i := range 12 {
			w.lastFrame = time.Now()
			w.motion.observe(w.lastFrame, time.Now(), 250, 4000)
			if i < 5 {
				check(base)
			} else {
				check(fast)
			}
			time.Sleep(base)
		}
		// Brief quiet periods should not cause the cap to oscillate.
		time.Sleep(100 * time.Millisecond)
		check(fast)
		time.Sleep(200 * time.Millisecond)
		check(base)
		w.motion.observe(time.Now(), time.Now(), 4000, 4000)
		check(base)
	})
}

func TestRDPMotionRequiresSustainedChangesAndHeadroom(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name           string
		changed, total int
		spacing, work  time.Duration
	}{
		{"small area", 249, 4000, time.Second / 30, 0},
		{"tiny surface", 1, 1, time.Second / 30, 0},
		{"missing size", 4, 0, time.Second / 30, 0},
		{"slow publication", 4000, 4000, time.Second / 20, 0},
		{"slow processing", 4000, 4000, time.Second / 30, 15 * time.Millisecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var motion rdpMotion
				for range 24 {
					start := time.Now()
					time.Sleep(tt.work)
					motion.observe(start, time.Now(), tt.changed, tt.total)
					if motion.active() {
						t.Fatal("unexpected fast pacing")
					}
					time.Sleep(tt.spacing - tt.work)
				}
			})
		})
	}
}

func TestRDPWheelCooldownPreservesDragAndMotion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &rdpFrameWriter{graphics: true, interaction: newRDPInteraction()}
		w.interaction.observe([]rdp.InputEvent{{Kind: rdp.InputPointer, Buttons: 8}})
		frame := func(work time.Duration, changed int) {
			start := time.Now()
			time.Sleep(work)
			w.motion.observe(start, time.Now(), changed, 64)
		}
		const budget = 12500 * time.Microsecond
		frame(budget, 1)
		if w.frameInterval() != time.Second/60 {
			t.Fatal("frame at budget suppressed wheel pacing")
		}
		frame(budget+time.Nanosecond, 1)
		slow := time.Now()
		if w.frameInterval() != time.Second/30 {
			t.Fatal("slow small update did not suppress wheel pacing")
		}
		w.interaction.observe([]rdp.InputEvent{{Kind: rdp.InputRelativePointer, DX: 1, Buttons: 1}})
		if w.frameInterval() != time.Second/60 {
			t.Fatal("wheel cooldown suppressed dragging")
		}
		w.interaction.observe([]rdp.InputEvent{{Kind: rdp.InputRelativePointer}})
		for range 6 {
			frame(time.Millisecond, 4)
			time.Sleep(time.Second/30 - time.Millisecond)
		}
		time.Sleep(time.Until(slow.Add(250*time.Millisecond - time.Nanosecond)))
		if w.motion.wheelAllowed() || w.frameInterval() != time.Second/60 {
			t.Fatal("wheel cooldown ended early or suppressed sustained motion")
		}
		time.Sleep(time.Nanosecond)
		if !w.motion.wheelAllowed() {
			t.Fatal("wheel cooldown did not expire")
		}
	})
}

func TestRDPMotionBacksOffAndRecovers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var motion rdpMotion
		stream := func(work time.Duration) {
			for range 12 {
				start := time.Now()
				time.Sleep(work)
				motion.observe(start, time.Now(), 4000, 4000)
				time.Sleep(time.Second/30 - work)
			}
		}
		stream(5 * time.Millisecond)
		if !motion.active() {
			t.Fatal("sustained motion did not increase the rate")
		}
		// The fast frames alone would be frequent enough to sustain a boost.
		// Together the two costs exceed the available processing budget.
		for i := range 24 {
			start := time.Now()
			work := 8 * time.Millisecond
			if i%2 == 0 {
				work = 25 * time.Millisecond
			}
			time.Sleep(work)
			motion.observe(start, time.Now(), 4000, 4000)
			time.Sleep(max(0, time.Second/60-work))
		}
		if motion.active() {
			t.Fatal("alternating fast and slow frames renewed the boost")
		}
		stream(5 * time.Millisecond)
		if !motion.active() {
			t.Fatal("fast pacing did not recover")
		}
	})
}

func TestRDPFrameIntervals(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		graphics bool
		buttons  uint8
		want     time.Duration
	}{
		{name: "normal AVC", graphics: true, want: time.Second / 30},
		{name: "drag AVC", graphics: true, buttons: 1, want: time.Second / 60},
		{name: "wheel AVC", graphics: true, buttons: 8, want: time.Second / 60},
		{name: "normal bitmap", want: time.Second / 30},
		{name: "drag bitmap", buttons: 1, want: time.Second / 30},
		{name: "wheel bitmap", buttons: 16, want: time.Second / 30},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				interaction := newRDPInteraction()
				if test.buttons != 0 {
					interaction.observe([]rdp.InputEvent{{Kind: rdp.InputRelativePointer, DX: 1, Buttons: test.buttons}})
				}
				writer := &rdpFrameWriter{interaction: interaction, graphics: test.graphics, session: &rdp.Session{}}
				if got := writer.frameInterval(); got != test.want {
					t.Fatalf("interval = %v, want %v", got, test.want)
				}
			})
		})
	}
}

func TestRDPPacingCoalescesDamageBeforeCapture(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		display := newFramebuffer()
		defer display.shutdown()
		img := image.NewRGBA(image.Rect(0, 0, 128, 128))
		if err := display.flushDamage(128, 128, img, nil); err != nil {
			t.Fatal(err)
		}
		writer := &rdpFrameWriter{graphics: true, lastFrame: time.Now()}
		display.copyFrameChanges(&writer.frame, false)
		previous := bytes.Clone(writer.frame.pix)
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		defer timer.Stop()

		for i, point := range []image.Point{{X: 2, Y: 3}, {X: 100, Y: 100}} {
			time.Sleep(5 * time.Millisecond)
			img.SetRGBA(point.X, point.Y, color.RGBA{R: byte(i + 1), A: 255})
			rect := image.Rectangle{Min: point, Max: point.Add(image.Pt(1, 1))}
			if err := display.flushDamage(128, 128, img, []image.Rectangle{rect}); err != nil {
				t.Fatal(err)
			}
			// Refresh requests are paced too; otherwise they could defeat the cap.
			writer.force = true
			if paced, err := writer.writeWhenReady(display, timer); err != nil || paced != timer.C {
				t.Fatalf("frame was not deferred before capture: %v, %v", paced, err)
			}
			if !bytes.Equal(writer.frame.pix, previous) || writer.avc != nil {
				t.Fatal("paced frame performed copying or encoder work")
			}
		}
		<-timer.C
		if got := time.Since(writer.lastFrame); got != time.Second/30 {
			t.Fatalf("pacing deadline = %v, want base interval", got)
		}
		if damage := display.copyFrameChanges(&writer.frame, false); len(damage) != 2 {
			t.Fatalf("skipped updates did not retain both damaged tiles: %v", damage)
		}
		if !bytes.Equal(writer.frame.pix, img.Pix) {
			t.Fatal("coalescing lost an intermediate or latest update")
		}
	})
}

// A transport-less Session rejects encoded output after codec work. That allows
// exercising real capture/encode pacing without a network clock or a test hook
// in production. Pending refreshes remain paced even when output cannot be sent.
func TestRDPBoundsCaptureAndEncoding(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		display := newFramebuffer()
		defer display.shutdown()
		img := image.NewRGBA(image.Rect(0, 0, 16, 16))
		if err := display.flush(16, 16, img); err != nil {
			t.Fatal(err)
		}
		writer := &rdpFrameWriter{
			session:  &rdp.Session{Width: 16, Height: 16},
			graphics: true, force: true,
		}
		defer writer.close()
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		defer timer.Stop()
		if _, err := writer.writeWhenReady(display, timer); err != nil {
			t.Fatal(err)
		}
		if writer.avc.FrameRate() != avc.FrameRate {
			t.Fatal("writer did not retain a stable 60-FPS codec clock")
		}
		updates := time.NewTicker(time.Second / 120)
		defer updates.Stop()
		end := time.NewTimer(time.Second)
		defer end.Stop()
		captures := 0
		for {
			before := writer.lastFrame
			paced, err := writer.writeWhenReady(display, timer)
			if err != nil {
				t.Fatal(err)
			}
			if writer.lastFrame != before {
				captures++
			}
			select {
			case <-end.C:
				if captures != 30 {
					t.Fatalf("captured/encoded %d frames in one second after initialization, want %d", captures, 30)
				}

				return
			case <-updates.C:
				img.Pix[0]++
				if err := display.flush(16, 16, img); err != nil {
					t.Fatal(err)
				}
			case <-paced:
			}
			timer.Stop()
		}
	})
}

func TestRDPResizeRetainsPacing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		writer := &rdpFrameWriter{
			session: &rdp.Session{Width: 128, Height: 128, BitsPerPixel: 32},
			width:   64, height: 64, graphics: true,
			motion:      rdpMotion{until: time.Now().Add(time.Hour)},
			interaction: newRDPInteraction(),
		}
		defer writer.close()
		step := []rdp.InputEvent{{Kind: rdp.InputPointer, Buttons: 8}}
		writer.interaction.observe(step)
		if err := writer.updateSize(); err != nil {
			t.Fatal(err)
		}
		if got := writer.frameInterval(); got != time.Second/30 {
			t.Fatalf("resize changed base interval: %v", got)
		}
		writer.interaction.observe(step)
		if !writer.interaction.fast(true) {
			t.Fatal("wheel burst before resize prevented a new boost")
		}
		// A later AVC session must not inherit motion or wheel activity from before fallback.
		writer.motion.until = time.Now().Add(time.Hour)
		if !writer.updateGraphics(nil) || writer.frameInterval() != time.Second/30 || writer.motion.active() {
			t.Fatal("bitmap fallback retained motion pacing")
		}
		if writer.interaction.fast(true) {
			t.Fatal("bitmap fallback retained wheel pacing")
		}
	})
}
