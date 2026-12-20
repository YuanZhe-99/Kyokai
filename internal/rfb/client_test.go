package rfb

import (
	"bytes"
	"context"
	"crypto/des"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math/bits"
	"net"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/outbox"
	"github.com/YuanZhe-99/Kyokai/internal/rfb/media"
)

// closingSink records whether closing an unstarted receive loop also stops negotiated media.
type closingSink struct {
	media.Sink
	stopped chan struct{}
}

// StreamStopped marks the end of the video and audio legs.
func (s *closingSink) StreamStopped(error) { close(s.stopped) }

// TestCloseBeforeRunReleasesMedia covers closing a viewer as soon as Dial returns.
func TestCloseBeforeRunReleasesMedia(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	go io.Copy(io.Discard, peer)
	ctx, cancel := context.WithCancelCause(t.Context())
	c := &Client{conn: conn, ctx: ctx, cancel: cancel, logger: slog.New(slog.DiscardHandler),
		outbox: outbox.New(), writer: outbox.NewWriter(conn), writerDone: make(chan struct{})}
	sink := &closingSink{stopped: make(chan struct{})}
	session := &mediaSession{sink: sink}
	session.stream = media.NewStream(media.StreamConfig{Sink: &mediaSink{Sink: sink, client: c, session: session}})
	c.media = session
	defer session.stream.Close()
	go func() {
		c.writerError = c.writer.Run(ctx, c.outbox)
		close(c.writerDone)
	}()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sink.stopped:
	case <-time.After(time.Second):
		t.Fatal("Close left the media stream running until Run")
	}
}

// TestCloseWithDrainsOrStopsWriter checks delivery to a healthy peer and bounds a stalled close.
func TestCloseWithDrainsOrStopsWriter(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		conn, peer := net.Pipe()
		defer peer.Close()
		ctx, cancel := context.WithCancelCause(t.Context())
		c := &Client{conn: conn, ctx: ctx, cancel: cancel, logger: slog.New(slog.DiscardHandler),
			outbox: outbox.New(), writer: outbox.NewWriter(conn), writerDone: make(chan struct{})}
		go func() {
			c.writerError = c.writer.Run(ctx, c.outbox)
			close(c.writerDone)
		}()
		done := make(chan error, 1)
		go func() { done <- c.CloseWith([]byte("last")) }()
		if !stalled {
			_ = peer.SetReadDeadline(time.Now().Add(2 * time.Second))
			data, err := io.ReadAll(peer)
			if err != nil || !bytes.HasSuffix(data, []byte("last")) {
				t.Fatalf("final bytes = %x, %v", data, err)
			}
		}
		select {
		case err := <-done:
			if !stalled && err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			_ = peer.Close()
			<-done
			t.Fatal("CloseWith blocked on a peer that stopped reading")
		}
		_ = c.Close()
	}
}

// testHandler records framebuffer updates and ignores every other event.
type testHandler struct {
	updates chan Update
}

func (h *testHandler) StateChanged(State) {}
func (h *testHandler) ResizeFramebuffer(width, height int) (*bgra.Image, error) {
	return nil, nil
}
func (h *testHandler) FramebufferUpdated(update Update) {
	if h.updates != nil {
		h.updates <- update
	}
}
func (h *testHandler) CursorChanged(*Cursor)                                    {}
func (h *testHandler) CursorMoved(x, y int)                                     {}
func (h *testHandler) DisplaysChanged(*DisplayLayout)                           {}
func (h *testHandler) ClipboardReceived(*Clipboard)                             {}
func (h *testHandler) ClipboardFailed(ClipboardProblem, error)                  {}
func (h *testHandler) Bell()                                                    {}
func (h *testHandler) KeyboardSourceChanged(KeyboardSource)                     {}
func (h *testHandler) StatusReceived(Status)                                    {}
func (h *testHandler) DeviceInfoReceived(DeviceInfo)                            {}
func (h *testHandler) RemoteDragChanged(*RemoteDrag)                            {}
func (h *testHandler) DropDestinationReceived(id uint32, path string)           {}
func (h *testHandler) SystemCommandsChanged([]SystemCommand)                    {}
func (h *testHandler) Accessibility(feature, message, replyTo uint32, _ []byte) {}
func (h *testHandler) ChooseSession(SessionRequest) (SessionChoice, error)      { return 0, nil }

// testPixels is a 2x2 BGRX frame the test server sends as one Raw rectangle.
var testPixels = []byte{
	0x10, 0x20, 0x30, 0x00, 0x40, 0x50, 0x60, 0x00,
	0x70, 0x80, 0x90, 0x00, 0xa0, 0xb0, 0xc0, 0x00,
}

// serveRFB plays a minimal RFB 3.8 server on conn: it offers securityType, checks the VNC
// password response against password, and sends one Raw update of testPixels.
func serveRFB(t *testing.T, conn net.Conn, securityType SecurityType, password string) {
	t.Helper()
	read := func(n int) []byte {
		b := make([]byte, n)
		if _, err := io.ReadFull(conn, b); err != nil {
			t.Errorf("server read: %v", err)
		}
		return b
	}
	write := func(b []byte) {
		if _, err := conn.Write(b); err != nil {
			t.Errorf("server write: %v", err)
		}
	}
	write([]byte("RFB 003.008\n"))
	if version := string(read(12)); version != "RFB 003.008\n" {
		t.Errorf("client version %q", version)
	}
	write([]byte{1, byte(securityType)})
	if selected := read(1)[0]; selected != byte(securityType) {
		t.Errorf("client selected %d", selected)
	}
	result := uint32(0)
	if securityType == SecurityVNCPassword {
		challenge := bytes.Repeat([]byte{0x5a, 0xc3}, 8)
		write(challenge)
		response := read(16)
		var key [8]byte
		copy(key[:], password)
		for i := range key {
			key[i] = bits.Reverse8(key[i])
		}
		block, _ := des.NewCipher(key[:])
		want := make([]byte, 16)
		block.Encrypt(want[:8], challenge[:8])
		block.Encrypt(want[8:], challenge[8:])
		if !bytes.Equal(response, want) {
			result = 1
		}
	}
	write(binary.BigEndian.AppendUint32(nil, result))
	if result != 0 {
		write(binary.BigEndian.AppendUint32(nil, 5))
		write([]byte("wrong"))
		return
	}
	read(1) // ClientInit
	init := binary.BigEndian.AppendUint16(nil, 2)
	init = binary.BigEndian.AppendUint16(init, 2)
	format := make([]byte, 16)
	pixelFormatBGRA.encode(format)
	init = append(init, format...)
	init = binary.BigEndian.AppendUint32(init, 4)
	write(append(init, "test"...))
	go io.Copy(io.Discard, conn)
	update := []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0}
	write(append(update, testPixels...))
}

// TestClientRawUpdate connects over net.Pipe with each supported standard security type and
// checks the pixels of one Raw rectangle.
func TestClientRawUpdate(t *testing.T) {
	tests := []struct {
		name         string
		securityType SecurityType
		password     string
	}{
		{"none", SecurityNone, ""},
		{"vnc password", SecurityVNCPassword, "secret"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer serverConn.Close()
			go serveRFB(t, serverConn, test.securityType, test.password)
			handler := &testHandler{updates: make(chan Update, 4)}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, err := Dial(ctx, Options{Conn: clientConn, Password: test.password, Mode: ModeControl}, handler)
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			// Kyokai: the session forgets the password after the sign-in.
			if client.options.Password != "" {
				t.Error("the client kept the password after the sign-in")
			}
			done := make(chan error, 1)
			go func() { done <- client.Run() }()
			select {
			case update := <-handler.updates:
				if update.Dirty != (Rectangle{Width: 2, Height: 2, Encoding: EncodingRaw}) {
					t.Errorf("dirty %v", update.Dirty)
				}
			case <-ctx.Done():
				t.Fatal("no framebuffer update")
			}
			client.Framebuffer(func(image *bgra.Image) {
				want := bytes.Clone(testPixels)
				for i := 3; i < len(want); i += 4 {
					want[i] = 0xff
				}
				if !bytes.Equal(image.Pix, want) {
					t.Errorf("pixels %x, want %x", image.Pix, want)
				}
			})
			client.Close()
			<-done
		})
	}
}

// TestClientVNCPasswordRejected checks that a failed VNC password surfaces as
// ErrAuthenticationFailed.
func TestClientVNCPasswordRejected(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()
	go serveRFB(t, serverConn, SecurityVNCPassword, "secret")
	_, err := Dial(context.Background(), Options{Conn: clientConn, Password: "other"}, &testHandler{})
	if !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("Dial error %v, want ErrAuthenticationFailed", err)
	}
}

// TestClientServerRefusals names the ways a Windows VNC server turns a
// connection away (Kyokai): closing before its greeting, as TightVNC and
// UltraVNC do to their own computer while loopback connections are off; a
// refusal with its reason; and RFB 3.3's MS-Logon type, kept whole.
func TestClientServerRefusals(t *testing.T) {
	refusal := func(w io.Writer) {
		_, _ = io.WriteString(w, "RFB 003.008\n")
		_, _ = w.Write([]byte{0})
		_ = binary.Write(w, binary.BigEndian, uint32(len("Loopback connections are not enabled")))
		_, _ = io.WriteString(w, "Loopback connections are not enabled")
	}
	msLogon := func(w io.Writer) {
		_, _ = io.WriteString(w, "RFB 003.003\n")
		_ = binary.Write(w, binary.BigEndian, uint32(0xFFFFFFFA))
	}
	for _, c := range []struct {
		name  string
		serve func(io.Writer)
		check func(error) bool
	}{
		{"closed before greeting", func(io.Writer) {}, func(err error) bool { return errors.Is(err, ErrClosedBeforeGreeting) }},
		{"refused with a reason", refusal, func(err error) bool {
			var r *RefusedError
			return errors.As(err, &r) && r.Reason == "Loopback connections are not enabled"
		}},
		{"MS-Logon on RFB 3.3", msLogon, func(err error) bool { return errors.Is(err, ErrUnsupportedServer) }},
	} {
		clientConn, serverConn := net.Pipe()
		go func() {
			// The client's version reply is read and dropped.
			go func() { _, _ = io.Copy(io.Discard, serverConn) }()
			c.serve(serverConn)
			_ = serverConn.Close()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := Dial(ctx, Options{Conn: clientConn, Password: "secret"}, &testHandler{})
		cancel()
		if !c.check(err) {
			t.Errorf("%s: Dial error %v", c.name, err)
		}
	}
}

// TestClientSignInDropped: a server that closes the connection during a
// sign-in, as a Mac does to repeated failures, is named for it (Kyokai).
func TestClientSignInDropped(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	go func() {
		defer serverConn.Close()
		_, _ = serverConn.Write([]byte("RFB 003.008\n"))
		_, _ = io.ReadFull(serverConn, make([]byte, 12))
		_, _ = serverConn.Write([]byte{1, byte(SecurityVNCPassword)})
		_, _ = io.ReadFull(serverConn, make([]byte, 1))
		_, _ = serverConn.Write(bytes.Repeat([]byte{0x5a}, 16))
		_, _ = io.ReadFull(serverConn, make([]byte, 16))
	}()
	_, err := Dial(context.Background(), Options{Conn: clientConn, Password: "secret"}, &testHandler{})
	if !errors.Is(err, ErrSignInDropped) {
		t.Fatalf("Dial error %v, want ErrSignInDropped", err)
	}
}

// TestClientOnlyNoneSendsNoPassword: asked for no security alone, a client
// facing a server that needs a password stops before choosing a type, so
// the server sees no failed sign-in (Kyokai).
func TestClientOnlyNoneSendsNoPassword(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	chose := make(chan bool, 1)
	go func() {
		defer serverConn.Close()
		_, _ = serverConn.Write([]byte("RFB 003.008\n"))
		_, _ = io.ReadFull(serverConn, make([]byte, 12))
		_, _ = serverConn.Write([]byte{2, byte(SecurityVNCPassword), byte(SecurityAppleRSA)})
		_, err := io.ReadFull(serverConn, make([]byte, 1))
		chose <- err == nil
	}()
	_, err := Dial(context.Background(), Options{Conn: clientConn, Methods: methodsOf(0, SecurityNone)}, &testHandler{})
	if !errors.Is(err, ErrUnsupportedServer) {
		t.Fatalf("Dial error %v, want ErrUnsupportedServer", err)
	}
	clientConn.Close()
	if <-chose {
		t.Error("the client chose a security type")
	}
}

// TestSecurityNoDowngrade is the regression test for credentials falling to weaker sign-ins: a user
// name and password go only to Apple's SRP (36, or 33 alongside 36), never to anonymous
// Diffie-Hellman (30), an unverified RSA key (33 alone), the VNC password's DES (2) or none (1); a
// password alone goes only to the VNC password, never to none.
func TestSecurityNoDowngrade(t *testing.T) {
	account := Options{Username: "user", Password: "secret"}
	tests := []struct {
		name    string
		options Options
		dialect Dialect
		offered []SecurityType
		want    SecurityType
		err     error
	}{
		{"SRP behind RSA", account, DialectApple, []SecurityType{30, 33, 36}, SecurityAppleRSA, nil},
		{"SRP alone", account, DialectApple, []SecurityType{36, 2}, SecurityAppleSRP, nil},
		{"Diffie-Hellman only", account, DialectApple, []SecurityType{30, 2, 1}, 0, ErrUnverifiedServer},
		{"RSA without SRP on Apple", account, DialectApple, []SecurityType{33}, 0, ErrUnsupportedServer},
		{"VNC password or none", account, DialectStandard, []SecurityType{2, 1}, 0, ErrUnsupportedServer},
		{"password, VNC password offered", Options{Password: "secret"}, DialectStandard, []SecurityType{1, 2}, SecurityVNCPassword, nil},
		{"password, none offered", Options{Password: "secret"}, DialectStandard, []SecurityType{1}, 0, ErrUnsupportedServer},
		{"no sign-in", Options{}, DialectStandard, []SecurityType{2, 1}, SecurityNone, nil},
	}
	for _, test := range tests {
		h := &handshake{
			options:   &test.options,
			info:      ServerInfo{Dialect: test.dialect, SecurityTypes: test.offered},
			preferred: defaultMethods(&test.options),
			fallback:  &securityFallback{},
		}
		got, err := h.chooseSecurityType()
		if test.err != nil {
			if !errors.Is(err, test.err) {
				t.Errorf("%s: error %v, want %v", test.name, err, test.err)
			}
			continue
		}
		if err != nil || got.Type != test.want {
			t.Errorf("%s: chose %v (%v), want %v", test.name, got, err, test.want)
		}
	}
}
