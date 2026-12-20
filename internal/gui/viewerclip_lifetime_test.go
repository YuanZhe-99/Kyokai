package gui

import (
	"bytes"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// fakeClipIO replaces both system calls for the lifetime of a headless test.
func fakeClipIO(t *testing.T, read func() string, write func(string)) {
	t.Helper()
	prevRead, prevWrite := clipboardRead, clipboardWrite
	clipboardRead, clipboardWrite = read, write
	t.Cleanup(func() { clipboardRead, clipboardWrite = prevRead, prevWrite })
}

// clipSession gives the status loop a connected pane without starting a pump.
func clipSession() *viewer {
	v := clipTestViewer()
	v.device = "synthetic"
	v.control = true
	v.phase.Role, v.phase.DeviceID = "controller", v.device
	v.phase.Granted = []string{localapi.PermControlInput, localapi.PermClipboard}
	v.out = make(chan []byte, 8)
	v.app.viewers = map[string]*viewer{v.tabKey(): v}
	v.app.connected = true
	v.app.status = &localapi.Status{Sessions: []localapi.SessionInfo{v.phase}}
	return v
}

// resumeClipSession changes the transport phase twice on the same media stream.
func resumeClipSession(v *viewer) {
	for _, state := range []string{"reconnecting", "connected"} {
		v.app.status.Sessions[0].State = state
		v.app.syncViewers()
	}
}

// TestClipboardTypingLateRead holds the OS read across cancellation or a new job.
func TestClipboardTypingLateRead(t *testing.T) {
	for _, when := range []string{"stop", "replace", "resume", "pane", "new paste"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				v := clipSession()
				started, release := make(chan struct{}), make(chan struct{})
				reads := 0
				fakeClipIO(t, func() string {
					reads++
					if reads == 1 {
						close(started)
						<-release
						return "old"
					}
					return "new"
				}, func(string) { t.Error("typing wrote the clipboard") })
				v.typeClipboard()
				<-started
				synctest.Wait()
				if active, pct := v.typer.state(); !active || pct != 0 {
					t.Error("Stop unavailable during read")
				}
				switch when {
				case "stop":
					v.stopTyping()
				case "replace":
					v.stopTyping()
					v.sid.Store(2)
					v.drainOut()
				case "resume":
					resumeClipSession(v)
				case "pane":
					v.setFront(false)
					v.setFront(true)
					<-v.out
					<-v.out
				case "new paste":
					v.typeClipboard()
					synctest.Wait()
					if len(v.out) != 1 || decodeQueuedInput(t, <-v.out).Text != "new" {
						t.Fatal("new paste did not reach the original live connection")
					}
				}
				close(release)
				synctest.Wait()
				if len(v.out) != 0 {
					t.Errorf("%d obsolete input packets arrived after cancellation", len(v.out))
				}
			})
		})
	}
}

// TestClipboardTypingOrder sends a manual paste with sharing disabled. The
// multi-byte pieces stay between key events and a cancelled blocked send never
// wins newly available space on the same pane.
func TestClipboardTypingOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipSession()
		v.clip.off, v.clip.may = true, false
		v.phase.Granted = []string{localapi.PermControlInput}
		text := strings.Repeat("镜ab", 140)
		fakeClipIO(t, func() string { return text }, func(string) { t.Error("unexpected write") })
		v.queue(inputEvent{Kind: "scan", Code: 30, Down: true})
		v.typeClipboard()
		synctest.Wait()
		v.queue(inputEvent{Kind: "scan", Code: 30})
		if len(v.out) != 5 {
			t.Fatalf("got %d packets, want a press, three pieces and a release", len(v.out))
		}
		down := decodeQueuedInput(t, <-v.out)
		var got strings.Builder
		for range 3 {
			part := decodeQueuedInput(t, <-v.out)
			if part.Kind != "text" || len(part.Text) > typeClipPiece {
				t.Fatal("bad input piece")
			}
			got.WriteString(part.Text)
		}
		up := decodeQueuedInput(t, <-v.out)
		if !down.Down || down.Code != 30 || up.Down || up.Code != 30 || got.String() != text {
			t.Fatal("paste broke key order or a UTF-8 boundary")
		}
		v.out = make(chan []byte, 1)
		for range 64 {
			v.out <- []byte("full")
			v.typeClipboard()
			synctest.Wait()
			v.stopTyping()
			<-v.out
			synctest.Wait()
			if len(v.out) != 0 {
				t.Fatal("a cancelled piece was queued after Stop")
			}
		}
	})
}

// TestClipboardTypingDeferredRelease exercises the media writer when a paste
// arrives after a key release that could not fit in the input queue.
func TestClipboardTypingDeferredRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipSession()
		v.out = make(chan []byte, 1)
		fakeClipIO(t, func() string { return "paste" }, func(string) { t.Error("unexpected clipboard write") })
		press := inputEvent{Kind: "scan", Code: 30, Down: true}
		release := inputEvent{Kind: "scan", Code: 30}
		v.queue(press)
		v.queue(release)
		v.typeClipboard()
		synctest.Wait()
		var wire bytes.Buffer
		done := make(chan struct{})
		go v.writer(&wire, done)
		synctest.Wait()
		close(done)
		synctest.Wait()
		for i, want := range []inputEvent{press, release, {Kind: "text", Text: "paste"}} {
			packet, err := localapi.ReadPacket(&wire, nil)
			if err != nil || !bytes.Equal(packet, controlPacket(want)) {
				t.Fatalf("unexpected input at %d", i)
			}
		}
		if wire.Len() != 0 {
			t.Error("unexpected duplicate input")
		}
	})
}

// TestClipboardHistorySameConnection retires an already scheduled callback and
// the waiting packets on a transport resume without replacing the media socket.
func TestClipboardHistorySameConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipSession()
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		v.conn = client
		old := clipWork{sid: v.session(), generation: v.clip.generation, conn: v.conn}
		v.clip.working = true // the decoder still owns the previous packet
		v.clipPacketIn([]byte(`{"from":"controller","at":1,"text":"old"}`))
		resumeClipSession(v)
		if v.conn != client || v.session() != old.sid {
			t.Fatal("transport resume unexpectedly replaced the local connection")
		}
		if old.permitted(v, localapi.PermClipboard) {
			t.Error("a delayed callback could publish after a same-ID resume")
		}
		v.clipPacketIn([]byte(`{"from":"controller","at":2,"text":"current"}`))
		v.nextClip()
		synctest.Wait()
		if len(v.clip.history) != 1 || v.clip.history[0].text != "current" {
			t.Errorf("history contained %d entries, want only the current one", len(v.clip.history))
		}
	})
}

// TestClipboardHistoryGrantAndClear rejects work from a previous grant or a
// cleared panel, even after the same mobile pane is visible and allowed again.
func TestClipboardHistoryGrantAndClear(t *testing.T) {
	for _, event := range []string{"grant", "clear"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				v := clipSession()
				a := v.app
				a.mobile = &mobileState{inFront: true, activeSession: v.tabKey()}
				v.clip.working = true
				v.clipPacketIn([]byte(`{"from":"controller","at":1,"text":"old"}`))
				if event == "grant" {
					grants := a.status.Sessions[0].Granted
					a.status.Sessions[0].Granted = []string{localapi.PermControlInput, localapi.PermFiles}
					a.syncViewers()
					a.status.Sessions[0].Granted = grants
					a.syncViewers()
				} else {
					v.clearClipHistory()
				}
				v.clipPacketIn([]byte(`{"from":"controller","at":2,"text":"new"}`))
				v.nextClip()
				synctest.Wait()
				if len(v.clip.history) != 1 || v.clip.history[0].text != "new" {
					t.Fatalf("%d clipboard entries survived, want only the fresh one", len(v.clip.history))
				}
			})
		})
	}
}

// TestClipboardSlowScreenPoll lets the actual 450 ms timer read slowly while
// a newer remote copy arrives, the tab changes, or the connection closes.
func TestClipboardSlowScreenPoll(t *testing.T) {
	for _, when := range []string{"remote", "round trip", "refocus", "close"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				desk := &fakeRemoteDesk{}
				sc := &screenClient{desk: desk, stopClip: make(chan struct{})}
				release := make(chan struct{})
				reads, active, peak := 0, 0, 0
				var writes []string
				fakeClipIO(t, func() string {
					reads++
					active++
					peak = max(peak, active)
					defer func() { active-- }()
					switch reads {
					case 1:
						return ""
					case 2:
						<-release
						return "obsolete"
					}
					return "current"
				}, func(text string) { writes = append(writes, text) })
				sc.setFront(true)
				synctest.Wait()
				time.Sleep(450 * time.Millisecond)
				synctest.Wait()
				if reads != 2 {
					t.Fatalf("expected foreground read and one slow poll, got %d", reads)
				}
				switch when {
				case "remote":
					sc.remoteClipboard("current")
				case "round trip":
					sc.setFront(false)
					time.Sleep(900 * time.Millisecond)
					sc.setFront(true)
					synctest.Wait()
				case "refocus":
					for range 32 {
						sc.setFront(true)
					}
					synctest.Wait()
				case "close":
					sc.close()
				}
				close(release)
				synctest.Wait()
				if when != "close" {
					sc.close()
				}
				synctest.Wait()
				if peak != 1 || slices.Contains(desk.sent, "obsolete") {
					t.Errorf("concurrent reads %d, obsolete pushes %t", peak, slices.Contains(desk.sent, "obsolete"))
				}
				if when == "remote" && (!slices.Equal(writes, []string{"current"}) || len(desk.sent) != 0) {
					t.Error("the remote copy was lost or echoed")
				}
				if (when == "round trip" || when == "refocus") && (reads != 3 || !slices.Equal(desk.sent, []string{"current"})) {
					t.Error("refocus lost the current local copy")
				}
			})
		})
	}
}

// TestClipboardScreenWriteBurst holds the OS writer and checks that the
// protocol reader keeps returning and only the latest waiting item is applied.
func TestClipboardScreenWriteBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := &screenClient{desk: &fakeRemoteDesk{}, front: true}
		defer sc.close()
		release := make(chan struct{})
		var writes []string
		fakeClipIO(t, func() string { return "last\r\nline" }, func(text string) {
			writes = append(writes, text)
			if len(writes) == 1 {
				<-release
			}
		})
		sc.remoteClipboard("first")
		synctest.Wait()
		for range 128 {
			sc.remoteClipboard("intermediate")
		}
		sc.remoteClipboard("last\nline")
		close(release)
		synctest.Wait()
		sc.syncLocalClipboard()
		if !slices.Equal(writes, []string{"first", "last\nline"}) || len(sc.desk.(*fakeRemoteDesk).sent) != 0 {
			t.Error("stalled writer replayed copies or echoed normalized text")
		}
	})
}

// clipTypingDesk records screen-client typing without sending real input.
type clipTypingDesk struct {
	fakeRemoteDesk
	typed []string
}

// text records a piece sent by an explicit paste.
func (d *clipTypingDesk) text(piece string) error { d.typed = append(d.typed, piece); return nil }

// TestClipboardScreenTypingLifetime exercises a service tab with a late OS read.
func TestClipboardScreenTypingLifetime(t *testing.T) {
	for _, when := range []string{"stop", "replace", "background", "close", "live"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				desk := &clipTypingDesk{}
				s := &serviceTab{}
				sc := &screenClient{s: s, desk: desk, front: true}
				s.client = sc
				block := make(chan struct{})
				text := strings.Repeat("界", 48)
				fakeClipIO(t, func() string { <-block; return text }, func(string) { t.Error("unexpected write") })
				sc.typeClipboard(s)
				synctest.Wait()
				switch when {
				case "stop":
					sc.stopTyping()
				case "replace":
					s.client = &screenClient{desk: &clipTypingDesk{}}
				case "close":
					sc.close()
				case "background":
					sc.setFront(false)
				}
				close(block)
				synctest.Wait()
				if when == "live" {
					if len(desk.typed) != 3 || strings.Join(desk.typed, "") != text {
						t.Error("service paste was lost or reordered")
					}
				} else if len(desk.typed) != 0 {
					t.Error("stale service paste reached a desk")
				}
			})
		})
	}
}

// clipImageHost exposes only synthetic image clipboard operations.
type clipImageHost struct {
	androidhost.Host
	image func(string) androidhost.ClipImage
	mark  string
}

// ClipboardImage supplies the controlled result for one image read.
func (h clipImageHost) ClipboardImage(unless string) androidhost.ClipImage { return h.image(unless) }

// SetClipboardImage returns the synthetic ownership mark, or empty on failure.
func (h clipImageHost) SetClipboardImage([]byte) string { return h.mark }

// TestClipboardMobileReadGate checks that only an active and authorized pane
// consults the phone and that an unsuccessful submission can be retried.
func TestClipboardMobileReadGate(t *testing.T) {
	for _, state := range []string{"background", "no pane", "files only", "disabled", "unchanged image", "failed text", "failed image"} {
		t.Run(state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				v := clipSession()
				a := v.app
				ms := &mobileState{inFront: true, activeSession: v.tabKey()}
				a.mobile = ms
				images, texts := 0, 0
				ms.host = clipImageHost{image: func(unless string) androidhost.ClipImage {
					images++
					if state == "unchanged image" {
						return androidhost.ClipImage{Mark: unless}
					}
					if state == "failed image" {
						return androidhost.ClipImage{Mark: "fresh", PNG: []byte{1, 2, 3}}
					}
					return androidhost.ClipImage{}
				}}
				fakeClipIO(t, func() string { texts++; return "synthetic" }, func(string) { t.Error("unexpected system write") })
				switch state {
				case "background":
					ms.inFront = false
				case "no pane":
					ms.activeSession = ""
				case "files only":
					v.phase.Granted = []string{localapi.PermFiles}
				case "disabled":
					v.clip.off = true
				case "unchanged image":
					ms.lastClipMark = "same"
				}
				attempts := 0
				a.queueMobileClipboard(a.engineGen, func(localapi.Request) error { attempts++; return errors.New("unavailable") })
				synctest.Wait()
				switch {
				case strings.HasPrefix(state, "failed"):
					if images != 1 || attempts != 1 || ms.lastClipText != "" || ms.lastClipMark != "" {
						t.Error("failed send advanced the marker or skipped a valid read")
					}
				case state == "unchanged image":
					if images != 1 || texts != 0 {
						t.Error("unchanged image fell through to stale text")
					}
				default:
					if images != 0 || texts != 0 {
						t.Errorf("unauthorized clipboard reads: image=%d text=%d", images, texts)
					}
				}
			})
		})
	}
}

// TestClipboardMobileMarkers covers text and image retries, duplicate focus
// notifications, switching formats and a remote copy between two local reads.
func TestClipboardMobileMarkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipSession()
		a := v.app
		ms := &mobileState{inFront: true, activeSession: v.tabKey()}
		a.mobile = ms
		var image bool
		ms.host = clipImageHost{image: func(unless string) androidhost.ClipImage {
			if !image {
				return androidhost.ClipImage{}
			}
			ci := androidhost.ClipImage{Mark: "image"}
			if unless != ci.Mark {
				ci.PNG = []byte{1, 2, 3}
			}
			return ci
		}, mark: "remote"}
		text := "local"
		fakeClipIO(t, func() string { return text }, func(string) {})
		var sent []string
		poll := func(fail bool) {
			a.queueMobileClipboard(a.engineGen, func(req localapi.Request) error {
				if req.Type != localapi.RequestAndroidClipboard {
					t.Error("unexpected request")
				}
				if req.ClipboardText != nil {
					sent = append(sent, "text")
				} else if req.ClipboardPNG == "AQID" {
					sent = append(sent, "png")
				} else {
					t.Error("invalid content")
				}
				if fail {
					return errors.New("offline")
				}
				return nil
			})
			synctest.Wait()
		}
		poll(true)
		poll(false)
		poll(false)
		image = true
		poll(true)
		poll(false)
		poll(false)
		image = false
		poll(false)
		if !slices.Equal(sent, []string{"text", "text", "png", "png", "text"}) {
			t.Errorf("format sequence %v", sent)
		}
		a.mobileSetHostPNG([]byte{1})
		if ms.lastClipText != "" || ms.lastClipMark != "remote" {
			t.Error("host image left stale text")
		}
		a.mobileHandleHostClipboard(clipPacket{Text: "remote"})
		if ms.lastClipText != "remote" || ms.lastClipMark != "" {
			t.Error("host text left stale image marker")
		}
	})
}

// TestClipboardMobileWriteWins blocks a host write before it changes the fake
// clipboard. Foreground polling cannot offer the previous local value meanwhile.
func TestClipboardMobileWriteWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipSession()
		a := v.app
		a.mobile = &mobileState{inFront: true, activeSession: v.tabKey()}
		local := "old"
		release := make(chan struct{})
		fakeClipIO(t, func() string { return local }, func(text string) { <-release; local = text })
		go a.mobileHandleHostClipboard(clipPacket{Text: "host"})
		synctest.Wait()
		pushes := 0
		send := func(localapi.Request) error { pushes++; return nil }
		a.queueMobileClipboard(a.engineGen, send)
		synctest.Wait()
		close(release)
		synctest.Wait()
		a.queueMobileClipboard(a.engineGen, send)
		synctest.Wait()
		if pushes != 0 {
			t.Errorf("host write allowed %d obsolete local copies or echoes", pushes)
		}
	})
}

// TestClipboardMobileReadCoalesces checks that one fresh read follows a burst
// of foreground callbacks after the engine changes during an earlier read.
func TestClipboardMobileReadCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipSession()
		a := v.app
		a.mobile = &mobileState{inFront: true, activeSession: v.tabKey()}
		release := make(chan struct{})
		reads, sent := 0, 0
		fakeClipIO(t, func() string {
			reads++
			if reads == 1 {
				<-release
			}
			return "current"
		}, func(string) { t.Error("unexpected write") })
		a.queueMobileClipboard(a.engineGen, func(localapi.Request) error { t.Error("submitted to old engine"); return nil })
		synctest.Wait()
		a.engineGen++
		for range 32 {
			a.queueMobileClipboard(a.engineGen, func(localapi.Request) error { sent++; return nil })
		}
		synctest.Wait()
		close(release)
		synctest.Wait()
		if reads != 2 || sent != 1 {
			t.Errorf("%d reads, %d submissions", reads, sent)
		}
	})
}

// TestClipboardMobileCancelledRead holds either the read or acknowledgement
// across invalidation, then checks that the next foreground copy still works.
func TestClipboardMobileCancelledRead(t *testing.T) {
	for _, when := range []string{"background", "resume", "pane", "engine", "remote", "late reply"} {
		t.Run(when, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				v := clipSession()
				a := v.app
				ms := &mobileState{inFront: true, activeSession: v.tabKey()}
				a.mobile = ms
				release := make(chan struct{})
				var sent []string
				reads := 0
				fakeClipIO(t, func() string {
					reads++
					if reads == 1 {
						if when != "late reply" {
							<-release
						}
						return "old"
					}
					return "new"
				}, func(string) {})
				a.queueMobileClipboard(a.engineGen, func(req localapi.Request) error {
					sent = append(sent, "old")
					if when == "late reply" {
						<-release
					}
					return nil
				})
				synctest.Wait()
				switch when {
				case "background", "late reply":
					a.mobileForeground(false)
					ms.inFront = true
					a.syncFront()
				case "resume":
					resumeClipSession(v)
				case "pane":
					ms.activeSession = ""
					a.syncFront()
					ms.activeSession = v.tabKey()
					a.syncFront()
				case "engine":
					a.engineGen++
				case "remote":
					a.mobileHandleHostClipboard(clipPacket{Text: "host"})
				}
				close(release)
				synctest.Wait()
				if ms.lastClipText == "old" || when != "late reply" && len(sent) != 0 {
					t.Fatal("obsolete phone copy or marker accepted")
				}
				a.queueMobileClipboard(a.engineGen, func(req localapi.Request) error { sent = append(sent, *req.ClipboardText); return nil })
				synctest.Wait()
				if ms.lastClipText != "new" || sent[len(sent)-1] != "new" {
					t.Error("new phone copy did not reach the current engine")
				}
			})
		})
	}
}
