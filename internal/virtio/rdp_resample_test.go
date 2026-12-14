package virtio

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/define42/DevBox-Gateway-kvm/internal/audio"
)

func TestRDPAudioResamplerTiming(t *testing.T) {
	t.Parallel()

	// A non-integral number of cycles per packet exercises the filter
	// across packet boundaries. The other channel is above the output
	// Nyquist frequency and must not alias into the audible band.
	const amplitude = 16000
	var resampler rdpAudioResampler
	packet := audio.Packet{PCM: make([]byte, audio.PacketBytes)}
	for block := range 100 {
		// Cross the 32-bit millisecond wrap during playback.
		packet.Timestamp = uint32(block*10) - 500
		for i := range 480 {
			phase := 2 * math.Pi * float64(block*480+i) / 48000
			left := int16(math.Round(amplitude * math.Sin(997*phase)))
			right := int16(math.Round(amplitude * math.Sin(23000*phase)))
			binary.LittleEndian.PutUint16(packet.PCM[4*i:], uint16(left))
			binary.LittleEndian.PutUint16(packet.PCM[4*i+2:], uint16(right))
		}
		out := resampler.convert(packet)
		if len(out) != 441*4 {
			t.Fatalf("packet %d: got %d bytes, want 441 stereo frames", block, len(out))
		}
		for i := range 441 {
			frame := block*441 + i
			if frame < 100 { // Let the filter fill once at stream start.
				continue
			}
			seconds := float64(frame)/44100 - 0.001 // 1 ms filter delay.
			want := amplitude * math.Sin(2*math.Pi*997*seconds)
			left := int16(binary.LittleEndian.Uint16(out[4*i:]))
			right := int16(binary.LittleEndian.Uint16(out[4*i+2:]))
			if math.Abs(float64(left)-want) > 3 || math.Abs(float64(right)) > 8 {
				t.Fatalf("frame %d: got (%d, %d), want (%.1f, 0)", frame, left, right, want)
			}
		}
	}
}

func TestRDPAudioResamplerHistory(t *testing.T) {
	t.Parallel()

	// Opposite full-scale values test channel separation and saturation.
	frame := []byte{0xff, 0x7f, 0, 0x80}
	source := bytes.Repeat(frame, 480)
	silence := make([]byte, 480*4)
	var resampler rdpAudioResampler
	resampler.convert(audio.Packet{PCM: source})
	out := resampler.convert(audio.Packet{PCM: source, Timestamp: 10})
	if !bytes.Equal(out, bytes.Repeat(frame, 441)) || !bytes.Equal(source, bytes.Repeat(frame, 480)) {
		t.Fatal("resampling changed the constant signal or wrote to shared input")
	}
	quiet := make([]byte, 441*4)
	out = resampler.convert(audio.Packet{PCM: silence, Timestamp: 20})
	if !bytes.Equal(out[:4], frame) {
		t.Fatal("lost filter history between adjacent packets")
	}
	resampler.convert(audio.Packet{PCM: source, Timestamp: 30})
	if !bytes.Equal(resampler.convert(audio.Packet{PCM: silence, Timestamp: 1000}), quiet) {
		t.Fatal("replayed stale audio after a pause")
	}
	resampler.convert(audio.Packet{PCM: source, Timestamp: 1010})
	resampler.reset()
	if !bytes.Equal(resampler.convert(audio.Packet{PCM: silence, Timestamp: 1020}), quiet) {
		t.Fatal("replayed stale audio after a dropped packet")
	}
}
