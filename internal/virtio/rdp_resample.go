package virtio

import (
	"encoding/binary"
	"math"

	"github.com/define42/DevBox-Gateway-kvm/internal/audio"
	"github.com/define42/DevBox-Gateway-kvm/internal/rdp"
)

const (
	rdpInputFrames  = audio.PacketBytes / audio.BytesPerFrame
	rdpOutputFrames = rdpInputFrames * rdp.AudioSampleRate / audio.SampleRate
	// The 48 kHz to 44.1 kHz ratio reduces to 160 input frames per 147 outputs.
	rdpPhases = 147
	rdpTaps   = 96
)

// MSTSC plays 48 kHz PCM at 44.1 kHz, accumulating delay and lowering pitch.
// Each writer converts complete 10 ms hub packets, so the fractional phase
// repeats exactly at packet boundaries. Only the filter history spans packets.
type rdpAudioResampler struct {
	samples [rdpTaps - 1 + rdpInputFrames][audio.Channels]float64
	output  [rdpOutputFrames * audio.BytesPerFrame]byte
	last    uint32
}

// One immutable set of low-pass coefficients shared by all sessions.
var rdpAudioFilter = newRDPAudioFilter() //nolint:gochecknoglobals

func newRDPAudioFilter() [rdpPhases][rdpTaps]float64 {
	// A Blackman-windowed sinc rolls off between 20 kHz and the new Nyquist
	// frequency (22.05 kHz). Shifting it by 48 samples adds 1 ms of delay
	// and lets us process the current packet without waiting for the next.
	const cutoff = 2.0 * 21000 / audio.SampleRate
	var filter [rdpPhases][rdpTaps]float64
	for phase := range filter {
		// Store the phases in output order so each 147-frame cycle is a
		// sequential walk through the table.
		fraction := float64(phase*rdpInputFrames%rdpOutputFrames) / rdpOutputFrames
		sum := 0.0
		for i := range filter[phase] {
			x := float64(i-(rdpTaps/2-1)) - fraction
			angle := 2 * math.Pi * x / rdpTaps
			window := 0.42 + 0.5*math.Cos(angle) + 0.08*math.Cos(2*angle)
			sinc := cutoff
			if x != 0 {
				sinc = math.Sin(math.Pi*cutoff*x) / (math.Pi * x)
			}
			filter[phase][i] = sinc * window
			sum += filter[phase][i]
		}
		// Keep a constant signal at the same level for every phase.
		for i := range filter[phase] {
			filter[phase][i] /= sum
		}
	}

	return filter
}

func (r *rdpAudioResampler) reset() {
	clear(r.samples[:rdpTaps-1])
}

// convert consumes one immutable hub packet. The returned PCM is valid until
// the next call on this writer. WriteAudio copies it before returning.
func (r *rdpAudioResampler) convert(packet audio.Packet) []byte {
	// Do not replay old samples after a pause. Timestamps are milliseconds
	// and may wrap or run slightly backwards when the guest catches up.
	if int32(packet.Timestamp-r.last) > 50 {
		r.reset()
	}
	r.last = packet.Timestamp
	for i := range rdpInputFrames {
		pcm := packet.PCM[i*audio.BytesPerFrame:]
		r.samples[rdpTaps-1+i] = [audio.Channels]float64{
			float64(int16(binary.LittleEndian.Uint16(pcm))),
			float64(int16(binary.LittleEndian.Uint16(pcm[2:]))),
		}
	}

	for i := range rdpOutputFrames {
		start := i * rdpInputFrames / rdpOutputFrames
		var left, right float64
		for j, weight := range &rdpAudioFilter[i%rdpPhases] {
			left += weight * r.samples[start+j][0]
			right += weight * r.samples[start+j][1]
		}
		out := r.output[i*audio.BytesPerFrame:]
		binary.LittleEndian.PutUint16(out, rdpPCM16(left))
		binary.LittleEndian.PutUint16(out[2:], rdpPCM16(right))
	}
	copy(r.samples[:rdpTaps-1], r.samples[rdpInputFrames:])

	return r.output[:]
}

func rdpPCM16(value float64) uint16 {
	return uint16(int16(min(math.MaxInt16, max(math.MinInt16, math.Round(value)))))
}
