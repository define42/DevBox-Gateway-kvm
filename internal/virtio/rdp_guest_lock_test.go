package virtio

import (
	"bytes"
	"image"
	"testing"
)

func TestRDPBlankOnMonitorOff(t *testing.T) {
	t.Parallel()
	d := &RDPDisplay{framebuffer: newFramebuffer()}
	t.Cleanup(d.shutdown)
	g := NewGPU(11, nil, make([]byte, 1<<20), d)
	old := gpuBootPattern(image.Rect(0, 0, 128, 64))
	gpuBootAttach(t, g, 1, old, 0)
	gpuDamageOK(t, g, gpuTelemetryTransferCommand(1, old.Bounds(), 0))
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdSetScanout, 1, old.Bounds()))
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdResourceFlush, 1, old.Bounds()))
	if err := d.SetCursor(DisplayCursor{Image: old}); err != nil {
		t.Fatal(err)
	}
	saved := d.snapshot()
	gpuBootAssertFrame(t, saved, old)
	gpuDamageOK(t, g, gpuDamageCommand(gpuCmdSetScanout, 0, image.Rectangle{}))
	blank := d.snapshot()
	if blank.seq <= saved.seq || len(blank.pix) != len(saved.pix) ||
		!bytes.Equal(blank.pix, bytes.Repeat([]byte{0, 0, 0, 255}, len(saved.pix)/4)) {
		t.Fatal("powered-down display exposed retained desktop")
	}
	if cursor, _ := d.cursorSnapshot(); cursor.image != nil {
		t.Fatal("retained cursor after blank")
	}
	gpuBootAssertFrame(t, saved, old)
	if err := d.FlushDamage(128, 64, old, []image.Rectangle{image.Rect(0, 0, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	partial := d.snapshot()
	if !bytes.Equal(partial.pix[4:], blank.pix[4:]) {
		t.Fatal("partial repaint exposed stale pixels")
	}
}
