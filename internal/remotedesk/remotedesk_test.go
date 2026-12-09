package remotedesk

import (
	"encoding/binary"
	"math"
	"testing"
)

// TestAudioResampler44100MonoTo48kStereo verifies PCM resampling from 44.1 kHz
// mono s16le to 48 kHz stereo float32 preserves duration and amplitude.
func TestAudioResampler44100MonoTo48kStereo(t *testing.T) {
	var r AudioResampler
	r.Configure(44100, 1, 16)
	const inFrames = 441
	raw := make([]byte, inFrames*2)
	for i := range inFrames {
		// 16384 -> +0.5 float32
		binary.LittleEndian.PutUint16(raw[i*2:], uint16(int16(16384)))
	}
	out := r.Convert(raw)
	if want := 480 * 2; len(out) != want {
		t.Fatalf("got %d float32 samples, want %d", len(out), want)
	}
	for i, v := range out {
		if math.Abs(float64(v)-0.5) > 0.01 {
			t.Fatalf("sample %d = %v, want ~0.5", i, v)
		}
	}
}

// TestAudioResampler48kStereoPassthrough verifies 48 kHz stereo s16le passes
// through with exact left/right channel separation.
func TestAudioResampler48kStereoPassthrough(t *testing.T) {
	var r AudioResampler
	r.Configure(48000, 2, 16)
	raw := make([]byte, 4)
	neg := int16(-16384)
	binary.LittleEndian.PutUint16(raw[0:2], uint16(int16(16384)))
	binary.LittleEndian.PutUint16(raw[2:4], uint16(neg))
	out := r.Convert(raw)
	if len(out) != 2 || math.Abs(float64(out[0])-0.5) > 0.001 || math.Abs(float64(out[1])+0.5) > 0.001 {
		t.Fatalf("got %v, want [0.5, -0.5]", out)
	}
}
