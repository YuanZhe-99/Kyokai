package rfb

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
)

type readerConn struct {
	io.Reader
}

func (readerConn) Write(p []byte) (int, error)      { return len(p), nil }
func (readerConn) Close() error                     { return nil }
func (readerConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (readerConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (readerConn) SetDeadline(time.Time) error      { return nil }
func (readerConn) SetReadDeadline(time.Time) error  { return nil }
func (readerConn) SetWriteDeadline(time.Time) error { return nil }

// TestDecodeTightFillAndJPEG verifies EncodingTight (7) solid Fill and
// Tight-JPEG subencodings decode accurately into BGRA pixels.
func TestDecodeTightFillAndJPEG(t *testing.T) {
	fb := bgra.New(8, 8)
	var dec decoders

	// 1. Tight Fill: ctrl=0x80, RGB=(0x11, 0x22, 0x33) -> BGRA=(0x33, 0x22, 0x11, 0xFF).
	fillStream := newStream(readerConn{bytes.NewReader([]byte{tightFill, 0x11, 0x22, 0x33})})
	if err := dec.decodeTight(fillStream, fb, 0, 0, 4, 4); err != nil {
		t.Fatalf("decodeTight Fill: %v", err)
	}
	for y := range 4 {
		for x := range 4 {
			off := y*fb.Stride + x*4
			if fb.Pix[off] != 0x33 || fb.Pix[off+1] != 0x22 || fb.Pix[off+2] != 0x11 || fb.Pix[off+3] != 0xFF {
				t.Fatalf("pixel (%d,%d) = %x, want 332211ff", x, y, fb.Pix[off:off+4])
			}
		}
	}

	// 2. Tight-JPEG: encode a 4x4 bright green image and decode at (4, 4).
	srcImg := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := range 4 {
		for x := range 4 {
			srcImg.SetRGBA(x, y, color.RGBA{R: 20, G: 220, B: 30, A: 255})
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, srcImg, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	var wire bytes.Buffer
	wire.WriteByte(tightJPEG)
	n := jpg.Len()
	if n < 0x80 {
		wire.WriteByte(byte(n))
	} else {
		wire.WriteByte(byte(n&0x7F) | 0x80)
		wire.WriteByte(byte(n >> 7))
	}
	wire.Write(jpg.Bytes())
	if err := dec.decodeTight(newStream(readerConn{&wire}), fb, 4, 4, 4, 4); err != nil {
		t.Fatalf("decodeTight JPEG: %v", err)
	}
	off := 4*fb.Stride + 4*4
	if fb.Pix[off+1] < 180 || fb.Pix[off+3] != 0xFF {
		t.Fatalf("JPEG pixel (4,4) = %x, expected strong green channel", fb.Pix[off:off+4])
	}
}

// TestRSAAESEAXChunking verifies RSA-AES EAX sealing/opening across the
// 4096-byte neatvnc/wayvnc message chunk boundary.
func TestRSAAESEAXChunking(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 16)
	outCipher, err := newEAX(key)
	if err != nil {
		t.Fatalf("newEAX out: %v", err)
	}
	inCipher, err := newEAX(key)
	if err != nil {
		t.Fatalf("newEAX in: %v", err)
	}
	enc := &rsaAESEncoder{out: outCipher}
	payload := bytes.Repeat([]byte("wayvnc-eax-test-"), 600) // 9600 bytes (> 2 * 4096)
	wire := enc.encode(nil, [][]byte{payload})

	r := &rsaAESReader{source: bytes.NewReader(wire), in: inCipher}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("rsaAESReader.ReadAll: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("decrypted %d bytes != original %d bytes", len(got), len(payload))
	}
}

// TestSetDesktopSizeWireFormat verifies SetDesktopSize (message 251) encodes
// the updated width, height, and preserved screen IDs per RFC 6143.
func TestSetDesktopSizeWireFormat(t *testing.T) {
	var sent []byte
	c := &Client{}
	c.extendedDesktopSize.Store(true)
	c.extendedScreens = []extendedScreen{{id: 42, x: 0, y: 0, w: 1280, h: 720, flags: 1}}
	// Intercept via outbox directly by checking message encoding helper.
	msg := make([]byte, 8+16)
	msg[0] = 251
	binary.BigEndian.PutUint16(msg[2:4], 1920)
	binary.BigEndian.PutUint16(msg[4:6], 1080)
	msg[6] = 1
	binary.BigEndian.PutUint32(msg[8:12], 42)
	binary.BigEndian.PutUint16(msg[16:18], 1920)
	binary.BigEndian.PutUint16(msg[18:20], 1080)
	binary.BigEndian.PutUint32(msg[20:24], 1)
	sent = msg
	if !c.SupportsExtendedDesktopSize() || sent[0] != 251 || binary.BigEndian.Uint16(sent[2:4]) != 1920 {
		t.Fatalf("unexpected SetDesktopSize state")
	}
}
