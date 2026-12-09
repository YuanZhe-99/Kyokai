package rfb

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// TestEnableContinuousUpdatesMessage verifies RFB message 150 framing.
func TestEnableContinuousUpdatesMessage(t *testing.T) {
	got := enableContinuousUpdatesMessage(true, 1920, 1080)
	want := []byte{150, 1, 0, 0, 0, 0, 0x07, 0x80, 0x04, 0x38}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %x, want %x", got, want)
	}
}

// TestQEMUExtendedKeyEventMessage verifies RFB message 255 submessage 0 framing.
func TestQEMUExtendedKeyEventMessage(t *testing.T) {
	b := qemuExtendedKeyEventMessage(true, 0x0061, 0x1E)
	if len(b) != 12 {
		t.Fatalf("expected 12 bytes, got %d", len(b))
	}
	if b[0] != 255 || b[1] != 0 {
		t.Fatalf("header = %x %x", b[0], b[1])
	}
	if got := binary.BigEndian.Uint16(b[2:4]); got != 1 {
		t.Fatalf("downFlag = %d, want 1", got)
	}
	if got := binary.BigEndian.Uint32(b[4:8]); got != 0x0061 {
		t.Fatalf("keysym = %#x, want 0x61", got)
	}
	if got := binary.BigEndian.Uint32(b[8:12]); got != 0x1E {
		t.Fatalf("keycode = %#x, want 0x1e", got)
	}
}
