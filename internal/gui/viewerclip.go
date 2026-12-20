package gui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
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
	// Match the core's wire PNG and decoded pixel limits before allocating pixels.
	clipPNGBytes  = 3 << 20
	clipMaxPixels = 3840 * 2160
	// Match the engine's waiting history count, with room for two large PNGs.
	clipWaiting    = 8
	clipQueueBytes = 8 << 20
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
	hide    *time.Timer
	sigOnce sync.Once
	rev     *ui.Signal[uint64]
}

// ensureSigs sets up the bubble's own revision on the main thread.
func (b *clipBubble) ensureSigs() {
	b.sigOnce.Do(func() {
		b.rev = ui.NewSignal[uint64](0)
	})
}

// bump refreshes the bubble without rebuilding the viewer.
func (b *clipBubble) bump() {
	b.ensureSigs()
	bumpSignal(b.rev)
}

// clipPreviewText collapses whitespace into single spaces and truncates to 48
// runes so clipboard sync bubbles stay concise and single-line.
func clipPreviewText(text string) string {
	var preview [49]rune
	n := 0
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			space = n != 0
			continue
		}
		if space && n < 48 {
			preview[n] = ' '
			n++
			space = false
		}
		if n == 48 {
			preview[n] = '…'
			return string(preview[:])
		}
		preview[n] = r
		n++
	}
	return string(preview[:n])
}

// show displays a directional clipboard update bubble for clipBubbleTTL and
// schedules an automatic hide on the pane's UI thread via update.
func (b *clipBubble) show(update func(func()), toRemote bool, summary string) {
	b.showPreview(update, toRemote, clipPreviewText(summary))
}

// showPreview publishes an already bounded preview and replaces the hide timer.
func (b *clipBubble) showPreview(update func(func()), toRemote bool, summary string) {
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
	if b.hide != nil {
		b.hide.Stop()
	}
	if update != nil {
		b.hide = time.AfterFunc(clipBubbleTTL+80*time.Millisecond, func() {
			b.mu.Lock()
			expired := b.seq == seq && time.Since(b.at) >= clipBubbleTTL
			if expired {
				b.msg = ""
				b.hide = nil
			}
			b.mu.Unlock()
			if expired {
				update(b.bump)
			}
		})
	}
	b.mu.Unlock()
	if update != nil {
		update(b.bump)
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
	// A single queued retry follows the newest choice while input is backed up.
	pendingUse []byte
	// A pane processes one packet through UI publication at a time.
	generation  uint64
	working     bool
	queue       []clipWork
	queuedBytes int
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

// clipWork binds a copied media packet to the connection and sharing choice
// that accepted it. A reconnect may keep the same session ID.
type clipWork struct {
	body            []byte
	sid, generation uint64
	conn            net.Conn
}

// current checks the source and foreground owner under v.mu.
func (job clipWork) current(v *viewer) bool {
	return v.pumping && v.home.Load() != nil && v.clip.may && v.clip.front && !v.clip.off &&
		v.phase.State == "connected" && v.phase.ID == job.sid && v.session() == job.sid &&
		v.conn == job.conn && v.clip.generation == job.generation
}

// retire discards packets waiting for an old sharing choice. The in-flight
// decode checks generation again before publishing. The caller holds v.mu.
func (c *viewerClip) retire() {
	c.generation++
	c.queue = nil
	c.queuedBytes = 0
}

// clipPacketIn gives the pane a bounded copy of the reader's reusable buffer.
// Video and input never wait for decoding or for a slow main thread.
func (v *viewer) clipPacketIn(body []byte) {
	if len(body) == 0 || len(body) > clipQueueBytes {
		return
	}
	v.mu.Lock()
	job := clipWork{sid: v.session(), generation: v.clip.generation, conn: v.conn}
	active := job.current(v)
	v.mu.Unlock()
	if !active {
		return
	}
	job.body = bytes.Clone(body)
	v.mu.Lock()
	defer v.mu.Unlock()
	if !job.current(v) {
		return
	}
	c := &v.clip
	if !c.working {
		c.working = true
		go v.processClip(job)
		return
	}
	for len(c.queue) >= clipWaiting || c.queuedBytes+len(body) > clipQueueBytes {
		c.queuedBytes -= len(c.queue[0].body)
		c.queue = slices.Delete(c.queue, 0, 1)
	}
	c.queue = append(c.queue, job)
	c.queuedBytes += len(body)
}

// nextClip hands the newest bounded backlog to the decoder in arrival order.
func (v *viewer) nextClip() {
	v.mu.Lock()
	defer v.mu.Unlock()
	c := &v.clip
	for len(c.queue) > 0 {
		job := c.queue[0]
		c.queue = slices.Delete(c.queue, 0, 1)
		c.queuedBytes -= len(job.body)
		if job.current(v) {
			go v.processClip(job)
			return
		}
	}
	c.working = false
}

// permitted checks the grant specific to the item before decoding and again
// before an Android write or UI publication. No lock spans an OS call.
func (job clipWork) permitted(v *viewer, permission string) bool {
	v.mu.Lock()
	granted := job.current(v) && slices.Contains(v.phase.Granted, permission)
	v.mu.Unlock()
	if !granted || v.app == nil || v.app.mobile == nil {
		return granted
	}
	// Navigation and blur can precede the corresponding syncFront callback.
	a, ms := v.app, v.app.mobile
	a.mu.Lock()
	active := a.viewers[ms.activeSession] == v && !a.quitting
	a.mu.Unlock()
	ms.clipMu.Lock()
	defer ms.clipMu.Unlock()
	return active && ms.inFront
}

// processClip handles one entry off the reader and main threads. A slow image
// cannot overtake later text or start unbounded simultaneous PNG decodes.
func (v *viewer) processClip(job clipWork) {
	var p clipPacket
	if json.Unmarshal(job.body, &p) != nil || (p.From != "host" && p.From != "controller") {
		v.nextClip()
		return
	}
	job.body = nil
	permission := localapi.PermClipboard
	if len(p.Files) > 0 || len(p.Paths) > 0 {
		if p.Text != "" || p.PNG != "" {
			v.nextClip()
			return
		}
		permission = localapi.PermFiles
	}
	if !job.permitted(v, permission) {
		v.nextClip()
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
	var thumb *image.RGBA
	summary := e.text
	if p.PNG != "" {
		var ok bool
		thumb, e.width, e.height, ok = thumbnail(p.PNG)
		if !ok {
			v.nextClip()
			return
		}
		summary = fmt.Sprintf("%d×%d PNG", e.width, e.height)
		if runtime.GOOS == "android" {
			e.pngData, _ = base64.StdEncoding.DecodeString(p.PNG)
		}
	} else if len(e.names) > 0 {
		summary = strings.Join(e.names, ", ")
	}
	if runtime.GOOS == "android" && e.host && job.permitted(v, permission) {
		if e.pngData != nil {
			v.app.mobileSetHostPNG(e.pngData)
		} else {
			e.paths = v.app.mobileHandleHostClipboard(p)
		}
	}
	summary = clipPreviewText(summary)
	v.post(func() {
		defer v.nextClip()
		if !job.permitted(v, permission) {
			return
		}
		if thumb != nil {
			e.thumb = ui.NewBitmap(thumb)
		}
		v.addClip(e)
		v.bumpClip()
		v.clipNote.showPreview(v.post, !e.host, summary)
	})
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
		h = slices.Delete(h, clipKeep, len(h))
	}
	v.clip.history = h
}

// thumbnail decodes a base64 PNG and shrinks it to fit clipThumbW ×
// clipThumbH, each pixel the average of the ones it covers.
// Returns: the thumbnail and the image's own size.
func thumbnail(b64 string) (*image.RGBA, int, int, bool) {
	if len(b64) > base64.StdEncoding.EncodedLen(clipPNGBytes) {
		return nil, 0, 0, false
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(data) > clipPNGBytes {
		return nil, 0, 0, false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > clipMaxPixels/cfg.Height {
		return nil, 0, 0, false
	}
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, false
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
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
					// At boxes one color per pixel. The core sends 8-bit RGBA,
					// which Go decodes as NRGBA or opaque RGBA.
					var cr, cg, cb, ca uint32
					switch img := src.(type) {
					case *image.NRGBA:
						cr, cg, cb, ca = img.NRGBAAt(sx, sy).RGBA()
					case *image.RGBA:
						cr, cg, cb, ca = img.RGBAAt(sx, sy).RGBA()
					default:
						cr, cg, cb, ca = src.At(sx, sy).RGBA()
					}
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

// sendClipUse queues the newest choice without waiting for the media writer.
// The caller holds v.mu, so a retry cannot send an older choice after this one.
func (v *viewer) sendClipUse() {
	if v.out == nil {
		return
	}
	p := v.clipUsePacket()
	if v.clip.pendingUse != nil {
		v.clip.pendingUse = p
		return
	}
	select {
	case v.out <- p:
		return
	default:
	}
	v.clip.pendingUse = p
	go func() {
		for delay := 5 * time.Millisecond; ; delay = min(2*delay, 100*time.Millisecond) {
			time.Sleep(delay)
			v.mu.Lock()
			select {
			case v.out <- v.clip.pendingUse:
			default:
				if v.pumping && v.home.Load() != nil {
					v.mu.Unlock()
					continue
				}
				// A new pump sends its own snapshot in choicePackets.
			}
			v.clip.pendingUse = nil
			v.mu.Unlock()
			return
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
	v.clip.retire()
	v.sendClipUse()
	v.mu.Unlock()
	if !on {
		v.stopTyping()
	}
	v.bumpClip()
}

// setClipShare shares the clipboard with this device, or stops, kept for
// the device, and tells the engine.
func (v *viewer) setClipShare(on bool) {
	panes := []*viewer{v}
	if v.app != nil && !v.kvm {
		panes = v.app.desktops(v.device)
	}
	for _, pane := range panes {
		pane.mu.Lock()
		pane.clip.off = !on
		pane.clip.retire()
		pane.sendClipUse()
		pane.mu.Unlock()
		pane.bumpClip()
	}
	v.keepSettings()
}

// syncFront makes the tab shown in the Kyokai window used last the one in
// front, which alone exchanges the clipboard (none while that window shows
// the Kyokai tab). Notes: runs whenever a window gets the focus, a tab is
// chosen, added, moved or closed.
func (a *App) syncFront() {
	var front tab
	tabs := a.allTabs()
	if a.mobile != nil {
		a.mobile.clipMu.Lock()
		visible := a.mobile.inFront
		a.mobile.clipMu.Unlock()
		a.mu.Lock()
		active := a.mobile.activeSession
		a.mu.Unlock()
		for _, v := range tabs {
			if visible && v.tabKey() == active {
				front = v
				break
			}
		}
	} else {
		a.mu.Lock()
		w := a.lastWin
		a.mu.Unlock()
		if w != nil {
			w.mu.Lock()
			front = w.shown()
			w.mu.Unlock()
		}
	}
	// Release the old pane before activating the new one, regardless of map
	// iteration order. A closed pane is no longer in tabs.
	for _, v := range tabs {
		if v != front {
			v.setFront(false)
		}
	}
	if front != nil && slices.Contains(tabs, front) {
		front.setFront(true)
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

// clearClipHistory retires decoded and pending entries together on the UI thread.
func (v *viewer) clearClipHistory() {
	v.mu.Lock()
	v.clip.retire()
	v.clip.history = nil
	v.mu.Unlock()
	v.bumpClip()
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
			ui.Button(L.ViewerClipClear()).Key("clip-clear").OnClick(v.clearClipHistory)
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
