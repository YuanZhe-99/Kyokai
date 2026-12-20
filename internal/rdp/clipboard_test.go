package rdp

import "testing"

// TestClipboardReopenStartsFresh checks that an outstanding read from the
// previous connection cannot satisfy or block a new connection's read.
func TestClipboardReopenStartsFresh(t *testing.T) {
	requests := 0
	send := func(packet []byte) error {
		if packet[0] == clipboardFormatDataRequest {
			requests++
		}
		return nil
	}
	c := clipboardChannel{ready: true, remoteText: true, shared: true, send: send, changed: func() {}}
	if err := c.request(); err != nil {
		t.Fatal(err)
	}
	c.OnClose()
	if err := c.OnOpen(send); err != nil {
		t.Fatal(err)
	}
	formats := make([]byte, 4+clipboardShortNameLength)
	formats[0] = clipboardUnicodeText
	if err := c.OnData(clipboardPDU(clipboardFormatList, 0, formats)); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("issued %d requests over two connections, want one per connection", requests)
	}
	if _, deliver, err := c.receive(clipboardFormatDataResponse, clipboardResponseOK, utf16le("fresh")); !deliver || err != nil {
		t.Fatalf("fresh reply lost on re-open: %v", err)
	}
}

// TestClipboardLateAcknowledgements checks that only the matching reply can
// allow a paste when many earlier format announcements were left unanswered.
func TestClipboardLateAcknowledgements(t *testing.T) {
	c := clipboardChannel{ready: true, send: func([]byte) error { return nil }}
	old := make(chan error, 1)
	if _, err := c.setText("old", old); err != nil {
		t.Fatal(err)
	}
	const copies = 4096
	for range copies {
		if _, err := c.setText("auto", nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(old) != 1 || <-old == nil {
		t.Fatal("the superseded paste was not cancelled")
	}
	latest := make(chan error, 1)
	if _, err := c.setText("latest", latest); err != nil {
		t.Fatal(err)
	}
	for range copies + 1 {
		if err := c.OnData(clipboardPDU(clipboardFormatListResponse, clipboardResponseFail, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if len(latest) != 0 {
		t.Fatal("an old reply settled the current paste")
	}
	if err := c.OnData(clipboardPDU(clipboardFormatListResponse, clipboardResponseOK, nil)); err != nil {
		t.Fatal(err)
	}
	if len(latest) != 1 || <-latest != nil {
		t.Fatal("the current acknowledgement did not release the paste")
	}
}

// BenchmarkClipboardDelayedAck measures a busy clipboard before its peer replies.
func BenchmarkClipboardDelayedAck(b *testing.B) {
	for b.Loop() {
		c := clipboardChannel{ready: true, send: func([]byte) error { return nil }}
		for range 4096 {
			if _, err := c.setText("auto", nil); err != nil {
				b.Fatal(err)
			}
		}
	}
}
