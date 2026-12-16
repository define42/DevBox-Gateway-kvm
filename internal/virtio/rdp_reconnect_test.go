//go:build integration

package virtio

import (
	"bytes"
	"image"
	"testing"
)

// A static guest at its sign-in screen ignores the lock shortcut. The display is still on.
func TestRDPDisplayReconnectRequestsGuestRepaint(t *testing.T) {
	t.Parallel()
	d := newRDPTestDisplayWithConfig(t, RDPConfig{LockOnDisconnect: true})
	input := &rdpInputSink{events: make(chan rdpInputSinkEvent, 32)}
	d.SetInput(input)
	g := NewGPU(11, nil, make([]byte, 4<<20), d)
	d.SetResizeHandler(g.SetDisplaySize)
	conn := connectRDPAudioTestSession(t, d)
	writeRDPInputUnicode(t, conn, true, 'a')
	assertRDPAudioTestKey(t, input, true, 'a')
	want := gpuBootPattern(image.Rect(0, 0, 800, 600))
	const resourceID = 7
	writeGuest := gpuBootAttach(t, g, resourceID, want, 0)
	gpuDamageOK(t, g, gpuTelemetryTransferCommand(resourceID, want.Bounds(), 0))
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdSetScanout, resourceID, want.Bounds()))
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdResourceFlush, resourceID, want.Bounds()))
	gpuBootAssertFrame(t, d.snapshot(), want)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitRDPClientCount(t, d, 0)
	assertRDPAudioTestKey(t, input, false, 'a')
	assertRDPAudioTestKey(t, input, true, 0xffeb)
	assertRDPAudioTestKey(t, input, true, 'l')
	assertRDPAudioTestKey(t, input, false, 'l')
	assertRDPAudioTestKey(t, input, false, 0xffeb)
	g.WriteDeviceConfig(4, []byte{gpuEventDisplay})
	conn = connectRDPAudioTestSession(t, d)
	defer conn.Close()
	writeRDPInputUnicode(t, conn, true, 'b')
	assertRDPAudioTestKey(t, input, true, 'b')
	if gpuResizeRead(g, deviceCfgOffset, 4)&gpuEventDisplay == 0 {
		t.Fatal("no display refresh requested after reconnecting to a blanked display")
	}
	blank := bytes.Repeat([]byte{0, 0, 0, 255}, 800*600)
	if !bytes.Equal(d.snapshot().pix, blank) {
		t.Fatal("replayed the pre-disconnect frame")
	}
	// Partial damage must not expose the rest of the old screen.
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdResourceFlush, resourceID, image.Rect(0, 0, 8, 16)))
	if !bytes.Equal(d.snapshot().pix[16*800*4:], blank[16*800*4:]) {
		t.Fatal("partial damage revealed stale pixels")
	}
	// Simulate the guest handling the display event with a fresh full frame.
	want.Pix[len(want.Pix)-4] ^= 0xff
	writeGuest()
	gpuDamageOK(t, g, gpuTelemetryTransferCommand(resourceID, want.Bounds(), 0))
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdResourceFlush, resourceID, want.Bounds()))
	gpuBootAssertFrame(t, d.snapshot(), want)
}
