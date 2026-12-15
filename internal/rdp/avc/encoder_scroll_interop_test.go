package avc

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"os/exec"
	"testing"
)

// TestEncoderScrollFFmpegCompatibility checks both the moving page and the
// stationary desktop. Vertical predictions can cross slice boundaries, and
// odd pixel steps change which rows contribute to each chroma sample.
func TestEncoderScrollFFmpegCompatibility(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	const width, height = 1280, 720
	encoder, err := NewEncoderWithOptions(width, height, Options{Threads: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()

	desktop := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(desktop, desktop.Rect, image.White, image.Point{}, draw.Src)
	draw.Draw(desktop, image.Rect(0, 0, width, 48), image.Black, image.Point{}, draw.Src)
	viewport := image.Rect(320, 48, 960, 672)
	page := image.NewRGBA(image.Rect(0, 0, viewport.Dx(), viewport.Dy()+512))
	for y := range page.Rect.Dy() {
		for x := range page.Rect.Dx() {
			// Distinct colored bands make stale predictions visible in all planes.
			column := x / 16
			page.SetRGBA(x, y, color.RGBA{
				R: byte(31*column + y), G: byte(11*column + 3*y), B: byte(7*column + 61*(y/24)), A: 255,
			})
		}
	}

	var stream bytes.Buffer
	var expected [][]byte
	damage := []image.Rectangle{desktop.Rect}
	offset := 0
	// Reverse direction, exercise both extremes of a 320-pixel search, then
	// force a refresh of an identical page before scrolling again.
	for i, delta := range []int{0, 96, 129, -96, 320, -320, 0, 128, -129} {
		offset += delta
		draw.Draw(desktop, viewport, page, image.Pt(0, offset), draw.Src)
		force := delta == 0
		pixels := packedBGRXForPreparation(desktop)
		if err := encoder.PrepareBGRXDamage(pixels, desktop.Stride, width, height, damage, force); err != nil {
			t.Fatalf("prepare frame %d: %v", i, err)
		}
		data, err := encoder.EncodePrepared()
		if err != nil {
			t.Fatalf("encode frame %d: %v", i, err)
		}
		kind := byte(1)
		if force {
			kind = 5
		}
		if slices := countNAL(data, kind); slices != 4 {
			t.Fatalf("frame %d: got %d slices of NAL type %d, want four", i, slices, kind)
		}
		stream.Write(data)
		expected = append(expected, referenceI420(width, height, desktop))
	}

	decoded := decodeDamageInteropStream(t, ffmpeg, stream.Bytes())
	const luma = width * height
	const frameSize = luma * 3 / 2
	if len(decoded) != len(expected)*frameSize {
		t.Fatalf("decoded %d bytes, want %d frames of %d bytes", len(decoded), len(expected), frameSize)
	}
	for i, want := range expected {
		got := decoded[i*frameSize : (i+1)*frameSize]
		for y := 0; y < height; y += 16 {
			for x := 0; x < width; x += 16 {
				block := image.Rect(x, y, x+16, y+16)
				chroma := image.Rect(x/2, y/2, x/2+8, y/2+8)
				checkDamageInteropBlock(t, i, "Y", 0, width, block, got, want)
				checkDamageInteropBlock(t, i, "U", luma, width/2, chroma, got, want)
				checkDamageInteropBlock(t, i, "V", luma+luma/4, width/2, chroma, got, want)
			}
		}
	}
}
