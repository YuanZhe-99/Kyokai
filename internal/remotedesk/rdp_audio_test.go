package remotedesk

import (
	"encoding/binary"
	"testing"
)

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
