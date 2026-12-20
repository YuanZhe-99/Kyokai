package gui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// TestClipboardControlCoalescesWhileBlocked checks that a queue full of input
// never releases obsolete foreground changes when the writer catches up.
func TestClipboardControlCoalescesWhileBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := &viewer{out: make(chan []byte, 1), pumping: true}
		v.home.Store(&viewerWindow{})
		v.out <- []byte("input")
		for i := range 128 {
			v.setFront(i%2 == 0)
			synctest.Wait()
		}
		<-v.out
		var packets, stale int
		for {
			select {
			case p := <-v.out:
				packets++
				if string(p[1:]) != `{"front":false,"share":true,"type":"clipboard-use"}` {
					stale++
				}
			case <-time.After(250 * time.Millisecond):
				if packets != 1 || stale != 0 {
					t.Fatalf("sent %d clipboard controls including %d obsolete changes", packets, stale)
				}
				return
			}
		}
	})
}

// TestClipboardControlSurvivesLongStall checks that a live connection still
// receives the loss of foreground after an extended writer stall.
func TestClipboardControlSurvivesLongStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := &viewer{out: make(chan []byte, 1), pumping: true, clip: viewerClip{front: true}}
		v.home.Store(&viewerWindow{})
		v.out <- []byte("input")
		v.setFront(false)
		time.Sleep(5 * time.Second)
		<-v.out
		select {
		case p := <-v.out:
			if string(p[1:]) != `{"front":false,"share":true,"type":"clipboard-use"}` {
				t.Fatal("the engine kept foreground ownership")
			}
		case <-time.After(time.Second):
			t.Fatal("foreground loss was dropped after a five-second stall")
		}
	})
}

// TestClipboardShareFollowsDevice checks all of one computer's open displays,
// including the settings a reconnect will send, independently of other devices.
func TestClipboardShareFollowsDevice(t *testing.T) {
	a := demoApp(t)
	first := a.newViewer("111222333", localapi.About{}, desktopWant, false, 0)
	second := a.newViewer(first.device, localapi.About{}, desktopWant, false, 2)
	other := a.newViewer("333222111", localapi.About{}, desktopWant, false, 0)
	first.setClipShare(false)
	second.setFront(true)
	for _, v := range []*viewer{first, second, other} {
		choices := v.choicePackets()
		var choice struct{ Share, Front bool }
		if err := json.Unmarshal(choices[len(choices)-1][1:], &choice); err != nil {
			t.Fatal(err)
		}
		if choice.Share != (v == other) || choice.Front != (v == second) {
			t.Errorf("wrong clipboard settings when reconnecting pane %d: %+v", v.n, choice)
		}
	}
	second.keepSettings()
	if vp, _ := a.viewerPrefs(first.device); !vp.NoClipboard {
		t.Fatal("changing another display's settings re-enabled clipboard sharing")
	}
}

// TestClipboardThumbnailPixelLimit verifies that the viewer enforces the same
// decoded pixel budget as the engine before expanding an image.
func TestClipboardThumbnailPixelLimit(t *testing.T) {
	b64 := pngBase64(image.NewGray(image.Rect(0, 0, 3840, 2161)))
	if _, _, _, ok := thumbnail(b64); ok {
		t.Fatal("thumbnail accepted more than the clipboard pixel budget")
	}
}

// TestClipboardHistoryHonorsTheLiveGrant checks packets arriving from a
// retiring reader after the viewer moved or permissions changed.
func TestClipboardHistoryHonorsTheLiveGrant(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*viewer)
	}{
		{"behind", func(v *viewer) { v.clip.front = false }},
		{"disabled", func(v *viewer) { v.clip.off = true }},
		{"files only", func(v *viewer) { v.phase.Granted = []string{localapi.PermFiles} }},
		{"reconnecting", func(v *viewer) { v.phase.State = "reconnecting" }},
		{"replaced", func(v *viewer) { v.sid.Store(2) }},
		{"closed", func(v *viewer) { v.home.Store(nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				v := clipTestViewer()
				tc.prepare(v)
				v.clipPacketIn([]byte(`{"from":"host","at":12,"text":"synthetic"}`))
				synctest.Wait()
				if len(v.clip.history) != 0 || v.clipNote.text() != "" {
					t.Fatal("an invalid clipboard packet reached the history or notification")
				}
			})
		})
	}
}

// clipTestViewer creates a foreground test viewer with in-memory UI updates.
func clipTestViewer() *viewer {
	v := &viewer{app: &App{syncLater: true}, pumping: true, clip: viewerClip{front: true, may: true},
		phase: localapi.SessionInfo{ID: 1, State: "connected", Granted: []string{localapi.PermClipboard}}}
	v.sid.Store(1)
	v.home.Store(&viewerWindow{})
	return v
}

// TestClipboardHistoryBacklog holds the UI dispatch point while the reader
// reuses its packet buffer. Only the active entry and the latest eight wait.
func TestClipboardHistoryBacklog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipTestViewer()
		v.app.mu.Lock()
		var buf []byte
		for i := range 128 {
			buf = fmt.Appendf(buf[:0], `{"from":"controller","at":%d,"text":"copy-%d"}`, i, i)
			v.clipPacketIn(buf)
		}
		clear(buf)
		v.app.mu.Unlock()
		synctest.Wait()
		h := v.clip.history
		if len(h) != 9 || h[0].text != "copy-127" || h[7].text != "copy-120" || h[8].text != "copy-0" {
			t.Fatalf("the stalled pane did not retain the first and newest eight entries, got %d", len(h))
		}
		if !strings.Contains(v.clipNote.text(), "copy-127") {
			t.Fatal("the latest notification was overwritten")
		}
	})
}

// TestClipboardHistoryByteBudget holds UI publication while five 3 MiB
// packets arrive. Only two waiting packets fit alongside the active one.
func TestClipboardHistoryByteBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipTestViewer()
		v.app.mu.Lock()
		padding := bytes.Repeat([]byte(" "), 3<<20)
		for i := range 5 {
			body := fmt.Appendf(padding, `{"from":"controller","at":%d,"text":"copy-%d"}`, i, i)
			v.clipPacketIn(body)
		}
		v.app.mu.Unlock()
		synctest.Wait()
		h := v.clip.history
		if len(h) != 3 || h[0].text != "copy-4" || h[1].text != "copy-3" || h[2].text != "copy-0" {
			t.Fatalf("unexpected history after a burst of large packets: %d entries", len(h))
		}
	})
}

// TestClipboardMobileOwnership checks the active session, backgrounding and
// returning to the mobile session list without using native clipboard services.
func TestClipboardMobileOwnership(t *testing.T) {
	a := &App{mobile: &mobileState{}, viewers: make(map[string]*viewer)}
	for _, device := range []string{"first", "second"} {
		a.viewers[device] = &viewer{app: a, device: device, out: make(chan []byte, 8)}
	}
	for _, step := range []struct {
		visible bool
		active  string
	}{{true, "first"}, {true, "second"}, {false, "second"}, {true, "second"}, {true, ""}} {
		a.mobile.inFront, a.mobile.activeSession = step.visible, step.active
		a.syncFront()
		for key, v := range a.viewers {
			packets := v.choicePackets()
			var choice struct{ Front bool }
			if err := json.Unmarshal(packets[len(packets)-1][1:], &choice); err != nil {
				t.Fatal(err)
			}
			if choice.Front != (step.visible && key == step.active) {
				t.Fatalf("wrong foreground owner for %q at %+v", key, step)
			}
		}
	}
}

// TestClipboardHistoryRetiresDuringSwitch checks that a quick round trip to
// another pane cannot bring old work back, even with the same session ID.
func TestClipboardHistoryRetiresDuringSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v := clipTestViewer()
		v.app.mu.Lock()
		v.clipPacketIn([]byte(`{"from":"controller","at":12,"text":"old"}`))
		v.setFront(false)
		v.setFront(true)
		v.clipPacketIn([]byte(`{"from":"controller","at":13,"text":"current"}`))
		v.app.mu.Unlock()
		synctest.Wait()
		if len(v.clip.history) != 1 || v.clip.history[0].text != "current" {
			t.Fatal("old work reached the new foreground owner or blocked the latest packet")
		}
	})
}

// TestClipboardPreviewBoundaries checks whitespace collapsing and truncation
// in Unicode characters even when the last display character is a space.
func TestClipboardPreviewBoundaries(t *testing.T) {
	prefix := strings.Repeat("界", 47)
	for input, want := range map[string]string{
		"\t\u2003\n":            "",
		prefix + "字\t\n":        prefix + "字",
		prefix + "\r\n\u2003文字": prefix + " …",
		"\u00a0a\u3000b\n":      "a b",
	} {
		if got := clipPreviewText(input); got != want {
			t.Errorf("preview: got %q, want %q", got, want)
		}
	}
}

// BenchmarkClipboardPreview measures displaying one line from a large local copy.
func BenchmarkClipboardPreview(b *testing.B) {
	text := strings.Repeat("a ", 1<<19)
	for b.Loop() {
		clipPreviewText(text)
	}
}

// BenchmarkClipboardThumbnail measures the off-thread cost of a synthetic screen copy.
func BenchmarkClipboardThumbnail(b *testing.B) {
	b64 := pngBase64(image.NewNRGBA(image.Rect(0, 0, 1920, 1080)))
	for b.Loop() {
		thumbnail(b64)
	}
}
