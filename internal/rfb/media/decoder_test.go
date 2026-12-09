package media

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// TestAppendAVCCAsAnnexB verifies that 4-byte big-endian AVCC/HVCC length-prefixed
// NAL units are converted into Annex B start-code framing without losing payload bytes.
func TestAppendAVCCAsAnnexB(t *testing.T) {
	nal1 := []byte{0x40, 0x01, 0x0c}
	nal2 := []byte{0x26, 0x01, 0xaf, 0x00, 0x55}
	var src []byte
	src = binary.BigEndian.AppendUint32(src, uint32(len(nal1)))
	src = append(src, nal1...)
	src = binary.BigEndian.AppendUint32(src, uint32(len(nal2)))
	src = append(src, nal2...)

	got, err := appendAVCCAsAnnexB(nil, src)
	if err != nil {
		t.Fatalf("appendAVCCAsAnnexB: %v", err)
	}
	want := append([]byte{0, 0, 0, 1}, nal1...)
	want = append(want, 0, 0, 0, 1)
	want = append(want, nal2...)
	if !bytes.Equal(got, want) {
		t.Fatalf("appendAVCCAsAnnexB mismatch:\n got: %x\nwant: %x", got, want)
	}

	// Already Annex B input is passed through unchanged.
	already := append([]byte{0, 0, 0, 1}, nal1...)
	got2, err := appendAVCCAsAnnexB(nil, already)
	if err != nil {
		t.Fatalf("appendAVCCAsAnnexB passthrough: %v", err)
	}
	if !bytes.Equal(got2, already) {
		t.Fatalf("Annex B passthrough mismatch: got %x want %x", got2, already)
	}
}
