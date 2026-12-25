package gui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"image"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/remotedesk"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestDetachedWindowActivatesClipboardImmediately verifies that adding or
// showing a viewer in a detached window immediately updates App.lastWin and
// marks the tab in front for clipboard sharing without waiting for an OS
// focus callback (regression: detached windows never sent clipboard-use
// front=true until defocused and refocused).
func TestDetachedWindowActivatesClipboardImmediately(t *testing.T) {
	a := &App{viewers: map[string]*viewer{}}
	a.home = &homeTab{app: a}
	a.main = &viewerWindow{app: a, main: true}
	a.main.homeGroupLocked()
	a.lastWin = a.main

	v := &viewer{app: a, device: "111222333", out: make(chan []byte, 4)}
	a.viewers[v.device] = v

	detached := &viewerWindow{app: a}
	detached.addAt(v, nil, zoneMiddle)

	if a.lastWin != detached {
		t.Fatalf("lastWin = %p, want detached %p", a.lastWin, detached)
	}
	if !v.clip.front {
		t.Fatal("detached viewer was not marked in front on addAt")
	}
	select {
	case p := <-v.out:
		if got := string(p[1:]); got != `{"front":true,"share":true,"type":"clipboard-use"}` {
			t.Fatalf("clipboard-use = %s, want front=true", got)
		}
	default:
		t.Fatal("addAt did not send clipboard-use front=true")
	}

	// Switch back to main, then bring detached forward via show().
	a.lastWin = a.main
	a.syncFront()
	<-v.out // front=false
	if v.clip.front {
		t.Fatal("viewer stayed in front after switching to main")
	}

	detached.show(v)
	if a.lastWin != detached || !v.clip.front {
		t.Fatalf("show did not restore detached front state: lastWin=%v front=%v", a.lastWin == detached, v.clip.front)
	}
	select {
	case p := <-v.out:
		if got := string(p[1:]); got != `{"front":true,"share":true,"type":"clipboard-use"}` {
			t.Fatalf("clipboard-use after show = %s, want front=true", got)
		}
	default:
		t.Fatal("show did not send clipboard-use front=true")
	}
}

// TestSplitPaneClickSwitchesClipboardFront verifies that clicking inside an
// inactive split pane immediately switches split focus and clipboard-front
// ownership to the clicked pane (regression: clicking a sibling pane without
// keyboard focus change left clipboard sync stuck on the previously active pane).
func TestSplitPaneClickSwitchesClipboardFront(t *testing.T) {
	pic := image.NewRGBA(image.Rect(0, 0, 320, 180))
	a := &App{viewers: map[string]*viewer{}, services: map[string]*serviceTab{}, busy: map[string]bool{}}
	a.connected = true
	a.status = &localapi.Status{DeviceID: "482916735"}
	a.home = &homeTab{app: a}
	vw := &viewerWindow{app: a, main: true}
	a.main, a.lastWin = vw, vw
	vw.homeGroupLocked()

	mk := func(id, title string) *viewer {
		v := &viewer{
			app: a, device: id, title: title, preset: 1, fpsCap: "30 fps",
			start: videoStart{Codec: "vp9-sw", Width: 320, Height: 180}, bm: ui.NewBitmap(pic), pumping: true,
			phase: localapi.SessionInfo{ID: 1, DeviceID: id, State: "connected"},
			out:   make(chan []byte, 8),
		}
		a.viewers[id] = v
		vw.tabs = append(vw.tabs, v)
		vw.placeLocked(v, nil, zoneMiddle)
		v.setTabWindow(vw)
		return v
	}
	alpha := mk("213559601", "Alpha")
	beta := mk("657365333", "Beta")
	vw.placeLocked(beta, alpha, zoneRight)
	a.syncFront()
	if !beta.clip.front || alpha.clip.front {
		t.Fatalf("initial front: alpha=%v beta=%v, want beta only", alpha.clip.front, beta.clip.front)
	}
	// Drain initial packets.
	for len(beta.out) > 0 {
		<-beta.out
	}

	tt := ui.NewTester(vw.view, 1400, 800)
	tt.Frame()
	tt.Frame()

	// Click inside Alpha's header/pane on the left half.
	r, ok := tt.Find("Alpha")
	if !ok {
		t.Fatalf("Alpha pane header not found in %v", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()

	if vw.cur.split.focus != tab(alpha) {
		t.Fatalf("split focus = %v, want Alpha", vw.cur.split.focus)
	}
	if !alpha.clip.front || beta.clip.front {
		t.Fatalf("after clicking Alpha: alpha.front=%v beta.front=%v, want true/false", alpha.clip.front, beta.clip.front)
	}
	var gotAlpha, gotBeta map[string]any
	select {
	case p := <-alpha.out:
		_ = json.Unmarshal(p[1:], &gotAlpha)
	default:
		t.Fatal("Alpha did not receive clipboard-use front=true")
	}
	select {
	case p := <-beta.out:
		_ = json.Unmarshal(p[1:], &gotBeta)
	default:
		t.Fatal("Beta did not receive clipboard-use front=false")
	}
	if gotAlpha["front"] != true || gotBeta["front"] != false {
		t.Fatalf("packets: alpha=%v beta=%v", gotAlpha, gotBeta)
	}
}

type fakeRemoteDesk struct {
	mu   sync.Mutex
	sent []string
	ch   chan string
}

func (f *fakeRemoteDesk) pointer(int, int, uint8) error                 { return nil }
func (f *fakeRemoteDesk) scroll(int, int, float64, float64, bool) error { return nil }
func (f *fakeRemoteDesk) key(remoteKey, bool) error                     { return nil }
func (f *fakeRemoteDesk) text(string) error                             { return nil }
func (f *fakeRemoteDesk) setDisplay(remotedesk.DisplayConfig) error     { return nil }
func (f *fakeRemoteDesk) setQuality(remotedesk.Quality) error           { return nil }
func (f *fakeRemoteDesk) selectDisplay(int) error                       { return nil }
func (f *fakeRemoteDesk) displays() []remotedesk.DisplayInfo            { return nil }
func (f *fakeRemoteDesk) stats() remotedesk.Stats                       { return remotedesk.Stats{} }
func (f *fakeRemoteDesk) close()                                        {}
func (f *fakeRemoteDesk) clipboard(text string) error {
	f.mu.Lock()
	f.sent = append(f.sent, text)
	f.mu.Unlock()
	if f.ch != nil {
		f.ch <- text
	}
	return nil
}

// TestScreenClientSetFrontResyncsChangedClipboard verifies that RDP/VNC tabs
// re-read and push changed local clipboard text whenever their window regains
// focus even if front was already true (regression: setFront returned early
// when sc.front == on, so text copied in another app never reached RDP/VNC).
func TestScreenClientSetFrontResyncsChangedClipboard(t *testing.T) {
	prevRead := clipboardRead
	t.Cleanup(func() { clipboardRead = prevRead })

	var local atomic.Value
	local.Store("first clip")
	reads := make(chan struct{}, 4)
	clipboardRead = func() string {
		reads <- struct{}{}
		return local.Load().(string)
	}

	desk := &fakeRemoteDesk{ch: make(chan string, 4)}
	sc := &screenClient{desk: desk}

	sc.setFront(true)
	select {
	case got := <-desk.ch:
		if got != "first clip" {
			t.Fatalf("first sync = %q, want %q", got, "first clip")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial clipboard sync")
	}
	<-reads

	// Refocus while sc.front is already true with new local text.
	local.Store("second clip")
	sc.setFront(true)
	select {
	case got := <-desk.ch:
		if got != "second clip" {
			t.Fatalf("refocus sync = %q, want %q", got, "second clip")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for refocus clipboard sync while already front")
	}
	<-reads

	// Refocus again with unchanged text: must read and skip duplicate push.
	sc.setFront(true)
	select {
	case <-reads:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unchanged refocus clipboard read")
	}
	select {
	case dup := <-desk.ch:
		t.Fatalf("unexpected duplicate clipboard push: %q", dup)
	case <-time.After(80 * time.Millisecond):
	}
}

// TestClipboardHistoryCopySkipsMarkMineAndSendClipUseDeliversWhenBusy verifies:
//  1. Copying a text entry from the desktop or mobile clipboard history panel
//     writes via clipboardWrite without marking it as a Kyokai secret via
//     clipboard.mine, so it can be pasted into another controlled host.
//  2. sendClipUse still delivers the latest clipboard-use packet when v.out is
//     momentarily full instead of silently dropping it.
func TestClipboardHistoryCopySkipsMarkMineAndSendClipUseDeliversWhenBusy(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	prevWrite := clipboardWrite
	t.Cleanup(func() { clipboardWrite = prevWrite })

	written := make(chan string, 4)
	clipboardWrite = func(text string) { written <- text }

	dir, err := os.MkdirTemp("", "kyclip")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sockPath := filepath.Join(dir, "e.sock")
	ln, err := localapi.ListenWith(localapi.ListenOptions{Path: sockPath})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mineMu sync.Mutex
	var mineCalls []string
	go localapi.ServeWith(ctx, ln, mineEngine{mu: &mineMu, order: &mineCalls}, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})

	// 1. Desktop clipPanel Copy button.
	a := demoApp(t)
	a.socket = sockPath
	v := a.newViewer("657365333", localapi.About{Name: "Studio Mac"}, desktopWant, false, 0)
	v.mu.Lock()
	v.clip.may = true
	v.clip.history = []clipEntry{{host: true, at: time.Now(), text: "shared snippet"}}
	v.mu.Unlock()

	tt := ui.NewTester(v.clipPanel, 340, 600)
	tt.Frame()
	if err := tt.Click(L.ActionCopy()); err != nil {
		t.Fatalf("desktop clipPanel copy click: %v", err)
	}
	select {
	case got := <-written:
		if got != "shared snippet" {
			t.Fatalf("desktop history copy wrote %q, want %q", got, "shared snippet")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("desktop history copy did not call clipboardWrite")
	}

	// 2. Mobile clipboard history sheet Copy button.
	a.initMobile()
	a.mobile.clipSheetOpen = true
	a.mobile.bump()
	mtt := ui.NewTester(a.MobileView, 390, 844)
	mtt.Frame()
	mtt.Advance(500 * time.Millisecond)
	mtt.Frame()
	if err := mtt.Click(L.MobileCopy()); err != nil {
		t.Fatalf("mobile clipboard history copy click: %v", err)
	}
	select {
	case got := <-written:
		if got != "shared snippet" {
			t.Fatalf("mobile history copy wrote %q, want %q", got, "shared snippet")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mobile history copy did not call clipboardWrite")
	}
	mineMu.Lock()
	gotMine := len(mineCalls)
	mineMu.Unlock()
	if gotMine != 0 {
		t.Fatalf("clipboard history Copy unexpectedly called clipboard.mine: %v", mineCalls)
	}

	// 3. sendClipUse delivers the latest state even if v.out is momentarily full.
	busy := &viewer{app: a, device: "999888777", out: make(chan []byte, 1)}
	busy.out <- []byte("dummy-pointer-packet")
	busy.setFront(true)
	// Drain the blocking packet so the fallback goroutine can deliver.
	<-busy.out
	select {
	case p := <-busy.out:
		if got := string(p[1:]); got != `{"front":true,"share":true,"type":"clipboard-use"}` {
			t.Fatalf("delayed clipboard-use = %s, want front=true", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sendClipUse dropped clipboard-use when v.out was momentarily full")
	}
}

// TestClipboardBubbleAndPendingRemoteAndSecretGuard verifies:
//  1. clipPreviewText collapses whitespace and truncates cleanly at 48 runes.
//  2. remoteClipboard received while behind is held in pendingRemote and
//     applied with a Remote->Local bubble once setFront(true) runs.
//  3. Local->Remote sync sets the Local->Remote bubble and skips secrets
//     recorded via recordMineClip.
func TestClipboardBubbleAndPendingRemoteAndSecretGuard(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	if got := clipPreviewText("  hello\r\n\tworld  "); got != "hello world" {
		t.Fatalf("clipPreviewText = %q, want %q", got, "hello world")
	}
	long := strings.Repeat("镜", 60)
	if got := clipPreviewText(long); len([]rune(got)) != 49 || !strings.HasSuffix(got, "…") {
		t.Fatalf("clipPreviewText(long) = %q (runes=%d)", got, len([]rune(got)))
	}

	prevRead, prevWrite := clipboardRead, clipboardWrite
	t.Cleanup(func() { clipboardRead, clipboardWrite = prevRead, prevWrite })

	var local atomic.Value
	local.Store("")
	clipboardRead = func() string { return local.Load().(string) }
	written := make(chan string, 4)
	clipboardWrite = func(s string) {
		local.Store(s)
		written <- s
	}

	desk := &fakeRemoteDesk{ch: make(chan string, 4)}
	sc := &screenClient{desk: desk}

	// Remote clipboard arrives while tab is behind: must NOT overwrite sc.clip
	// or call clipboardWrite yet, and must apply when setFront(true) runs.
	sc.remoteClipboard("from remote mac")
	select {
	case w := <-written:
		t.Fatalf("unexpected write while behind: %q", w)
	default:
	}

	sc.setFront(true)
	select {
	case w := <-written:
		if w != "from remote mac" {
			t.Fatalf("applied pending remote = %q, want %q", w, "from remote mac")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending remote clipboard was not applied on setFront(true)")
	}
	if msg := sc.clipNote.text(); !strings.Contains(msg, "Remote → Local") || !strings.Contains(msg, "from remote mac") {
		t.Fatalf("remote->local bubble = %q", msg)
	}

	// Secrets marked mine must never be pushed to remote RDP/VNC.
	secret := "kyokai-secret-password-987654"
	recordMineClip(sha256.Sum256([]byte(secret)))
	local.Store(secret)
	sc.syncLocalClipboard()
	select {
	case leaked := <-desk.ch:
		t.Fatalf("secret leaked to remote desktop: %q", leaked)
	case <-time.After(50 * time.Millisecond):
	}

	// Normal local text pushes to remote and shows Local->Remote bubble.
	local.Store("copied on windows")
	sc.syncLocalClipboard()
	select {
	case sent := <-desk.ch:
		if sent != "copied on windows" {
			t.Fatalf("sent = %q, want %q", sent, "copied on windows")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("local clipboard was not sent to remote desktop")
	}
	if msg := sc.clipNote.text(); !strings.Contains(msg, "Local → Remote") || !strings.Contains(msg, "copied on windows") {
		t.Fatalf("local->remote bubble = %q", msg)
	}
}

// TestTypeClipboardBackpressureStopAndNoReplay verifies M2 controller contracts:
//  1. Every piece is delivered with back-pressure even when v.out has tiny capacity.
//  2. Clicking Stop or disconnecting ends typing immediately.
//  3. Draining v.out on reconnect guarantees nothing from a prior paste replays.
func TestTypeClipboardBackpressureStopAndNoReplay(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	a := demoApp(t)
	v := a.newViewer("657365333", localapi.About{Name: "Studio Mac"}, desktopWant, false, 0)
	v.ensureSigs()
	// Tiny queue (2 slots) to force back-pressure across 10 pieces.
	v.out = make(chan []byte, 2)
	want := strings.Repeat("abcdefghij", 10) // 100 bytes -> 10 pieces of 10 bytes
	writer, reader := net.Pipe()
	defer reader.Close()
	defer writer.Close()
	if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	stopWriter, joined := make(chan struct{}), make(chan struct{})
	go func() { defer close(joined); v.writer(writer, stopWriter) }()

	done := make(chan struct{})
	go func() {
		defer close(done)
		v.typeText(v.typer.start(), want, 10)
	}()

	var got strings.Builder
	for range 10 {
		pkt, err := localapi.ReadPacket(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		var ev struct {
			Event struct {
				Text string `json:"text"`
			} `json:"event"`
		}
		if err := json.Unmarshal(pkt[1:], &ev); err != nil {
			t.Fatalf("unmarshal text packet: %v", err)
		}
		got.WriteString(ev.Event.Text)
	}
	<-done
	close(stopWriter)
	<-joined
	if got.String() != want {
		t.Fatalf("got %d bytes, want %d bytes (dropped pieces under full queue)", got.Len(), len(want))
	}

	// Stop button cancels a blocked paste immediately.
	v.out = make(chan []byte, 1)
	v.out <- []byte("block")
	doneStop := make(chan struct{})
	go func() {
		defer close(doneStop)
		v.typeText(v.typer.start(), strings.Repeat("x", 100), 10)
	}()
	// Wait until typer becomes active.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if active, _ := v.typer.state(); active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("typer did not enter active state")
		}
		time.Sleep(time.Millisecond)
	}
	tt := ui.NewTester(func() { v.typer.view("viewer-typing", v.statsRev, v.stopTyping) }, 600, 200)
	tt.Frame()
	if err := tt.Click(L.ViewerTypingStop()); err != nil {
		t.Fatalf("click Stop: %v", err)
	}
	select {
	case <-doneStop:
	case <-time.After(2 * time.Second):
		t.Fatal("typeText did not stop after clicking Stop")
	}
	if active, _ := v.typer.state(); active {
		t.Fatal("typer remained active after Stop")
	}

	// Reconnect drain clears queued packets so nothing replays after reconnect.
	v.drainOut()
	if len(v.out) != 0 {
		t.Fatalf("drainOut left %d stale packets", len(v.out))
	}
}
