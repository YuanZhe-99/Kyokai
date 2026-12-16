package gui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"image"
	"image/png"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// packetClipboard is what crossed a session's clipboard (the core's
// media::packet::CLIPBOARD).
const packetClipboard byte = 13

// The clipboard panel's history: entries kept per tab, and the largest
// thumbnail of an image.
const (
	clipKeep   = 30
	clipThumbW = 240
	clipThumbH = 160
	// clipPreview is how much of a text the panel shows.
	clipPreview = 600
	// clipBubbleTTL is how long a clipboard sync notification bubble stays visible.
	clipBubbleTTL = 3500 * time.Millisecond
)

// clipBubble shows a brief, auto-dismissing bottom-center pill on a viewer or
// RDP/VNC pane whenever clipboard text, images, or files sync in either
// direction.
type clipBubble struct {
	mu      sync.Mutex
	msg     string
	at      time.Time
	seq     uint64
	sigOnce sync.Once
	rev     *ui.Signal[uint64]
}

func (b *clipBubble) ensureSigs() {
	b.sigOnce.Do(func() {
		b.rev = ui.NewSignal[uint64](0)
	})
}

func (b *clipBubble) bump() {
	b.ensureSigs()
	bumpSignal(b.rev)
}

// clipPreviewText collapses whitespace into single spaces and truncates to 48
// runes so clipboard sync bubbles stay concise and single-line.
func clipPreviewText(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return ""
	}
	clean := strings.Join(fields, " ")
	runes := []rune(clean)
	if len(runes) > 48 {
		return string(runes[:48]) + "…"
	}
	return clean
}

// show displays a directional clipboard update bubble for clipBubbleTTL and
// schedules an automatic hide on the pane's UI thread via update.
func (b *clipBubble) show(update func(func()), toRemote bool, summary string) {
	summary = clipPreviewText(summary)
	if summary == "" {
		return
	}
	var msg string
	if toRemote {
		msg = L.ViewerClipSyncedToRemote(summary)
	} else {
		msg = L.ViewerClipSyncedToLocal(summary)
	}
	b.mu.Lock()
	b.msg = msg
	b.at = time.Now()
	b.seq++
	seq := b.seq
	b.mu.Unlock()
	if update != nil {
		update(b.bump)
		time.AfterFunc(clipBubbleTTL+80*time.Millisecond, func() {
			b.mu.Lock()
			expired := b.seq == seq && time.Since(b.at) >= clipBubbleTTL
			if expired {
				b.msg = ""
			}
			b.mu.Unlock()
			if expired {
				update(b.bump)
			}
		})
	}
}

// text returns the active bubble text, or "" once expired.
func (b *clipBubble) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.msg == "" || time.Since(b.at) >= clipBubbleTTL {
		return ""
	}
	return b.msg
}

// view renders the floating pass-through clipboard update pill at the bottom
// center of the viewer stage.
func (b *clipBubble) view() {
	b.ensureSigs()
	ui.DynamicOn(func() string {
		b.rev.Get()
		return b.text()
	}, func(msg string) {
		if msg == "" {
			return
		}
		ui.Row().Key("clip-bubble-lane").Style(
			s.Position(s.Absolute), s.Bottom(18), s.Left(12), s.Right(12), s.Justify(s.Center),
		).PassThrough(true).Children(func() {
			ui.Row().Key("clip-bubble").Style(
				s.Align(s.Center), s.Gap(6), s.Padding(6, 14), s.Radius(999),
				s.Background(s.Palette.Surface),
				s.BorderWidth(1), s.BorderColor(s.Palette.Border),
				s.Shadow(s.BoxShadow{X: 0, Y: 2, Blur: 10, Spread: 0, Color: s.RGBA(0, 0, 0, 0.28)}),
				s.MaxWidth(520),
			).Children(func() {
				ui.Icon(barClipboard).Style(s.Width(14), s.Height(14), s.TextColor(s.Palette.Accent), s.NoShrink(true))
				ui.Text(msg).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.Text), s.SingleLine(true))
			})
		})
	})
}

// viewerClip is the viewer's clipboard state (guarded by viewer.mu): whether
// the session may share it, the person's switch, whether the tab is the one
// in front, the panel, and what crossed while it was in front.
type viewerClip struct {
	// may: the session was granted `clipboard` or `files`.
	may bool
	// off: the person stopped sharing it with this device (kept for it).
	off bool
	// front: the tab is shown in the Kyokai window used last, so it alone
	// exchanges the clipboard.
	front bool
	// shown pulls the panel out.
	shown   bool
	history []clipEntry
}

// clipEntry is one thing that crossed: text, an image (as a thumbnail) or
// files, from the host or from this computer, and when.
type clipEntry struct {
	host  bool
	at    time.Time
	text  string
	thumb *ui.Bitmap
	// The image's size, or the files' names, count and total size.
	width, height int
	pngData       []byte
	names         []string
	paths         []string
	files         int
	size          int64
}

// clipPacket is the body of a clipboard packet.
type clipPacket struct {
	From  string   `json:"from"`
	At    int64    `json:"at"`
	Text  string   `json:"text"`
	PNG   string   `json:"png"`
	Paths []string `json:"paths"`
	Files []struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
		Dir  bool   `json:"dir"`
	} `json:"files"`
}

// clipPacketIn takes a clipboard packet into the history. It is read, and an
// image decoded and shrunk, off the reader's goroutine (a copy of body: the
// reader reuses its buffers), so video goes on while a large image's
// base64 is parsed.
func (v *viewer) clipPacketIn(body []byte) {
	body = bytes.Clone(body)
	go func() {
		var p clipPacket
		if json.Unmarshal(body, &p) != nil {
			return
		}
		e := clipEntry{host: p.From == "host", at: time.UnixMilli(p.At), text: p.Text}
		for _, f := range p.Files {
			if !strings.Contains(f.Path, "/") {
				e.names = append(e.names, f.Path)
			}
			if !f.Dir {
				e.files++
				e.size += f.Size
			}
		}
		if p.PNG == "" {
			if runtime.GOOS == "android" && e.host {
				e.paths = v.app.mobileHandleHostClipboard(p)
			}
			summary := e.text
			if summary == "" && len(e.names) > 0 {
				summary = strings.Join(e.names, ", ")
			}
			v.updateClip(func() { v.addClip(e) })
			if summary != "" {
				v.clipNote.show(v.update, !e.host, summary)
			}
			return
		}
		thumb, w, h, ok := thumbnail(p.PNG)
		if !ok {
			return
		}
		e.width, e.height = w, h
		if runtime.GOOS == "android" {
			if raw, err := base64.StdEncoding.DecodeString(p.PNG); err == nil {
				e.pngData = raw
				if e.host {
					v.app.mobileSetHostPNG(raw)
				}
			}
		}
		v.updateClip(func() {
			e.thumb = ui.NewBitmap(thumb)
			v.addClip(e)
		})
		v.clipNote.show(v.update, !e.host, fmt.Sprintf("%d×%d PNG", w, h))
	}()
}

// addClip puts an entry in the history, newest first by when it crossed,
// keeping clipKeep. Notes: call on the main thread.
func (v *viewer) addClip(e clipEntry) {
	v.mu.Lock()
	defer v.mu.Unlock()
	h := v.clip.history
	i := slices.IndexFunc(h, func(o clipEntry) bool { return o.at.Before(e.at) })
	if i < 0 {
		i = len(h)
	}
	h = slices.Insert(h, i, e)
	if len(h) > clipKeep {
		h = h[:clipKeep]
	}
	v.clip.history = h
}

// thumbnail decodes a base64 PNG and shrinks it to fit clipThumbW ×
// clipThumbH, each pixel the average of the ones it covers.
// Returns: the thumbnail and the image's own size.
func thumbnail(b64 string) (*image.RGBA, int, int, bool) {
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, 0, 0, false
	}
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, false
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, false
	}
	scale := min(1, float64(clipThumbW)/float64(w), float64(clipThumbH)/float64(h))
	tw, th := max(int(float64(w)*scale), 1), max(int(float64(h)*scale), 1)
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := range th {
		y0, y1 := y*h/th, max((y+1)*h/th, y*h/th+1)
		for x := range tw {
			x0, x1 := x*w/tw, max((x+1)*w/tw, x*w/tw+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = byte(r/n>>8), byte(g/n>>8), byte(bl/n>>8), byte(a/n>>8)
		}
	}
	return dst, w, h, true
}

// clipUsePacket is the viewer's clipboard choice for its engine, which
// keeps it on this side: whether this session shares the clipboard, and
// whether its tab is in front.
// Notes: the caller holds v.mu.
func (v *viewer) clipUsePacket() []byte {
	body, _ := json.Marshal(map[string]any{"type": "clipboard-use", "share": !v.clip.off, "front": v.clip.front})
	return append([]byte{packetControl}, body...)
}

// sendClipUse delivers a clipboard-use control packet to v.out without
// silently dropping it if v.out is momentarily saturated by pointer/video
// traffic; if it had to wait, it re-reads the latest clipboard state so a
// newer toggle always wins.
func (v *viewer) sendClipUse(p []byte) {
	if v.out == nil {
		return
	}
	select {
	case v.out <- p:
		return
	default:
	}
	go func() {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		v.mu.Lock()
		latest := v.clipUsePacket()
		v.mu.Unlock()
		select {
		case v.out <- latest:
		case <-timer.C:
		}
	}()
}

// setFront makes the tab the one in front, or not, and tells the engine.
func (v *viewer) setFront(on bool) {
	v.mu.Lock()
	if v.clip.front == on {
		v.mu.Unlock()
		return
	}
	v.clip.front = on
	p := v.clipUsePacket()
	v.mu.Unlock()
	v.bumpClip()
	v.sendClipUse(p)
}

// setClipShare shares the clipboard with this device, or stops, kept for
// the device, and tells the engine.
func (v *viewer) setClipShare(on bool) {
	v.mu.Lock()
	v.clip.off = !on
	p := v.clipUsePacket()
	v.mu.Unlock()
	v.bumpClip()
	v.keepSettings()
	v.sendClipUse(p)
}

// syncFront makes the tab shown in the Kyokai window used last the one in
// front, which alone exchanges the clipboard (none while that window shows
// the Kyokai tab). Notes: runs whenever a window gets the focus, a tab is
// chosen, added, moved or closed.
func (a *App) syncFront() {
	if a.mobile != nil {
		a.mobile.clipMu.Lock()
		front := a.mobile.inFront
		a.mobile.clipMu.Unlock()
		a.mu.Lock()
		active := a.mobile.activeSession
		a.mu.Unlock()
		for _, v := range a.allTabs() {
			v.setFront(front && v.tabKey() == active)
		}
		return
	}
	a.mu.Lock()
	w := a.lastWin
	a.mu.Unlock()
	var front tab
	if w != nil {
		w.mu.Lock()
		front = w.shown()
		w.mu.Unlock()
	}
	for _, v := range a.allTabs() {
		v.setFront(v == front)
	}
}

// watchFocus records a window as the one used last when it gets the focus,
// and has its panes renew their keyboard grabs (focusGen): while Kyokai was
// in the background macOS may have switched its tap off, or Windows removed
// its hook.
func (a *App) watchFocus(vw *viewerWindow) {
	w := vw.win
	w.OnFocus(func() {
		a.mu.Lock()
		a.lastWin = vw
		a.mu.Unlock()
		vw.mu.Lock()
		vw.focusGen++
		vw.mu.Unlock()
		a.syncFront()
		vw.bumpFocus()
	})
}

// clipPanel is the side panel of what crossed the clipboard with this
// device while its tab was in front, with the switch that shares it.
func (v *viewer) clipPanel() {
	v.ensureSigs()
	shareSig := syncedSignal(func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return !v.clip.off
	}, v.clipRev)
	behind := func() bool {
		v.clipRev.Get()
		v.mu.Lock()
		defer v.mu.Unlock()
		return !v.clip.off && !v.clip.front
	}
	// The device by its name alone; its Device ID is in the tab and the bar.
	name, _, _ := strings.Cut(v.title, " · ")
	ui.ScrollView().Style(s.Width(clipPanelW), s.Height(s.Fill), s.Background(s.Palette.Surface), s.Padding(cardPad), s.Gap(gap)).Children(func() {
		ui.Text(L.ViewerClipboard()).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold))
		labelled(func() {
			ui.Switch(shareSig, "").Key("clip-share").Label(L.ViewerClipShare()).OnChange(func() {
				v.setClipShare(shareSig.Peek())
			})
		}, L.ViewerClipShare())
		ui.Text(L.ViewerClipHint()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
		ui.Show(behind, func() {
			ui.Text(L.ViewerClipBehind()).Style(s.FontSize(sizeSmall), toneTextColor(s.Palette.Warning))
		})
		ui.Dynamic(func() {
			v.clipRev.Get()
			v.mu.Lock()
			history := slices.Clone(v.clip.history)
			v.mu.Unlock()
			if len(history) == 0 {
				ui.Text(L.ViewerClipEmpty()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				return
			}
			ui.Button(L.ViewerClipClear()).Key("clip-clear").OnClick(func() {
				v.mu.Lock()
				v.clip.history = nil
				v.mu.Unlock()
				v.bumpClip()
			})
			for i, e := range history {
				key := "clip-" + strconv.FormatInt(e.at.UnixNano(), 36) + "-" + strconv.Itoa(i)
				ui.Column().Key(key).Style(s.Gap(6), s.Width(s.Fill), s.Padding(10), s.Radius(8), s.BorderWidth(1), s.BorderColor(s.Palette.Border)).Children(func() {
					ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Width(s.Fill)).Children(func() {
						from := "↑ " + L.ViewerClipFromHere()
						if e.host {
							from = "↓ " + L.ViewerClipFromHost(name)
						}
						ui.Text(from).Style(s.FontSize(sizeSmall), s.FontWeight(s.Bold), s.Grow(1))
						ui.Text(e.at.Local().Format("15:04:05")).Style(s.FontSize(sizeSmall), s.FontFeatures("tnum"), s.TextColor(s.Palette.TextMuted))
					})
					switch {
					case e.thumb != nil:
						w, h := e.thumb.Size()
						ui.Image(e.thumb).Style(s.Width(float32(w)), s.Height(float32(h)), s.Radius(4))
						ui.Textf("%d × %d", e.width, e.height).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
					case e.files > 0 || len(e.names) > 0:
						ui.Text(strings.Join(e.names, ", ")).Style(s.FontSize(sizeSmall)).Selectable()
						ui.Text(L.ViewerClipFiles(e.files, sizeLabel(e.size))).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
					default:
						preview := e.text
						if len(preview) > clipPreview {
							preview = strings.ToValidUTF8(preview[:clipPreview], "") + "…"
						}
						ui.Text(preview).Style(s.FontSize(sizeSmall)).Selectable()
						text := e.text
						ui.Button(L.ActionCopy()).Key(key + "-copy").OnClick(func() {
							// Write without markMine: clipboard history entries are
							// shareable content, not Kyokai secrets, so copying one
							// can paste into another host.
							n := copies.Add(1)
							write := clipboardWrite
							go func() {
								copyMu.Lock()
								defer copyMu.Unlock()
								if copies.Load() == n {
									write(text)
								}
							}()
						})
					}
				})
			}
		})
	})
}

// sizeLabel writes a number of bytes as people read it: "820 B", "2.1 MB".
func sizeLabel(n int64) string {
	const unit = 1000
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	f, i := float64(n), 0
	for f >= unit && i < 4 {
		f /= unit
		i++
	}
	return strconv.FormatFloat(f, 'f', 1, 64) + " " + []string{"B", "kB", "MB", "GB", "TB"}[i]
}
