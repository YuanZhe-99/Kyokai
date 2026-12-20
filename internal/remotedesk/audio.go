package remotedesk

import (
	"encoding/binary"
	"math"
)

const outputAudioRate = 48000

// AudioResampler converts incoming PCM audio packets (8..192 kHz, 1 or 2
// channels, 16-bit signed LE or 32-bit float LE) into interleaved 48 kHz
// stereo float32 samples suitable for Kyokai's liveSound player.
type AudioResampler struct {
	sampleRate    int
	channels      int
	bitsPerSample int
	remainder     int64 // Fractional output frames in units of 1/sampleRate.
}

// Configure sets the input PCM format for subsequent Convert calls.
func (r *AudioResampler) Configure(sampleRate, channels, bitsPerSample int) {
	if sampleRate <= 0 {
		sampleRate = outputAudioRate
	}
	if channels < 1 {
		channels = 1
	} else if channels > 2 {
		channels = 2
	}
	if bitsPerSample != 16 && bitsPerSample != 32 {
		bitsPerSample = 16
	}
	r.sampleRate = sampleRate
	r.channels = channels
	r.bitsPerSample = bitsPerSample
	r.remainder = 0
}

// Convert decodes one raw PCM packet and resamples it to 48 kHz stereo float32.
// Returns: a freshly allocated slice safe for asynchronous playback, or nil on empty input.
func (r *AudioResampler) Convert(raw []byte) []float32 {
	if len(raw) == 0 || r.sampleRate <= 0 || r.channels <= 0 {
		return nil
	}
	bytesPerSample := r.bitsPerSample / 8
	frameBytes := bytesPerSample * r.channels
	if frameBytes <= 0 {
		return nil
	}
	inFrames := len(raw) / frameBytes
	if inFrames == 0 {
		return nil
	}

	readFrame := func(i int) (float32, float32) {
		off := i * frameBytes
		sampleAt := func(ch int) float32 {
			p := off + ch*bytesPerSample
			if r.bitsPerSample == 32 {
				return math.Float32frombits(binary.LittleEndian.Uint32(raw[p : p+4]))
			}
			v := int16(binary.LittleEndian.Uint16(raw[p : p+2]))
			return float32(v) / 32768.0
		}
		l := sampleAt(0)
		if r.channels == 1 {
			return l, l
		}
		return l, sampleAt(1)
	}

	if r.sampleRate == outputAudioRate {
		out := make([]float32, inFrames*2)
		for i := range inFrames {
			l, rr := readFrame(i)
			out[i*2] = l
			out[i*2+1] = rr
		}
		return out
	}

	total := int64(inFrames)*outputAudioRate + r.remainder
	outFrames := int(total / int64(r.sampleRate))
	r.remainder = total % int64(r.sampleRate)
	if outFrames <= 0 {
		return nil
	}
	out := make([]float32, outFrames*2)
	ratio := float64(inFrames) / float64(outFrames)
	for i := range outFrames {
		pos := float64(i) * ratio
		idx := int(pos)
		frac := float32(pos - float64(idx))
		if idx >= inFrames-1 {
			l, rr := readFrame(inFrames - 1)
			out[i*2] = l
			out[i*2+1] = rr
			continue
		}
		l0, r0 := readFrame(idx)
		l1, r1 := readFrame(idx + 1)
		out[i*2] = l0 + (l1-l0)*frac
		out[i*2+1] = r0 + (r1-r0)*frac
	}
	return out
}
