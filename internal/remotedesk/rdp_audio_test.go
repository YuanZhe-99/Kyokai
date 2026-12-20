package remotedesk

import (
	"encoding/binary"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/rdp"
)

// TestRDPAudioResumesAfterShortPackets checks that small packets do not lose fractional output frames.
func TestRDPAudioResumesAfterShortPackets(t *testing.T) {
	for _, rate := range []int{44100, 96000, 192000} {
		var r AudioResampler
		r.Configure(rate, 1, 16)
		frames := 0
		for range rate / 100 {
			frames += len(r.Convert([]byte{0, 64})) / 2
		}
		if frames != 480 {
			t.Errorf("%d Hz, got %d frames for 10 ms, want 480", rate, frames)
		}
	}
}

// TestRDPClosedAudioStats checks that a finished stream is no longer advertised as live.
func TestRDPClosedAudioStats(t *testing.T) {
	s := &rdpSession{}
	a := rdpAdapter{s: s}
	a.AudioFormatChanged(rdp.AudioFormat{SampleRate: 48000, Channels: 2})
	if !s.audioOn.Load() {
		t.Fatal("missing active audio")
	}
	s.closeAudioDec()
	if s.audioOn.Load() {
		t.Fatal("audio still reported active after close")
	}
}

// TestDecodeDVIADPCM verifies stereo IMA/DVI-ADPCM block decoding produces
// 16-bit LE PCM samples with the expected initial predictor values and length.
func TestDecodeDVIADPCM(t *testing.T) {
	// One stereo block: 4-byte L header + 4-byte R header + 4-byte L nibbles + 4-byte R nibbles = 16 bytes.
	// Produces 1 initial sample per channel + 8 nibble samples per channel = 9 stereo frames = 36 bytes.
	block := make([]byte, 16)
	binary.LittleEndian.PutUint16(block[0:2], uint16(1000)) // L predictor
	block[2] = 10                                           // L step index
	binary.LittleEndian.PutUint16(block[4:6], uint16(2000)) // R predictor
	block[6] = 10                                           // R step index
	block[8], block[9], block[10], block[11] = 0x12, 0x34, 0x89, 0xab
	block[12], block[13], block[14], block[15] = 0x21, 0x43, 0x98, 0xba

	got := decodeDVIADPCM(block, 2, 16, nil)
	if len(got) != 36 {
		t.Fatalf("len(got) = %d, want 36", len(got))
	}
	if l0 := int16(binary.LittleEndian.Uint16(got[0:2])); l0 != 1000 {
		t.Fatalf("initial L sample = %d, want 1000", l0)
	}
	if r0 := int16(binary.LittleEndian.Uint16(got[2:4])); r0 != 2000 {
		t.Fatalf("initial R sample = %d, want 2000", r0)
	}
}
