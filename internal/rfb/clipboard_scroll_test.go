package rfb

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

// TestScrollWheelMessageContinuousFlag verifies that Apple 0x17 scroll events
// set flags=2 (continuous trackpad, no forced 1-line minimum jump) when
// continuous is true and flags=0 (discrete wheel) when continuous is false.
func TestScrollWheelMessageContinuousFlag(t *testing.T) {
	// Sub-line trackpad movement (-2 points = scroll down in AppKit convention).
	cont := scrollWheelMessage(100, 200, 0, -2, scrollEvent{continuous: true})
	// Header: 0x06(1) + pad(1) + subkind(2) + body(38) + pos(4) -> flags is last 4 bytes before pos.
	// scrollWheelMessage body: wholeX(2)+wholeY(2)+wholeZ(2)+fixedX(4)+fixedY(4)+fixedZ(4)+roundX(4)+roundY(4)+roundZ(4)+phase(4)+momentum(4)+count(4)+flags(4) = 46 bytes, plus 4 bytes pos.
	body := cont[len(cont)-50:]
	wholeY := int16(binary.BigEndian.Uint16(body[2:4]))
	roundY := int32(binary.BigEndian.Uint32(body[22:26]))
	count := binary.BigEndian.Uint32(body[38:42])
	flags := binary.BigEndian.Uint32(body[42:46])
	if wholeY != 0 || roundY != -2 || count != 0 || flags != 2 {
		t.Fatalf("continuous scroll = (wholeY=%d roundY=%d count=%d flags=%d), want (0, -2, 0, 2)", wholeY, roundY, count, flags)
	}

	disc := scrollWheelMessage(100, 200, 0, -2, scrollEvent{continuous: false})
	dbody := disc[len(disc)-50:]
	dWholeY := int16(binary.BigEndian.Uint16(dbody[2:4]))
	dCount := binary.BigEndian.Uint32(dbody[38:42])
	dFlags := binary.BigEndian.Uint32(dbody[42:46])
	if dWholeY != -1 || dCount != 1 || dFlags != 0 {
		t.Fatalf("discrete scroll = (wholeY=%d count=%d flags=%d), want (-1, 1, 0)", dWholeY, dCount, dFlags)
	}
}

// TestClipboardTextUTF16Fallback verifies that Clipboard.Text decodes
// public.utf16-plain-text when public.utf8-plain-text is absent.
func TestClipboardTextUTF16Fallback(t *testing.T) {
	units := utf16.Encode([]rune("镜界剪贴板"))
	raw := make([]byte, len(units)*2)
	for i, u := range units {
		binary.NativeEndian.PutUint16(raw[i*2:], u)
	}
	cb := &Clipboard{
		Items: []ClipboardItem{{
			Flavors: []ClipboardFlavor{{Type: typeUTF16PlainText, Data: raw}},
		}},
	}
	got, ok := cb.Text()
	if !ok || got != "镜界剪贴板" {
		t.Fatalf("Clipboard.Text() = (%q, %v), want (%q, true)", got, ok, "镜界剪贴板")
	}
}
