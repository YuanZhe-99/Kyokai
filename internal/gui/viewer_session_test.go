package gui

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"net"
	"os"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// viewerTestCore loads the decoder library without starting a host or engine.
func viewerTestCore(t *testing.T) *core.Lib {
	t.Helper()
	path := findCoreLibForTest()
	if path == "" {
		t.Skip("set KYOKAI_CORE_LIB to the built core for VP8 playback")
	}
	lib, err := core.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

// viewerVP8Frames returns a synthetic VP8 group. The four 16×16
// pictures were encoded locally with libvpx from uniform I420 planes, Y =
// 40, 85, 130, 175 and U = V = 128. Only the first frame is independent.
func viewerVP8Frames(t *testing.T) (videoStart, [][]byte) {
	t.Helper()
	start := videoStart{Codec: "vp8", Width: 16, Height: 16}
	var frames [][]byte
	for _, data := range []string{
		"1002009d012a100010000047088585889984880202000c0d6000feff552000",
		"b10100011010001800303ff40c000000fefd00a000",
		"b10100011010001800303ff40c000000febfc000",
		"b10100011010001800303ff40c000000fefd6b9000",
	} {
		frame, err := hex.DecodeString(data)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, frame)
	}
	return start, frames
}

// viewerVP8 opens the sample's native decoder on the caller's locked thread.
func viewerVP8(t *testing.T) (*core.Decoder, videoStart, [][]byte) {
	t.Helper()
	start, frames := viewerVP8Frames(t)
	header, _ := json.Marshal(start)
	dec, err := viewerTestCore(t).OpenDecoder(header)
	if err != nil {
		t.Fatal(err)
	}
	return dec, start, frames
}

// TestViewerContinuousBacklog holds one newer picture in the four-packet
// queue without overflowing it. Every VP8 dependency must still be decoded,
// but a decoder keeping pace one frame behind must not freeze the display.
func TestViewerContinuousBacklog(t *testing.T) {
	for _, multi := range []bool{false, true} {
		t.Run(fmt.Sprintf("multi=%t", multi), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				dec, start, frames := viewerVP8(t)
				defer dec.Close()
				v := &viewer{fpsCap: "30 fps", host: hostStats{DelayMS: 8, Frames: 25}, shown: -1, ready: -1}
				v.begin(start)
				show := v.show
				shown, pixels := &v.shown, &v.nv12s
				if multi {
					ds := &displayStream{index: 1}
					ds.begin(start)
					v.streams = map[int]*displayStream{1: ds}
					show = func(d *core.Decoder, data []byte, behind bool) error { return v.showStream(ds, d, data, behind) }
					shown, pixels = &ds.shown, &ds.nv12s
				}
				const interval = 40 * time.Millisecond
				duration := 10 * time.Second
				if os.Getenv("KYOKAI_TEST_LONG_SESSION") == "1" {
					duration = 30 * time.Minute
				}
				count := int(duration / interval)
				queue := make(chan []byte, videoWaiting)
				last := time.Now()
				var gap time.Duration
				var updates int
				for i := -len(frames); i <= count; i++ {
					time.Sleep(interval)
					n := (i + len(frames)) % len(frames)
					if i <= 0 {
						queue <- frames[n]
					}
					if i >= 0 && i < count {
						queue <- frames[(n+1)%len(frames)]
					}
					p := <-queue
					prev := *shown
					if err := show(dec, p, len(queue) != 0); err != nil {
						t.Fatalf("picture %d: %v", i, err)
					}
					v.present()
					gap = max(gap, time.Since(last))
					if *shown == prev {
						if i < 0 || i == count {
							t.Fatalf("no picture without backlog at %d", i)
						}
						continue
					}
					if i >= 0 && i < count {
						updates++
					}
					last = time.Now()
					if got, want := int(pixels[*shown][0]), 40+45*n; got < want-3 || got > want+3 {
						t.Fatalf("picture %d: Y = %d, want %d", i, got, want)
					}
				}
				t.Logf("%d queued VP8 frames, %d bitmap updates during backlog, longest gap %v", count, updates, gap)
				if gap > 200*time.Millisecond || updates >= count {
					t.Errorf("longest gap %v, converted %d of %d while behind", gap, updates, count)
				}
			})
		})
	}
}

// TestViewerStreamChangeKeepsVisiblePlanes checks MyGo's borrowed NV12
// pixels before the main thread commits a replacement stream's first picture.
func TestViewerStreamChangeKeepsVisiblePlanes(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dec, start, frames := viewerVP8(t)
	defer dec.Close()
	for _, multi := range []bool{false, true} {
		v := &viewer{shown: -1, ready: -1}
		ds := &displayStream{index: 1}
		begin, show := v.begin, v.show
		shown, pixels := &v.shown, &v.nv12s
		if multi {
			begin = ds.begin
			v.streams = map[int]*displayStream{1: ds}
			show = func(d *core.Decoder, data []byte, behind bool) error { return v.showStream(ds, d, data, behind) }
			shown, pixels = &ds.shown, &ds.nv12s
		}
		begin(start)
		for _, frame := range frames[:3] {
			if err := show(dec, frame, false); err != nil {
				t.Fatal(err)
			}
			v.present()
		}
		visible := pixels[*shown]
		before := bytes.Clone(visible)
		replacement := start
		replacement.Encoder = "replacement"
		begin(replacement)
		if err := show(dec, frames[0], false); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(visible, before) {
			t.Errorf("multi=%t: visible Y changed from %d to %d before present", multi, before[0], visible[0])
		}
		v.present()
		if got := pixels[*shown][0]; got > 43 {
			t.Errorf("replacement Y = %d", got)
		}
	}
}

// TestViewerRestoreAfterBackpressure restores a throttled tab while the
// control queue is full, and verifies the input order on the actual writer.
func TestViewerRestoreAfterBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := &viewer{fpsCap: "60 fps", out: make(chan []byte, 256), moved: make(chan struct{}, 1),
			bm: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))), host: hostStats{DelayMS: 8, Video: "live"}}
		w := &viewerWindow{}
		v.home.Store(w)
		key := append([]byte{packetControl}, `{"type":"key-frame"}`...)
		v.syncHidden(time.Now(), key, false, nil)
		time.Sleep(backgroundAfter)
		v.syncHidden(time.Now(), key, false, nil)
		if len(v.out) != 1 || !bytes.Contains(<-v.out, []byte(`"fps":2,`)) {
			t.Fatal("background rate was not requested")
		}
		for n := range cap(v.out) {
			v.queue(inputEvent{Kind: "text", Text: fmt.Sprint(n)})
		}
		v.queue(inputEvent{Kind: "scan", Code: 30, Down: false})
		w.cur = &group{zoom: v}
		v.restoreIfHidden()
		var wire bytes.Buffer
		done := make(chan struct{})
		go v.writer(&wire, done)
		go v.watchdog(done, key)
		time.Sleep(30 * time.Second)
		close(done)
		synctest.Wait()
		for n := range cap(v.out) + 1 {
			p, err := localapi.ReadPacket(&wire, nil)
			if err != nil {
				t.Fatalf("input %d: %v", n, err)
			}
			e := decodeQueuedInput(t, p)
			if n < cap(v.out) && (e.Kind != "text" || e.Text != fmt.Sprint(n)) || n == cap(v.out) && (e.Kind != "scan" || e.Down || e.Code != 30) {
				t.Fatalf("input %d: %+v", n, e)
			}
		}
		var restored, keys int
		for wire.Len() != 0 {
			p, err := localapi.ReadPacket(&wire, nil)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case bytes.Contains(p, []byte(`"fps":60,`)):
				restored++
			case bytes.Equal(p, key):
				keys++
			default:
				t.Fatalf("unexpected control %q", p)
			}
		}
		t.Logf("257 input events in order, 60 fps restores = %d, key requests = %d in 30s", restored, keys)
		if restored != 1 || keys != 1 {
			t.Errorf("restore count %d, key requests %d", restored, keys)
		}
	})
}

// TestViewerFramePosts holds the UI dispatcher for ten seconds of 120 fps
// video. A single main-thread callback must be enough to paint the latest
// picture and deliver any outstanding statistics notification.
func TestViewerFramePosts(t *testing.T) {
	v := &viewer{shown: -1, ready: -1}
	v.ensureSigs()
	v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 16)))
	tt := ui.NewTester(func() { ui.Image(v.bm) }, 16, 16)
	defer tt.Close()
	tt.Frame()
	var posted []func()
	post := func(fn func()) { posted = append(posted, fn) }
	red := color.RGBA{R: 210, A: 255}
	blue := color.RGBA{B: 210, A: 255}
	v.imgs[0], v.imgs[1] = solidRGBA(16, 16, red), solidRGBA(16, 16, blue)
	for i := range 1200 {
		v.ready = i % 2
		v.postFrame(post, i%120 == 0)
	}
	t.Logf("1200 frames queued %d main-thread callbacks", len(posted))
	if len(posted) != 1 {
		t.Fatalf("got %d callbacks, want one", len(posted))
	}
	posted[0]()
	tt.Frame()
	if tt.Image().RGBAAt(8, 8) != blue || v.statsRev.Peek() != 1 {
		t.Fatal("newest frame or stats notification lost")
	}
	posted = nil
	v.ready = 0
	v.postFrame(post, false)
	if len(posted) != 1 {
		t.Fatal("next picture was not scheduled")
	}
	posted[0]()
	tt.Frame()
	if tt.Image().RGBAAt(8, 8) != red || v.statsRev.Peek() != 1 {
		t.Fatal("picture after dispatch or stats count wrong")
	}
}

// TestAndroidDecoderStartup distinguishes an initially silent decoder from
// a working decoder that occasionally needs more data to produce a picture.
func TestAndroidDecoderStartup(t *testing.T) {
	start := time.Unix(100, 0)
	var watch androidDecoderWait
	for i := range 120 {
		if watch.timedOut(i >= 2, start.Add(time.Duration(i)*time.Second/30)) {
			t.Fatal("decoder fell back during startup")
		}
	}
	if watch.timedOut(false, start.Add(time.Hour)) {
		t.Error("one empty output after 118 successful pictures triggered software fallback")
	}
	for i := 1; i <= 4; i++ {
		if watch.timedOut(false, start.Add(time.Hour+time.Duration(i)*time.Second)) {
			t.Fatal("a new wait used the old decoder's start time")
		}
	}
	if !watch.timedOut(false, start.Add(time.Hour+5*time.Second)) {
		t.Error("a working decoder that later went silent lost its fallback")
	}
	watch = androidDecoderWait{}
	for i := range 4 {
		if watch.timedOut(false, start.Add(time.Duration(i)*time.Second)) {
			t.Fatal("fewer than five inputs triggered software fallback")
		}
	}
	if !watch.timedOut(false, start.Add(5*time.Second)) {
		t.Fatal("silent startup never triggered fallback")
	}
}

// TestViewerReconnectDrainsInput covers moves and deferred releases stored
// outside the main queue when a connection closes under load.
func TestViewerReconnectDrainsInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := &viewer{out: make(chan []byte, 1), moved: make(chan struct{}, 1)}
		v.queue(inputEvent{Kind: "scan", Code: 30, Down: true})
		v.queue(inputEvent{Kind: "scan", Code: 30})
		v.queue(inputEvent{Kind: "pointer", Action: "move", X: 0.5})
		v.drainOut()
		var wire bytes.Buffer
		done := make(chan struct{})
		go v.writer(&wire, done)
		synctest.Wait()
		v.queue(inputEvent{Kind: "text", Text: "new"})
		synctest.Wait()
		close(done)
		synctest.Wait()
		var kinds []string
		for wire.Len() > 0 {
			p, err := localapi.ReadPacket(&wire, nil)
			if err != nil {
				t.Fatal(err)
			}
			e := decodeQueuedInput(t, p)
			kinds = append(kinds, e.Kind)
		}
		if len(kinds) != 1 || kinds[0] != "text" {
			t.Errorf("new connection received %v, want only new text", kinds)
		}
	})
}

// TestViewerPacketReuseAfterBurst models the audio queue draining before
// a long stretch of small packets interleaved with occasional large pictures.
func TestViewerPacketReuseAfterBurst(t *testing.T) {
	pool := &packetPool{}
	for range soundWaiting {
		pool.put(make([]byte, 512))
	}
	var large, small bytes.Buffer
	for _, p := range []struct {
		buf  *bytes.Buffer
		size int
	}{{&large, 1 << 20}, {&small, 512}} {
		if err := localapi.WritePacket(p.buf, make([]byte, p.size)); err != nil {
			t.Fatal(err)
		}
	}
	var reader bytes.Reader
	grows := 0
	for range soundWaiting {
		for i := range 151 {
			packet := small.Bytes()
			if i == 0 {
				packet = large.Bytes()
			}
			reader.Reset(packet)
			buf := pool.get()
			p, err := localapi.ReadPacket(&reader, buf)
			if err != nil {
				t.Fatal(err)
			}
			if cap(p) > cap(buf) {
				grows++
			}
			pool.put(p)
		}
	}
	retained := 0
	for b := pool.get(); b != nil; b = pool.get() {
		retained += cap(b)
	}
	t.Logf("50 large packets, %d buffer growths, %d spare bytes", grows, retained)
	if grows != 1 || retained > localapi.MaxPacket {
		t.Errorf("a single large packet in flight grew %d buffers, retained %d bytes", grows, retained)
	}
	// Two outstanding packets can exceed the idle budget. They are allowed
	// to finish, then only the first returned spare should be retained.
	first, second := make([]byte, localapi.MaxPacket/2+1), make([]byte, localapi.MaxPacket/2+1)
	pool.put(first)
	pool.put(second)
	if cap(pool.get()) != cap(first) || pool.get() != nil {
		t.Error("idle packet buffers exceeded one maximum-size packet")
	}
}

// TestViewerRefreshKeepsReferences checks retry isolation between displays.
// A lost refresh request differs from a lost picture in the decoder chain.
func TestViewerRefreshKeepsReferences(t *testing.T) {
	v := &viewer{out: make(chan []byte, 1)}
	a, b := &displayStream{index: 2}, &displayStream{index: 4}
	video, pool := make(chan []byte, videoWaiting), &packetPool{}
	now := time.Unix(1000, 0)
	v.out <- []byte("input")
	v.setFit(2)
	v.setFit(1)
	v.askKeyStream(a)
	v.askKeyStream(b)
	if sent, ask := a.gate.pass([]byte{packetStreamFrame, 2, 0}, video, pool, now); !sent || ask {
		t.Fatal("blocked refresh discarded a valid delta")
	}
	if sent, ask := b.gate.pass([]byte{packetStreamFrame, 4, keyFrame}, video, pool, now); !sent || ask {
		t.Fatal("blocked refresh rejected a new key frame")
	}
	if string(<-v.out) != "input" || !a.gate.again(false, now) || b.gate.again(false, now) {
		t.Fatal("refresh retry did not follow each stream's key frame")
	}
	if !v.gate.again(false, now) {
		t.Error("full queue lost the single-display refresh on return to full size")
	}
	v.askKeyStream(a)
	if len(v.out) != 1 || !bytes.Contains(<-v.out, []byte(`"stream":2`)) || a.gate.again(false, now.Add(keyAgain)) {
		t.Fatal("a successful refresh must clear the pending request")
	}
}

// TestViewerMediaReconnect drives two isolated, framed, duplex connections
// through the real media reader, writer, decoder and presentation path.
func TestViewerMediaReconnect(t *testing.T) {
	lib := viewerTestCore(t)
	start, frames := viewerVP8Frames(t)
	header, _ := json.Marshal(start)
	synctest.Test(t, func(t *testing.T) {
		v := &viewer{shown: -1, ready: -1, out: make(chan []byte, 8), moved: make(chan struct{}, 1)}
		for round := range 2 {
			client, peer := net.Pipe()
			defer peer.Close()
			if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				v.pumpMedia(lib, client)
				close(done)
			}()
			read := func() []byte {
				t.Helper()
				p, err := localapi.ReadPacket(peer, nil)
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			send := func(p []byte) {
				t.Helper()
				if err := localapi.WritePacket(peer, p); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
			}
			if !bytes.Contains(read(), []byte(`"key-frame"`)) {
				t.Fatal("connection did not ask for a key frame")
			}
			// The writer has not started yet. These events belong to the new connection.
			v.queue(inputEvent{Kind: "scan", Code: 30, Down: true})
			v.queue(inputEvent{Kind: "scan", Code: 30})
			for _, want := range v.choicePackets() {
				if got := read(); !bytes.Equal(got, want) {
					t.Fatalf("initial choice %q, want %q", got, want)
				}
			}
			for _, down := range []bool{true, false} {
				if e := decodeQueuedInput(t, read()); e.Kind != "scan" || e.Code != 30 || e.Down != down {
					t.Fatalf("wrong input after open: %+v", e)
				}
			}
			send(append([]byte{packetVideoStart}, header...))
			frame := func(i int) []byte {
				p := make([]byte, 10)
				p[0] = packetFrame
				if i == 0 {
					p[1] = keyFrame
				}
				return append(p, frames[i]...)
			}
			send(frame(1))
			if v.ready >= 0 {
				t.Fatal("new decoder accepted a delta without its key")
			}
			for i := range frames {
				send(frame(i))
				v.present()
				if v.shown < 0 || absInt(int(v.nv12s[v.shown][0])-(40+45*i)) > 3 {
					t.Fatalf("round %d frame %d had wrong luma", round, i)
				}
			}
			failureAt := time.Now()
			send(frame(1)[:10]) // missing coded payload invalidates the reference chain
			if !bytes.Contains(read(), []byte(`"key-frame"`)) {
				t.Fatal("no refresh request after a decode error")
			}
			if waited := time.Since(failureAt); waited != 0 {
				t.Errorf("round %d waited %v for the first refresh request", round, waited)
			}
			send(frame(2))
			if v.ready >= 0 {
				t.Fatal("delta reached the screen after a missing reference")
			}
			send(frame(0))
			v.present()
			if v.shown < 0 || absInt(int(v.nv12s[v.shown][0])-40) > 3 {
				t.Fatal("key frame did not recover the picture")
			}
			// Disconnect with the local writer blocked in a packet write.
			v.queue(inputEvent{Kind: "text", Text: "old"})
			synctest.Wait()
			peer.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("connection workers survived the disconnected pipe")
			}
		}
	})
}
