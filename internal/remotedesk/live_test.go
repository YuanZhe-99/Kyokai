package remotedesk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"image"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/rdp"
)

// liveCollector receives frames, cursor updates, and clipboard events for live
// compatibility tests and verifies non-black pixel variance.
type liveCollector struct {
	mu           sync.Mutex
	fb           *bgra.Image
	frames       atomic.Uint64
	firstFrameAt time.Time
	startedAt    time.Time
	firstCh      chan struct{}
	firstOnce    sync.Once
	resizes      int
	cursors      int
	clipboards   []string
}

func newLiveCollector() *liveCollector {
	return &liveCollector{
		startedAt: time.Now(),
		firstCh:   make(chan struct{}),
	}
}

func (c *liveCollector) ResizeFramebuffer(w, h int) (*bgra.Image, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fb = bgra.New(w, h)
	c.resizes++
	return c.fb, nil
}

func (c *liveCollector) FramebufferUpdated(rect image.Rectangle) {
	c.frames.Add(1)
	if !rect.Empty() {
		c.firstOnce.Do(func() {
			c.mu.Lock()
			c.firstFrameAt = time.Now()
			c.mu.Unlock()
			close(c.firstCh)
		})
	}
}

func (c *liveCollector) CursorChanged(*bgra.Cursor) {
	c.mu.Lock()
	c.cursors++
	c.mu.Unlock()
}
func (c *liveCollector) CursorMoved(int, int)          {}
func (c *liveCollector) DisplaysChanged([]DisplayInfo) {}
func (c *liveCollector) AudioReceived([]float32)       {}
func (c *liveCollector) ClipboardReceived(text string) {
	c.mu.Lock()
	c.clipboards = append(c.clipboards, text)
	c.mu.Unlock()
}

// nonBlackPixels returns (nonBlackCount, width, height) for the latest framebuffer.
func (c *liveCollector) nonBlackPixels() (int, int, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fb == nil {
		return 0, 0, 0
	}
	nonBlack := 0
	for y := range c.fb.Height {
		row := c.fb.Pix[y*c.fb.Stride : y*c.fb.Stride+c.fb.Width*4]
		for x := 0; x < len(row); x += 4 {
			if row[x] > 4 || row[x+1] > 4 || row[x+2] > 4 {
				nonBlack++
			}
		}
	}
	return nonBlack, c.fb.Width, c.fb.Height
}

// TestLiveCompatibility runs real-machine compatibility checks against targets
// specified via environment variables when KYOKAI_LIVE_TEST=1.
func TestLiveCompatibility(t *testing.T) {
	if os.Getenv("KYOKAI_LIVE_TEST") != "1" {
		t.Skip("set KYOKAI_LIVE_TEST=1 to run live server compatibility tests")
	}
	lib := core.Shared()
	t.Logf("kyokai_core loaded=%v h264=%v hevc=%v",
		lib != nil,
		lib != nil && lib.DecoderAvailable("h264"),
		lib != nil && lib.DecoderAvailable("hevc"))

	if addr := os.Getenv("KYOKAI_LIVE_WIN_RDP"); addr != "" {
		t.Run("Windows11_RDP", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
			if err != nil {
				t.Fatalf("dial %s: %v", addr, err)
			}
			fp, err := rdp.Probe(ctx, conn, "localhost")
			_ = conn.Close()
			if err != nil {
				t.Fatalf("rdp.Probe(%s): %v", addr, err)
			}
			if len(fp) != 64 {
				t.Fatalf("unexpected fingerprint length %d: %q", len(fp), fp)
			}
			t.Logf("Windows11 RDP Probe OK: sha256:%s", fp[:16]+"...")

			// Verify NLA CredSSP handshake against real Windows 11 TermService
			// cleanly reports ErrAuthRequired (with AuthNone) or ErrAuthFailed
			// (with invalid dummy credentials) without any MCS/CredSSP protocol error.
			var rnd [8]byte
			_, _ = rand.Read(rnd[:])
			col := newLiveCollector()
			_, err = Dial(ctx, Config{
				Protocol:      ProtocolRDP,
				Address:       addr,
				AuthMethod:    AuthAccount,
				Username:      "kyokai_probe_" + hex.EncodeToString(rnd[:4]),
				Password:      hex.EncodeToString(rnd[:]),
				HardwareCodec: true,
				VerifyHostKey: func(string, bool) error { return nil },
			}, col)
			if !IsKind(err, ErrAuthFailed) {
				t.Fatalf("Windows11 NLA handshake with dummy creds: got %v, want ErrAuthFailed", err)
			}
			t.Logf("Windows11 RDP TLS+NLA+CredSSP handshake verified (clean ErrAuthFailed on dummy creds)")
		})
	}

	runSessionCheck := func(t *testing.T, name string, cfg Config, expectResize bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		col := newLiveCollector()
		sess, err := Dial(ctx, cfg, col)
		if err != nil {
			t.Fatalf("%s Dial failed: %v", name, err)
		}
		runDone := make(chan error, 1)
		go func() { runDone <- sess.Run() }()
		defer func() {
			_ = sess.Close()
			select {
			case <-runDone:
			case <-time.After(3 * time.Second):
			}
		}()

		select {
		case <-col.firstCh:
		case err := <-runDone:
			t.Fatalf("%s ended before first frame: %v", name, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("%s timed out waiting for first frame", name)
		}

		// Exercise pointer, scroll, key, clipboard, and optional dynamic resize.
		_ = sess.SendPointer(100, 100, 0)
		_ = sess.SendPointer(100, 100, 1)
		_ = sess.SendPointer(100, 100, 0)
		_ = sess.SendScroll(100, 100, 0, -20)
		_ = sess.SendText("kyokai")
		_ = sess.SetClipboard("kyokai-v090")
		if expectResize {
			if err := sess.SetDisplay(1024, 640, 100); err != nil {
				t.Logf("%s SetDisplay note: %v", name, err)
			}
		}
		time.Sleep(1200 * time.Millisecond)

		nonBlack, w, h := col.nonBlackPixels()
		st := sess.Stats()
		firstMS := col.firstFrameAt.Sub(col.startedAt).Milliseconds()
		t.Logf("%s OK: proto=%q sec=%q codec=%q hw=%v size=%dx%d firstFrame=%dms frames=%d nonBlack=%d decode=%.2fms drops=%d",
			name, st.Protocol, st.Security, st.Codec, st.HardwareAccelerated, w, h, firstMS, col.frames.Load(), nonBlack, st.DecodeMS, st.FramesDropped)
		if w <= 0 || h <= 0 || col.frames.Load() == 0 {
			t.Fatalf("%s invalid framebuffer state: %dx%d frames=%d", name, w, h, col.frames.Load())
		}
		if nonBlack == 0 {
			t.Fatalf("%s framebuffer is completely black (%dx%d)", name, w, h)
		}
		select {
		case err := <-runDone:
			if err != nil && !errors.Is(err, net.ErrClosed) {
				t.Fatalf("%s exited unexpectedly: %v", name, err)
			}
		default:
		}
	}

	if addr := os.Getenv("KYOKAI_LIVE_XRDP"); addr != "" {
		t.Run("WSL_xrdp", func(t *testing.T) {
			runSessionCheck(t, "WSL_xrdp", Config{
				Protocol:      ProtocolRDP,
				Address:       addr,
				AuthMethod:    AuthNone, // xrdp TLS login/session or set KYOKAI_LIVE_XRDP_USER
				Username:      os.Getenv("KYOKAI_LIVE_XRDP_USER"),
				Password:      os.Getenv("KYOKAI_LIVE_XRDP_PASS"),
				Width:         1280,
				Height:        720,
				Clipboard:     true,
				Audio:         true,
				HardwareCodec: true,
				VerifyHostKey: func(string, bool) error { return nil },
			}, true)
		})
	}

	if addr := os.Getenv("KYOKAI_LIVE_WESTON_RDP"); addr != "" {
		t.Run("WSL_Weston_FreeRDP3_RDPGFX", func(t *testing.T) {
			runSessionCheck(t, "WSL_Weston_RDP", Config{
				Protocol:      ProtocolRDP,
				Address:       addr,
				AuthMethod:    AuthNone,
				Width:         1280,
				Height:        720,
				Clipboard:     true,
				Audio:         false,
				HardwareCodec: true,
				VerifyHostKey: func(string, bool) error { return nil },
			}, true)
		})
	}

	if addr := os.Getenv("KYOKAI_LIVE_TIGERVNC"); addr != "" {
		t.Run("WSL_TigerVNC", func(t *testing.T) {
			runSessionCheck(t, "WSL_TigerVNC", Config{
				Protocol:      ProtocolVNC,
				Address:       addr,
				AuthMethod:    AuthPassword,
				Password:      os.Getenv("KYOKAI_LIVE_VNC_PASS"),
				Clipboard:     true,
				HardwareCodec: true,
				VerifyHostKey: func(string, bool) error { return nil },
			}, true)
		})
	}

	if addr := os.Getenv("KYOKAI_LIVE_TIGHTVNC"); addr != "" {
		t.Run("WSL_TightVNC", func(t *testing.T) {
			runSessionCheck(t, "WSL_TightVNC", Config{
				Protocol:      ProtocolVNC,
				Address:       addr,
				AuthMethod:    AuthPassword,
				Password:      os.Getenv("KYOKAI_LIVE_VNC_PASS"),
				Clipboard:     true,
				HardwareCodec: true,
				VerifyHostKey: func(string, bool) error { return nil },
			}, false)
		})
	}

	if addr := os.Getenv("KYOKAI_LIVE_WAYVNC"); addr != "" {
		t.Run("WSL_wayvnc_RSAAES", func(t *testing.T) {
			runSessionCheck(t, "WSL_wayvnc", Config{
				Protocol:      ProtocolVNC,
				Address:       addr,
				AuthMethod:    AuthAccount,
				Username:      os.Getenv("KYOKAI_LIVE_WAYVNC_USER"),
				Password:      os.Getenv("KYOKAI_LIVE_VNC_PASS"),
				Clipboard:     true,
				HardwareCodec: true,
				VerifyHostKey: func(string, bool) error { return nil },
			}, true)
		})
	}
}
