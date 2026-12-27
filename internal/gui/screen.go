package gui

import (
	"encoding/binary"
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/remotedesk"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// remoteDesk is a Remote Desktop or VNC connection as its tab drives it
// (desktops.go). Calls come from the main thread and the key
// reader; each sends at once.
type remoteDesk interface {
	pointer(x, y int, buttons uint8) error
	scroll(x, y int, dx, dy float64, precise bool) error
	// key presses or releases a key: by scan code (Remote Desktop) or
	// keysym (VNC).
	key(k remoteKey, down bool) error
	text(s string) error
	clipboard(text string) error
	setDisplay(cfg remotedesk.DisplayConfig) error
	setQuality(q remotedesk.Quality) error
	selectDisplay(index int) error
	displays() []remotedesk.DisplayInfo
	stats() remotedesk.Stats
	close()
}

// pcmSound plays resampled 48 kHz stereo float32 PCM from RDP / Apple audio
// through MyGo's audio player without needing an Opus decoder.
type pcmSound struct {
	live   *liveSound
	player *audio.Player
}

// openPCMSound starts a live 48 kHz stereo PCM audio player with burst-safe
// slack (500 ms) so large 100-250 ms RDP rdpsnd blocks are never truncated.
func openPCMSound(volume float64) *pcmSound {
	s := &pcmSound{}
	var player *audio.Player
	s.live = newBurstLiveSound(func() int64 {
		return int64(player.Position().Seconds() * soundRate)
	}, time.Now, soundRate*500/1000)
	player = audio.NewPlayer(s.live)
	player.SetVolume(clampVolume(volume))
	s.player = player
	player.Play()
	return s
}

func (s *pcmSound) setVolume(v float64) {
	if s != nil && s.player != nil {
		s.player.SetVolume(clampVolume(v))
	}
}

func (s *pcmSound) feed(pcm []float32) {
	if s != nil && len(pcm) > 0 {
		s.live.feed(pcm)
	}
}

func (s *pcmSound) close() {
	if s != nil {
		s.live.close()
		s.player.Close()
	}
}

// screenClient is a running Remote Desktop or VNC tab: the other desktop's
// picture, fitted or at its original size as the viewer shows a host's, the
// pointer, the wheel and the keyboard on it, the text clipboard while the tab
// is in front, and a toolbar of Display, Keyboard, Ctrl+Alt+Del and Full
// screen. Fields after mu are guarded by it.
type screenClient struct {
	s     *serviceTab
	desk  remoteDesk
	typer clipTyper
	// pending: a redraw is asked for and not yet run (one at a time).
	pending atomic.Bool
	// pic is the picture, which takes the keyboard again after a choice in
	// the toolbar (main thread).
	pic ui.Element

	sigOnce   sync.Once
	rev       *ui.Signal[uint64]
	barOffSig *ui.Signal[ui.Point]
	cursorSig *ui.Signal[uint64]

	// Main-thread toolbar geometry for floating drag and pane-header docking.
	barW, headW float32
	inHead      bool

	mu sync.Mutex
	// fb is the protocol's framebuffer, decoded into on its goroutine.
	fb *bgra.Image
	// pics are the triple-buffered RGBA presentation images; slotDirty tracks
	// the union rectangle each slot still needs converted from fb so only
	// changed pixels are touched (zero full-frame copies).
	pics          [3]*image.RGBA
	slotDirty     [3]image.Rectangle
	shown, ready  int
	bm            *ui.Bitmap
	box           ui.Rect
	buttons       uint8
	original      bool
	dynamicResize bool
	resolution    string
	scalePref     int
	disableHiDPI  bool
	dipScale      float32
	stageBox      ui.Rect
	showHUD       bool
	soundMuted    bool
	volume        int
	quality       remotedesk.Quality
	folded        bool
	reverseScroll bool
	sound         *pcmSound
	cursor        *bgra.Cursor
	cursorBM      *ui.Bitmap
	cursorDirty   bool
	cursorX       int
	cursorY       int
	cursorKnown   bool
	cursorPending atomic.Bool
	displays      []remotedesk.DisplayInfo
	resizeTimer   *time.Timer
	lastReq       remotedesk.DisplayConfig
	front         bool
	// held are the keys sent down in Legacy mode, so each release goes
	// exactly when its press did.
	held map[ui.Key]remoteKey
	// clip is the text last exchanged with the other desktop's clipboard;
	// pendingRemote holds the newest remote text while behind or busy. An
	// ownership change invalidates the outstanding poll before it can send.
	clip               string
	pendingRemote      string
	clipGeneration     uint64
	clipBusy, clipPoll bool
	closed             bool
	stopClip           chan struct{}
	clipWatchOnce      sync.Once
	clipNote           clipBubble
}

// newScreen is a picture client for a service tab.
func newScreen(s *serviceTab) *screenClient {
	return &screenClient{
		s:        s,
		held:     map[ui.Key]remoteKey{},
		shown:    -1,
		ready:    -1,
		dipScale: 1,
		stopClip: make(chan struct{}),
	}
}

// ensureSigs initializes the screen client's reactive signals on first use.
func (sc *screenClient) ensureSigs() {
	sc.sigOnce.Do(func() {
		sc.rev = ui.NewSignal[uint64](0)
		sc.barOffSig = ui.NewSignal(ui.Point{})
		sc.cursorSig = ui.NewSignal[uint64](0)
	})
}

// picturing reports whether the remote desktop has a live bitmap ready to show.
func (sc *screenClient) picturing() bool {
	sc.mu.Lock()
	ok := sc.bm != nil
	sc.mu.Unlock()
	return ok
}

// barInHead decides whether the RDP/VNC toolbar docks into the pane's header,
// by the desktop toolbar's rule (viewer.barInHead, barStays).
func (sc *screenClient) barInHead(empty float32) bool {
	sc.inHead = barStays(sc.picturing(), sc.inHead, empty, sc.headW, sc.barW)
	return sc.inHead
}

// recordHeadW remembers the widest the toolbar has been in the header or top
// tab without firing signals, returning true if headW grew.
func (sc *screenClient) recordHeadW(w float32) bool {
	if w <= sc.headW {
		return false
	}
	sc.headW = w
	return true
}

// fold folds or unfolds the floating toolbar and saves the preference.
func (sc *screenClient) fold(on bool) {
	sc.mu.Lock()
	sc.folded = on
	sc.mu.Unlock()
	sc.saveServicePrefs()
	sc.bump()
}

// bump marks a structural change (first bitmap, resize, display mode).
func (sc *screenClient) bump() {
	sc.ensureSigs()
	bumpSignal(sc.rev)
}

// resize makes the framebuffer the protocol decodes into, and the
// pictures, for a desktop of w by h (the protocol's goroutine).
// Notes: the protocols cap w and h (8192 a side, 32 megapixels) before
// they ask.
func (sc *screenClient) resize(w, h int) *bgra.Image {
	fb := bgra.New(w, h)
	r := image.Rect(0, 0, w, h)
	pics := [3]*image.RGBA{image.NewRGBA(r), image.NewRGBA(r), image.NewRGBA(r)}
	sc.mu.Lock()
	sc.fb, sc.pics, sc.shown, sc.ready, sc.bm = fb, pics, -1, -1, nil
	sc.slotDirty = [3]image.Rectangle{r, r, r}
	sc.mu.Unlock()
	return fb
}

// remoteResolutions lists fixed remote desktop pixel resolution presets offered
// in the Display -> Resolution submenu.
var remoteResolutions = []string{
	"3840x2160",
	"2560x1600",
	"2560x1440",
	"1920x1200",
	"1920x1080",
	"1600x900",
	"1280x720",
}

// remoteScales lists remote UI scale choices (0 = Auto matching this display).
var remoteScales = []int{0, 100, 125, 150, 175, 200, 250, 300}

// parseResolution parses a "WxH" preset string into positive width and height.
func parseResolution(spec string) (int, int, bool) {
	ws, hs, ok := strings.Cut(spec, "x")
	if !ok {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(ws)
	h, errH := strconv.Atoi(hs)
	if errW != nil || errH != nil || w < 200 || h < 200 {
		return 0, 0, false
	}
	return w &^ 1, h &^ 1, true
}

// formatResolution formats a "WxH" preset for display menus ("W × H").
func formatResolution(spec string) string {
	if w, h, ok := parseResolution(spec); ok {
		return fmt.Sprintf("%d × %d", w, h)
	}
	return spec
}

// autoScaleForPreset chooses a sensible default DPI percentage for a fixed
// pixel resolution preset on a HiDPI controller so 1080p stays 100% while 4K
// uses Retina 200%.
func autoScaleForPreset(w, h int, dip float64) int {
	if dip <= 1.1 {
		return 100
	}
	snapped := remotedesk.SnapScaleFromFactor(dip)
	switch {
	case w >= 3200 || h >= 1800:
		return min(snapped, 200)
	case w >= 2400 || h >= 1400:
		return min(snapped, 150)
	default:
		return 100
	}
}

// computeDisplayConfig computes the target remotedesk.DisplayConfig from the
// pane's logical size, controller DPI scale factor, and saved display options.
// Returns ok=false when neither Dynamic resize nor a fixed resolution preset is active.
func computeDisplayConfig(boxW, boxH, dipScale float32, dynamic bool, resolution string, scalePref int, disableHiDPI bool) (remotedesk.DisplayConfig, bool) {
	dip := max(float64(dipScale), 1.0)
	if disableHiDPI {
		dip = 1.0
	}
	if w, h, ok := parseResolution(resolution); ok {
		if scalePref > 0 {
			return remotedesk.DisplayConfig{
				Width:     w,
				Height:    h,
				Scale:     remotedesk.SnapScale(scalePref),
				AutoScale: false,
			}, true
		}
		return remotedesk.DisplayConfig{
			Width:     w,
			Height:    h,
			Scale:     autoScaleForPreset(w, h, dip),
			AutoScale: true,
		}, true
	}
	if dynamic && boxW >= 240 && boxH >= 180 {
		w := max(200, int(math.Round(float64(boxW)*dip))&^1)
		h := max(200, int(math.Round(float64(boxH)*dip))&^1)
		if scalePref > 0 {
			return remotedesk.DisplayConfig{
				Width:     w,
				Height:    h,
				Scale:     remotedesk.SnapScale(scalePref),
				AutoScale: false,
			}, true
		}
		return remotedesk.DisplayConfig{
			Width:     w,
			Height:    h,
			Scale:     remotedesk.SnapScaleFromFactor(dip),
			AutoScale: true,
		}, true
	}
	return remotedesk.DisplayConfig{}, false
}

// applyServicePrefs initializes display mode, scaling, resolution, mute, and
// HUD state from gui.json.
func (sc *screenClient) applyServicePrefs(p ServiceViewerPrefs) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.soundMuted = p.SoundMuted
	sc.volume = p.Volume
	if sc.volume <= 0 || sc.volume > 100 {
		sc.volume = 100
	}
	sc.quality = remotedesk.Quality(p.Quality)
	sc.showHUD = p.ShowHUD
	sc.folded = p.Folded
	sc.reverseScroll = p.ReverseScroll
	sc.resolution = p.Resolution
	sc.scalePref = p.Scale
	sc.disableHiDPI = p.DisableHiDPI
	switch p.DisplayMode {
	case "original":
		sc.original = true
		sc.dynamicResize = false
	case "fit":
		sc.original = false
		sc.dynamicResize = false
	case "dynamic":
		sc.original = false
		sc.dynamicResize = true
		sc.resolution = ""
	default:
		sc.original = false
		sc.dynamicResize = sc.s != nil && sc.s.service == serviceRDP && p.Resolution == ""
	}
}

// saveServicePrefs persists the current display mode, resolution, scale, HiDPI,
// mute, and HUD flags.
func (sc *screenClient) saveServicePrefs() {
	if sc.s == nil || sc.s.app == nil {
		return
	}
	cur := sc.s.app.serviceViewerPrefs(sc.s.device, sc.s.service)
	sc.mu.Lock()
	switch {
	case sc.original:
		cur.DisplayMode = "original"
	case sc.dynamicResize:
		cur.DisplayMode = "dynamic"
	default:
		cur.DisplayMode = "fit"
	}
	cur.Resolution = sc.resolution
	cur.Scale = sc.scalePref
	cur.DisableHiDPI = sc.disableHiDPI
	cur.SoundMuted = sc.soundMuted
	cur.Volume = sc.volume
	cur.Quality = string(sc.quality)
	cur.ShowHUD = sc.showHUD
	cur.Folded = sc.folded
	cur.ReverseScroll = sc.reverseScroll
	sc.mu.Unlock()
	sc.s.app.setServiceViewerPrefs(sc.s.device, sc.s.service, cur)
}

// initialDisplayConfig returns the DisplayConfig used when dialing a new
// session, plus whether dynamic/preset resizing should be applied immediately.
func (sc *screenClient) initialDisplayConfig() (remotedesk.DisplayConfig, bool) {
	sc.mu.Lock()
	box, dip := sc.stageBox, sc.dipScale
	dyn, res, scalePref, noHiDPI := sc.dynamicResize && !sc.original, sc.resolution, sc.scalePref, sc.disableHiDPI
	sc.mu.Unlock()
	if cfg, ok := computeDisplayConfig(box.W, box.H, dip, dyn, res, scalePref, noHiDPI); ok {
		return cfg, true
	}
	// Fallback initial dimensions for RDP Fit/Original mode when no preset is set.
	d := max(float64(dip), 1.0)
	if noHiDPI {
		d = 1.0
	}
	w := min(int(math.Round(float64(rdpWidth)*d))&^1, 2560)
	h := min(int(math.Round(float64(rdpHeight)*d))&^1, 1440)
	scale := remotedesk.SnapScaleFromFactor(d)
	auto := true
	if scalePref > 0 {
		scale = remotedesk.SnapScale(scalePref)
		auto = false
	}
	return remotedesk.DisplayConfig{Width: w, Height: h, Scale: scale, AutoScale: auto}, false
}

// cursorChanged updates the remote cursor shape for the independent overlay
// without touching or copying the 4K framebuffer.
func (sc *screenClient) cursorChanged(c *bgra.Cursor) {
	sc.mu.Lock()
	sc.cursor = c
	sc.cursorDirty = true
	sc.mu.Unlock()
	sc.bumpCursor()
}

// cursorMoved updates the remote cursor position on the independent overlay
// with zero framebuffer copies and zero 4K GPU uploads.
func (sc *screenClient) cursorMoved(x, y int) {
	sc.mu.Lock()
	sc.cursorX, sc.cursorY, sc.cursorKnown = x, y, true
	sc.mu.Unlock()
	sc.bumpCursor()
}

// bumpCursor coalesces cursor position/shape redraws onto the UI thread.
func (sc *screenClient) bumpCursor() {
	if !sc.cursorPending.Swap(true) && sc.s != nil {
		sc.s.update(func() {
			sc.cursorPending.Store(false)
			sc.ensureSigs()
			sc.mu.Lock()
			if sc.cursorDirty {
				sc.cursorDirty = false
				sc.cursorBM = cursorToBitmap(sc.cursor)
			}
			sc.mu.Unlock()
			bumpSignal(sc.cursorSig)
		})
	}
}

// cursorToBitmap converts a remote BGRA cursor into an RGBA *ui.Bitmap for the
// decoupled cursor overlay.
func cursorToBitmap(cur *bgra.Cursor) *ui.Bitmap {
	if cur == nil || cur.Width <= 0 || cur.Height <= 0 {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, cur.Width, cur.Height))
	for y := range cur.Height {
		for x := range cur.Width {
			si := (y*cur.Width + x) * 4
			if si+3 >= len(cur.Pixels) {
				continue
			}
			di := y*img.Stride + x*4
			if len(cur.Invert) > y*cur.Width+x && cur.Invert[y*cur.Width+x] != 0 {
				img.Pix[di+0], img.Pix[di+1], img.Pix[di+2], img.Pix[di+3] = 0xff, 0xff, 0xff, 0xff
				continue
			}
			img.Pix[di+0] = cur.Pixels[si+2]
			img.Pix[di+1] = cur.Pixels[si+1]
			img.Pix[di+2] = cur.Pixels[si+0]
			img.Pix[di+3] = cur.Pixels[si+3]
		}
	}
	return ui.NewBitmap(img)
}

// displaysChanged records the remote host's multi-display layout.
func (sc *screenClient) displaysChanged(list []remotedesk.DisplayInfo) {
	sc.mu.Lock()
	sc.displays = list
	sc.mu.Unlock()
	if sc.s != nil {
		sc.s.update(sc.bump)
	}
}

// audioReceived feeds 48 kHz stereo float32 PCM into the local player when unmuted.
func (sc *screenClient) audioReceived(pcm []float32) {
	if len(pcm) == 0 {
		return
	}
	sc.mu.Lock()
	muted := sc.soundMuted
	vol := sc.volume
	if vol <= 0 || vol > 100 {
		vol = 100
	}
	snd := sc.sound
	if !muted && snd == nil {
		snd = openPCMSound(float64(vol) / 100.0)
		sc.sound = snd
	}
	sc.mu.Unlock()
	if !muted && snd != nil {
		snd.feed(pcm)
	}
}

// updated converts only the accumulated dirty rectangle from fb directly into
// the free triple-buffer slot (zero full-frame copies, zero intermediate work
// image) and schedules a main-thread bitmap update.
// Notes: on the protocol's goroutine, which alone writes fb.
func (sc *screenClient) updated(r image.Rectangle) {
	sc.mu.Lock()
	fb := sc.fb
	if fb == nil {
		sc.mu.Unlock()
		return
	}
	r = r.Intersect(image.Rect(0, 0, fb.Width, fb.Height))
	if r.Empty() {
		sc.mu.Unlock()
		return
	}
	for i := range 3 {
		sc.slotDirty[i] = sc.slotDirty[i].Union(r)
	}
	free := 0
	for free == sc.shown || free == sc.ready {
		free++
	}
	pic := sc.pics[free]
	dirty := sc.slotDirty[free]
	sc.slotDirty[free] = image.Rectangle{}
	sc.mu.Unlock()
	if pic == nil || dirty.Empty() {
		return
	}
	convertBGRA(pic, fb, dirty)
	sc.mu.Lock()
	if sc.pics[free] == pic {
		sc.ready = free
	}
	sc.mu.Unlock()
	if !sc.pending.Swap(true) && sc.s != nil {
		sc.s.update(sc.present)
	}
}

// convertBGRA copies rectangle r of fb into dst as opaque RGBA using 64-bit
// paired-pixel swaps for 4x lower CPU cost than byte-by-byte iteration.
func convertBGRA(dst *image.RGBA, fb *bgra.Image, r image.Rectangle) {
	r = r.Intersect(image.Rect(0, 0, fb.Width, fb.Height))
	const (
		maskRB    = uint64(0x00FF00FF00FF00FF)
		maskG     = uint64(0x0000FF000000FF00)
		maskAlpha = uint64(0xFF000000FF000000)
	)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		src := fb.Pix[y*fb.Stride+r.Min.X*4 : y*fb.Stride+r.Max.X*4]
		out := dst.Pix[y*dst.Stride+r.Min.X*4 : y*dst.Stride+r.Max.X*4]
		i := 0
		for ; i+8 <= len(src); i += 8 {
			v := binary.LittleEndian.Uint64(src[i:])
			rb := ((v & 0x000000FF000000FF) << 16) | ((v & 0x00FF000000FF0000) >> 16)
			_ = maskRB
			binary.LittleEndian.PutUint64(out[i:], (v&maskG)|rb|maskAlpha)
		}
		for ; i < len(src); i += 4 {
			out[i], out[i+1], out[i+2], out[i+3] = src[i+2], src[i+1], src[i], 0xff
		}
	}
}

// present has the bitmap show the newest picture waiting, if any, without a
// copy (main thread).
func (sc *screenClient) present() {
	sc.pending.Store(false)
	sc.mu.Lock()
	if sc.ready < 0 {
		sc.mu.Unlock()
		return // a newer update showed it already
	}
	pic := sc.pics[sc.ready]
	created := sc.bm == nil
	if created {
		sc.bm = ui.NewBitmap(pic)
	} else {
		sc.bm.Update(pic)
	}
	sc.shown, sc.ready = sc.ready, -1
	sc.mu.Unlock()
	if created {
		sc.bump()
		if sc.s != nil {
			sc.s.bump()
		}
	}
}

// notifyClip displays the auto-dismissing directional clipboard bubble on this
// screen's pane.
func (sc *screenClient) notifyClip(toRemote bool, text string) {
	var upd func(func())
	if sc.s != nil {
		upd = sc.s.update
	}
	sc.clipNote.show(upd, toRemote, text)
}

// normalizeClipText canonicalizes CRLF to LF so OS clipboard line-ending
// normalization never echoes remote RDP text back as a spurious local change.
func normalizeClipText(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// remoteClipboard supersedes a poll even if its OS read has not returned.
// The protocol reader only stores the newest copy and wakes a worker.
func (sc *screenClient) remoteClipboard(text string) {
	if text == "" {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.closed {
		return
	}
	sc.clipGeneration++
	sc.pendingRemote = text
	sc.clipPoll = false
	if sc.front && !sc.clipBusy {
		sc.clipBusy = true
		go sc.exchangeClipboard(clipboardRead, clipboardWrite)
	}
}

// syncLocalClipboard samples a foreground desktop on the polling goroutine.
// A poll overlapping a read or write can wait until the next tick.
func (sc *screenClient) syncLocalClipboard() {
	sc.mu.Lock()
	if !sc.front || sc.closed || sc.clipBusy {
		sc.mu.Unlock()
		return
	}
	sc.clipBusy, sc.clipPoll = true, true
	sc.mu.Unlock()
	sc.exchangeClipboard(clipboardRead, clipboardWrite)
}

// exchangeClipboard serializes OS calls per client. A refocus checks local
// changes before a copy held behind the tab. A newly arrived foreground copy
// wins over an older read. No screen lock spans OS, hash or network work.
func (sc *screenClient) exchangeClipboard(read func() string, write func(string)) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	defer func() { sc.clipBusy = false }()
	for sc.front && !sc.closed && (sc.clipPoll || sc.pendingRemote != "") {
		gen, poll, remote, last := sc.clipGeneration, sc.clipPoll, sc.pendingRemote, sc.clip
		sc.clipPoll = false
		sc.mu.Unlock()
		var text, norm string
		if poll {
			text = read()
			norm = normalizeClipText(text)
		}
		toRemote := text != "" && norm != last && !isMineClip(text)
		if !toRemote {
			text, norm = remote, normalizeClipText(remote)
		}
		changed := text != "" && norm != last
		current := sc.s == nil || sc.s.running() == sc
		sc.mu.Lock()
		if !current {
			return
		}
		if gen != sc.clipGeneration {
			continue
		}
		sc.pendingRemote = ""
		if !changed {
			continue
		}
		sc.clip = norm
		desk := sc.desk
		sc.mu.Unlock()
		if toRemote {
			if desk == nil || desk.clipboard(text) != nil {
				sc.mu.Lock()
				if !sc.closed {
					sc.clip = last
				}
				continue
			}
			sc.notifyClip(true, text)
		} else {
			sc.notifyClip(false, text)
			write(text)
		}
		sc.mu.Lock()
	}
}

// startClipboardWatch polls the local clipboard periodically while this tab is
// in front so copies made inside Kyokai (e.g. another split pane) or via
// clipboard utilities reach RDP/VNC without requiring an OS focus change.
func (sc *screenClient) startClipboardWatch() {
	if sc.stopClip == nil {
		return
	}
	sc.clipWatchOnce.Do(func() {
		stop := sc.stopClip
		go func() {
			const interval = 450 * time.Millisecond
			t := time.NewTimer(interval)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					sc.syncLocalClipboard()
					// A read that lasted several intervals already sampled the
					// clipboard. Start the next interval after it finishes.
					t.Reset(interval)
				}
			}
		}()
	})
}

// setFront: as the tab comes in front or its window regains focus, this
// computer's clipboard text goes to the other desktop when it changed (or any
// remote clipboard that arrived while behind is applied).
func (sc *screenClient) setFront(on bool) {
	sc.mu.Lock()
	if sc.closed {
		sc.mu.Unlock()
		return
	}
	changed := sc.front != on
	if changed || on && sc.clipBusy && !sc.clipPoll && sc.pendingRemote == "" {
		// A window can regain focus while its pane is still marked front.
		// Retire the slow poll and coalesce all such callbacks into one read.
		sc.clipGeneration++
	}
	if changed && !on {
		sc.pendingRemote = ""
	}
	sc.front = on
	if changed || sc.pendingRemote == "" {
		sc.clipPoll = on
	}
	if on && !sc.clipBusy {
		sc.clipBusy = true
		go sc.exchangeClipboard(clipboardRead, clipboardWrite)
	}
	sc.mu.Unlock()
	if !on {
		sc.stopTyping()
		return
	}
	sc.startClipboardWatch()
}

func (sc *screenClient) grabs() bool { return true }

func (sc *screenClient) keys() ui.Element { return sc.pic }

// scan sends a key the grab took.
func (sc *screenClient) scan(ev core.KeyEvent) {
	k, ok := remoteKeysByScan[ev.Code]
	if !ok {
		k = remoteKey{scan: ev.Code}
	}
	_ = sc.desk.key(k, ev.Down != 0)
}

func (sc *screenClient) close() {
	sc.mu.Lock()
	alreadyClosed := sc.closed
	sc.closed = true
	sc.clipGeneration++
	sc.pendingRemote, sc.clip = "", ""
	stopClip := sc.stopClip
	if sc.resizeTimer != nil {
		sc.resizeTimer.Stop()
		sc.resizeTimer = nil
	}
	snd := sc.sound
	sc.sound = nil
	sc.mu.Unlock()
	sc.stopTyping()
	if !alreadyClosed && stopClip != nil {
		close(stopClip)
	}
	if snd != nil {
		snd.close()
	}
	if sc.desk != nil {
		sc.desk.close()
	}
}

// input passes an event on the picture to the other desktop: the pointer
// and the wheel in its pixels, keys by name and text in Legacy mode (the
// grab takes keys in Map and Translate).
func (sc *screenClient) input(ev remoteEv) bool {
	if ev.kind == evPointerMove || ev.kind == evPointerDown {
		sc.s.app.menuClosed() // a native menu takes the pointer while it is open
	}
	sc.mu.Lock()
	box, fb := sc.box, sc.fb
	grabbed := sc.s.grabMode()
	if fb == nil {
		sc.mu.Unlock()
		return false
	}
	ox, oy, w, h := pictureBox(box, fb.Width, fb.Height)
	if sc.original {
		ox, oy, w, h = 0, 0, max(box.W, 1), max(box.H, 1)
	}
	x := int(min(max((ev.x-ox)/w, 0), 1) * float32(fb.Width-1))
	y := int(min(max((ev.y-oy)/h, 0), 1) * float32(fb.Height-1))
	bits := map[int]uint8{0: 1, 1: 4, 2: 2}[ev.button]
	switch ev.kind {
	case evPointerDown:
		sc.buttons |= bits
	case evPointerUp:
		sc.buttons &^= bits
	}
	buttons := sc.buttons
	reverseScroll := sc.reverseScroll
	sc.mu.Unlock()
	switch ev.kind {
	case evPointerMove, evPointerDown, evPointerUp:
		_ = sc.desk.pointer(x, y, buttons)
		return true
	case evScroll:
		var dx, dy float64
		if ev.precise {
			// Trackpad / smooth scroll: preserve exact DIP deltas.
			dx, dy = float64(ev.dx), float64(ev.dy)
		} else {
			// Discrete mouse wheel: 20 points per wheel notch.
			nx, ny := wheelNotches(ev)
			dx, dy = float64(nx*20), float64(ny*20)
		}
		if reverseScroll {
			dx, dy = -dx, -dy
		}
		_ = sc.desk.scroll(x, y, dx, dy, ev.precise)
		return true
	case evText:
		if ev.text == "" {
			return false
		}
		_ = sc.desk.text(ev.text)
		return true
	case evKeyDown, evKeyUp:
		if grabbed != "" {
			return false
		}
		return sc.legacyKey(ev)
	}
	return false
}

// legacyKey sends a key the toolkit reports by name, with its modifiers
// around it; keys that type go as text unless a shortcut's modifier is held.
func (sc *screenClient) legacyKey(ev remoteEv) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if ev.kind == evKeyUp {
		k, ok := sc.held[ev.key]
		if !ok {
			return false
		}
		delete(sc.held, ev.key)
		_ = sc.desk.key(k, false)
		sc.modifiers(ev.mods, false)
		return true
	}
	name, ok := keyNames[ev.key]
	k, known := remoteKeysByName[name]
	shortcut := ev.mods&(ui.Ctrl|ui.Alt|ui.Super) != 0
	if !ok || !known || typing[ev.key] && !shortcut {
		return false
	}
	sc.modifiers(ev.mods, true)
	sc.held[ev.key] = k
	_ = sc.desk.key(k, true)
	return true
}

// modifiers presses or releases the modifier keys mods holds. Notes: the
// caller holds sc.mu.
func (sc *screenClient) modifiers(mods ui.Modifiers, down bool) {
	for _, m := range []struct {
		on bool
		k  remoteKey
	}{{mods&ui.Shift != 0, keyShift}, {mods&ui.Ctrl != 0, keyCtrl}, {mods&ui.Alt != 0, keyAlt}, {mods&ui.Super != 0, keyMeta}} {
		if m.on {
			_ = sc.desk.key(m.k, down)
		}
	}
}

// ctrlAltDel presses Ctrl+Alt+Del on the other desktop.
func (sc *screenClient) ctrlAltDel() {
	for _, k := range []remoteKey{keyCtrl, keyAlt, keyDel} {
		_ = sc.desk.key(k, true)
	}
	for _, k := range []remoteKey{keyDel, keyAlt, keyCtrl} {
		_ = sc.desk.key(k, false)
	}
}

// stopTyping cancels any active Type the clipboard job on this screen.
func (sc *screenClient) stopTyping() {
	if sc.typer.finish(nil) && sc.s != nil {
		sc.s.update(sc.bump)
	}
}

// typeClipboard types this computer's clipboard text on the other
// desktop as keys would (Actions, Type the clipboard): Remote Desktop by
// scan codes and Unicode key events, VNC by keysyms. Sends in cancellable
// pieces with live progress and a Stop button so long text never overflows
// RDP's input queue or locks out Stop.
// Notes: reserve the job on the main thread before starting the clipboard read.
func (sc *screenClient) typeClipboard(s *serviceTab) {
	sc.mu.Lock()
	if sc.closed || !sc.front || sc.desk == nil {
		sc.mu.Unlock()
		return
	}
	job, desk, read := sc.typer.start(), sc.desk, clipboardRead
	sc.mu.Unlock()
	s.update(sc.bump)
	go func() {
		defer func() {
			if sc.typer.finish(job) {
				s.update(sc.bump)
			}
		}()
		if s.running() != sc || !sc.typer.owns(job) {
			return
		}
		text := read()
		if s.running() != sc || !sc.typer.owns(job) {
			return
		}
		if text == "" {
			s.app.update(func() { s.app.setToast(L.ViewerClipboardNoText(), true) })
			return
		}
		pieces := textPieces(text, screenClipPiece)
		for i, piece := range pieces {
			if s.running() != sc || !sc.typer.owns(job) || desk.text(piece) != nil {
				return
			}
			if (i+1)*100/len(pieces) != i*100/len(pieces) && sc.typer.progress(job, i+1, len(pieces)) {
				s.update(sc.bump)
			}
		}
	}()
}

// grabMode is the keyboard mode the tab's grab takes keys in, "" for none.
func (s *serviceTab) grabMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grabbed
}

// watchScreenGrab keeps the screen's keyboard focus and low-level grab in sync
// with hover, pane pointer state, modal overlays, and keyboard-mode preferences.
func (sc *screenClient) watchScreenGrab(s *serviceTab, img ui.Element, imgHovered *ui.Signal[bool]) {
	if s.app != nil {
		s.app.ensureSigs()
	}
	grabState := func() [5]uint64 {
		var u, p, f, h uint64
		if s.app != nil {
			u = s.app.uiRev.Get()
			p = s.app.prefsRev.Get()
		}
		if w := s.home.Load(); w != nil {
			w.ensureSigs()
			f = w.focusRev.Get()
		}
		if imgHovered.Get() {
			h = 1
		}
		return [5]uint64{u, p, f, h, sc.rev.Get()}
	}
	ui.Watch(grabState, func([5]uint64, [5]uint64) {
		w := s.home.Load()
		inPane := w != nil && w.pointerOver(s)
		covered := s.app.covered()
		pointerKeys(img, inPane, imgHovered.Peek() && w == nil, covered)
		s.syncGrab(inPane && !covered)
	})
	ui.OnCleanup(func() { s.syncGrab(false) })
}

// view is the picture on black, with the toolbar over its top edge.
func (sc *screenClient) view(s *serviceTab) {
	sc.ensureSigs()
	c := ui.Current()
	type screenKey struct {
		bm           *ui.Bitmap
		original     bool
		w, h         int
		dipMilli     int
		disableHiDPI bool
	}
	mode := func() screenKey {
		sc.rev.Get()
		sc.mu.Lock()
		defer sc.mu.Unlock()
		var w, h int
		if sc.fb != nil {
			w, h = sc.fb.Width, sc.fb.Height
		}
		dip := max(sc.dipScale, 1)
		return screenKey{
			bm:           sc.bm,
			original:     sc.original,
			w:            w,
			h:            h,
			dipMilli:     int(math.Round(float64(dip) * 1000)),
			disableHiDPI: sc.disableHiDPI,
		}
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Hex("#000000"))).Children(func() {
		stage := ui.Column().Key("screen-stage").Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0))
		stageSize := stage.Size()
		stage.Draw(func(p *ui.Painter, r ui.Rect) {
			sc.observeStage(r, p.Scale())
		})
		stage.Children(func() {
			ui.DynamicOn(mode, func(st screenKey) {
				switch {
				case st.bm == nil:
					s.syncGrab(false)
					ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						busyMarkIn(L.ViewerWaiting(), busySizeLarge, style.Hex("#ffffff"))
					})
				case st.original:
					w, h := originalDisplayPoints(st.w, st.h, float32(st.dipMilli)/1000, st.disableHiDPI)
					scroll := ui.ScrollView().Style(style.Overflow(style.ScrollBoth), style.Grow(1), style.MinWidth(0), style.Width(style.Fill)).Key("screen-scroll")
					scrollSize := scroll.Size()
					scroll.Children(func() {
						ui.Column().Style(
							style.MinWidth(func() float32 { return scrollSize.Get().Width }),
							style.MinHeight(func() float32 { return scrollSize.Get().Height }),
							style.Align(style.Center), style.Justify(style.Center),
						).Children(func() {
							imgHovered := ui.NewSignal(false)
							img := ui.Image(st.bm).Key("screen").Style(style.Width(w), style.Height(h), style.NoShrink(true)).
								OnHover(imgHovered.Set).Ref(&sc.pic).
								DrawOver(func(p *ui.Painter, _ ui.Rect) {
									sc.observeScale(p.Scale())
								})
							bindRemoteInput(img, sc.input)
							imgSize := img.Size()
							ui.Watch(func() [3]ui.Size {
								return [3]ui.Size{imgSize.Get(), scrollSize.Get(), c.Size().Get()}
							}, func([3]ui.Size, [3]ui.Size) {
								sc.setBox(img.LayoutBounds())
							})
							sc.watchScreenGrab(s, img, imgHovered)
						})
					})
				default:
					// The controller's input method stays off in the remote
					// screen, as in a desktop viewer's picture.
					imgHovered := ui.NewSignal(false)
					img := ui.Image(st.bm).Fit(ui.Contain).Key("screen").Style(style.Grow(1), style.Width(style.Fill)).
						OnHover(imgHovered.Set).Ref(&sc.pic).
						DrawOver(func(p *ui.Painter, _ ui.Rect) {
							sc.observeScale(p.Scale())
						})
					bindRemoteInput(img, sc.input)
					imgSize := img.Size()
					ui.Watch(func() [2]ui.Size {
						return [2]ui.Size{imgSize.Get(), c.Size().Get()}
					}, func([2]ui.Size, [2]ui.Size) {
						sc.setBox(img.LayoutBounds())
					})
					sc.watchScreenGrab(s, img, imgHovered)
				}
			})
			sc.cursorOverlay()
			sc.toolbar(s, stageSize)
			sc.hudOverlay(s)
			sc.clipNote.view()
			sc.typer.view("screen-typing", sc.rev, sc.stopTyping)
		})
	})
}

// hudOverlay shows the live protocol/codec/FPS/RTT/decode Debug HUD pill when
// enabled in Display settings.
func (sc *screenClient) hudOverlay(s *serviceTab) {
	tick := ui.NewSignal(uint64(0))
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				sc.mu.Lock()
				on := sc.showHUD
				sc.mu.Unlock()
				if on && s != nil {
					s.update(func() { bumpSignal(tick) })
				}
			}
		}
	}()
	ui.OnCleanup(func() { close(stop) })
	ui.DynamicOn(func() string {
		sc.rev.Get()
		tick.Get()
		sc.mu.Lock()
		on := sc.showHUD
		sc.mu.Unlock()
		if !on {
			return ""
		}
		return sc.hudText()
	}, func(line string) {
		if line == "" {
			return
		}
		if s != nil {
			s.ensureSigs()
		}
		ui.Row().Key("screen-hud").Style(
			style.Position(style.Absolute),
			style.Top(func() float32 {
				if s != nil && (s.inHeadSig.Get() || inTab(s)) {
					return barTop
				}
				return barTop + 36
			}),
			style.Left(12),
			style.Padding(4, 8),
			style.Radius(6),
			style.Background(style.RGBA(0, 0, 0, 0.72)),
		).PassThrough(true).Children(func() {
			ui.Text(line).Style(style.FontSize(sizeSmall), style.TextColor(style.Hex("#ffffff")))
		})
	})
}

// originalDisplayPoints converts remote framebuffer pixels into logical points
// for Original size mode: 1:1 physical Retina pixels when HiDPI is enabled, or
// 1 logical point per pixel when HiDPI is disabled.
func originalDisplayPoints(w, h int, dipScale float32, disableHiDPI bool) (float32, float32) {
	if !disableHiDPI && dipScale > 1 {
		return float32(w) / dipScale, float32(h) / dipScale
	}
	return float32(w), float32(h)
}

// observeStage records the stage's logical bounds and controller DPI scale
// factor during paint (including before the first bitmap arrives and when a
// window moves between displays with different DPI).
func (sc *screenClient) observeStage(r ui.Rect, scale float32) {
	if scale <= 0 {
		scale = 1
	}
	sc.mu.Lock()
	scaleChanged := math.Abs(float64(sc.dipScale-scale)) > 0.01
	boxChanged := math.Abs(float64(sc.stageBox.W-r.W)) >= 1 || math.Abs(float64(sc.stageBox.H-r.H)) >= 1
	if scaleChanged {
		sc.dipScale = scale
	}
	if r.W > 0 && r.H > 0 {
		sc.stageBox = r
	}
	orig := sc.original
	sc.mu.Unlock()
	if scaleChanged && orig && sc.s != nil {
		sc.s.update(sc.bump)
	}
	if scaleChanged || boxChanged {
		sc.scheduleDisplaySync(false)
	}
}

// observeScale updates the controller DPI scale factor when painted on the
// picture element.
func (sc *screenClient) observeScale(scale float32) {
	if scale <= 0 {
		return
	}
	sc.mu.Lock()
	changed := math.Abs(float64(sc.dipScale-scale)) > 0.01
	if changed {
		sc.dipScale = scale
	}
	orig := sc.original
	sc.mu.Unlock()
	if changed {
		if orig && sc.s != nil {
			sc.s.update(sc.bump)
		}
		sc.scheduleDisplaySync(false)
	}
}

// setBox keeps where the picture is, for input hit-testing.
// Notes: observeStage owns sc.stageBox so image layout bounds never trigger a
// resize feedback loop.
func (sc *screenClient) setBox(box ui.Rect) {
	sc.mu.Lock()
	sc.box = box
	sc.mu.Unlock()
}

// cursorOverlay renders the remote cursor bitmap as a decoupled GPU-composited
// overlay so pointer movement never copies or uploads the remote framebuffer.
func (sc *screenClient) cursorOverlay() {
	sc.ensureSigs()
	ui.Dynamic(func() {
		sc.cursorSig.Get()
		sc.rev.Get()
		sc.mu.Lock()
		bm, cur := sc.cursorBM, sc.cursor
		cx, cy, known := sc.cursorX, sc.cursorY, sc.cursorKnown
		box, fb, orig := sc.box, sc.fb, sc.original
		sc.mu.Unlock()
		if bm == nil || cur == nil || !known || fb == nil || fb.Width <= 0 || fb.Height <= 0 || box.W <= 0 || box.H <= 0 {
			return
		}
		ox, oy, w, h := pictureBox(box, fb.Width, fb.Height)
		if orig {
			ox, oy, w, h = 0, 0, box.W, box.H
		}
		sx := w / float32(fb.Width)
		sy := h / float32(fb.Height)
		left := ox + float32(cx-cur.HotspotX)*sx
		top := oy + float32(cy-cur.HotspotY)*sy
		cw := max(float32(cur.Width)*sx, 1)
		ch := max(float32(cur.Height)*sy, 1)
		ui.Image(bm).Key("screen-cursor").PassThrough(true).Style(
			style.Position(style.Absolute),
			style.Left(left), style.Top(top),
			style.Width(cw), style.Height(ch),
		)
	})
}

// scheduleDisplaySync sends (immediately or after a 250 ms debounce) the
// current Retina-aware DisplayConfig to the remote desktop when it changed.
func (sc *screenClient) scheduleDisplaySync(immediate bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.desk == nil {
		return
	}
	box := sc.stageBox
	if box.W <= 0 || box.H <= 0 {
		box = sc.box
	}
	cfg, ok := computeDisplayConfig(box.W, box.H, sc.dipScale, sc.dynamicResize && !sc.original, sc.resolution, sc.scalePref, sc.disableHiDPI)
	if !ok || cfg == sc.lastReq {
		return
	}
	sc.lastReq = cfg
	if sc.resizeTimer != nil {
		sc.resizeTimer.Stop()
		sc.resizeTimer = nil
	}
	desk := sc.desk
	if immediate {
		go func() { _ = desk.setDisplay(cfg) }()
		return
	}
	sc.resizeTimer = time.AfterFunc(250*time.Millisecond, func() {
		_ = desk.setDisplay(cfg)
	})
}

// applyScaleNow sends an immediate display scale update even in Fit/Original
// mode when no fixed preset is chosen, using the current framebuffer size.
func (sc *screenClient) applyScaleNow() {
	sc.mu.Lock()
	if sc.desk == nil {
		sc.mu.Unlock()
		return
	}
	if sc.dynamicResize && !sc.original || sc.resolution != "" {
		sc.mu.Unlock()
		sc.scheduleDisplaySync(true)
		return
	}
	fb := sc.fb
	dip := max(float64(sc.dipScale), 1.0)
	if sc.disableHiDPI {
		dip = 1.0
	}
	scalePref := sc.scalePref
	desk := sc.desk
	sc.mu.Unlock()
	if fb == nil || fb.Width <= 0 || fb.Height <= 0 {
		return
	}
	scale := remotedesk.SnapScaleFromFactor(dip)
	auto := true
	if scalePref > 0 {
		scale = remotedesk.SnapScale(scalePref)
		auto = false
	}
	cfg := remotedesk.DisplayConfig{Width: fb.Width, Height: fb.Height, Scale: scale, AutoScale: auto}
	sc.mu.Lock()
	sc.lastReq = cfg
	sc.mu.Unlock()
	go func() { _ = desk.setDisplay(cfg) }()
}

// hudText formats one concise diagnostic line for the Debug HUD overlay.
func (sc *screenClient) hudText() string {
	if sc.desk == nil {
		return ""
	}
	st := sc.desk.stats()
	hw := "SW"
	if st.HardwareAccelerated {
		hw = "HW"
	}
	rtt := "--"
	if st.RTTKnown {
		rtt = fmt.Sprintf("%dms", st.RTT.Milliseconds())
	}
	sizeStr := fmt.Sprintf("%dx%d", st.Width, st.Height)
	if st.Scale > 0 {
		sizeStr = fmt.Sprintf("%dx%d @ %d%%", st.Width, st.Height, st.Scale)
	}
	return fmt.Sprintf("%s · %s (%s) · %s · %.1f fps · %.0f kbps · RTT %s · dec %.1fms · drop %d",
		st.Protocol, st.Codec, hw, sizeStr, st.FPS, st.BitrateKbps, rtt, st.DecodeMS, st.FramesDropped)
}

// headBar renders the RDP/VNC toolbar in the pane's header without the grip or
// fold toggle (which only the floating toolbar carries); its width is tracked
// by viewerWindow.measureHeadBar.
func (sc *screenClient) headBar(s *serviceTab) {
	sc.ensureSigs()
	s.ensureSigs()
	ui.Row().Key("screen-head-bar").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(barToolGap)).Children(func() {
		ui.Toolbar(func() { sc.barControls(s) }).Label(L.ViewerToolbar()).Style(style.NoShrink(true), style.Padding(0))
		sessionMenu(s.app, s, false)
	})
}

// toolbar is the tab's floating controls over the picture's top edge (hidden
// while docked in the pane header): draggable horizontally along the top edge
// (shared Prefs.ToolbarAt), foldable to a compact handle (ServiceViewerPrefs.Folded),
// and overflowing cleanly when the pane is narrow.
func (sc *screenClient) toolbar(s *serviceTab, stageSize ui.Reader[ui.Size]) {
	sc.ensureSigs()
	s.ensureSigs()
	barWSig := ui.NewSignal(sc.barW)
	dragging := ui.NewSignal(false)
	type barGeom struct {
		sw, bw float32
		folded bool
	}
	barKey := func() barGeom {
		sc.rev.Get()
		sc.mu.Lock()
		folded := sc.folded
		sc.mu.Unlock()
		return barGeom{sw: stageSize.Get().Width, bw: barWSig.Get(), folded: folded}
	}
	ui.Watch(barKey, func(g, _ barGeom) {
		if dragging.Peek() {
			return
		}
		at := float32(0)
		if s.app != nil {
			at = s.app.toolbarAt()
		}
		free := max(g.sw-g.bw-2*barMargin, 0)
		sc.barOffSig.Set(ui.Point{X: at * free})
	})
	ui.Show(func() bool { return !s.inHeadSig.Get() && !inTab(s) }, func() {
		ui.Row().Key("screen-bar-lane").Style(style.Position(style.Absolute), style.Top(barTop), style.Left(0), style.Right(0), style.Justify(style.Center)).PassThrough(true).Children(func() {
			ui.DynamicOn(barKey, func(g barGeom) {
				stageW, barW, folded := g.sw, g.bw, g.folded
				free := max(stageW-barW-2*barMargin, 0)
				barEl := ui.Row().Key("screen-bar").Style(
					style.Align(style.Center), style.Gap(2), style.Padding(2, 6), style.Radius(barRadius),
					style.Background(style.Palette.Surface),
					style.BorderWidth(1), style.BorderColor(style.Palette.Border),
					style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 10, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
					style.MaxWidth(max(stageW-2*barMargin, 0)),
				).Draggable(sc.barOffSig, ui.DraggableOptions{
					Axis:     style.Horizontal,
					Bounds:   &ui.Rect{X: -free / 2, W: free},
					Rigid:    true,
					Dragging: dragging,
					OnSettle: func(pt ui.Point) {
						if free > 0 && s.app != nil {
							s.app.setToolbarAt(min(max(pt.X/free, -0.5), 0.5))
						}
					},
				})
				sz := barEl.Size()
				ui.Watch(sz.Get, func(s2 ui.Size, _ ui.Size) {
					if s2.Width > 0 && s2.Width != sc.barW {
						sc.barW = s2.Width
						barWSig.Set(s2.Width)
						if sc.headW == 0 {
							s.headWSig.Set(s2.Width)
						}
					}
				})
				barEl.Children(func() {
					ui.Icon(barGrip).Style(style.Width(barIconSize), style.Height(barIconSize), style.TextColor(style.Palette.TextMuted), style.Cursor(style.CursorGrab)).Tooltip(L.ViewerMoveBar())
					if !folded {
						ui.Toolbar(func() { sc.barControls(s) }).Label(L.ViewerToolbar()).Style(style.Shrink(1), style.MinWidth(0), style.Padding(0))
						sessionMenu(s.app, s, false)
						flatButton("screen-bar-fold", barFold, L.ViewerHideBar()).OnClick(func() {
							sc.fold(true)
						})
						return
					}
					sessionMenu(s.app, s, true)
					flatButton("screen-bar-fold", barUnfold, L.ViewerShowBar()).OnClick(func() {
						sc.fold(false)
					})
				})
			})
		})
	})
}

// barControls renders the RDP/VNC toolbar items inside either the floating bar
// or the pane header.
func (sc *screenClient) barControls(s *serviceTab) {
	back := func() {
		s.app.menuClosed()
		if sc.pic.Valid() {
			sc.pic.Focus()
		}
	}
	barMenu(s.app, "screen-display", barDisplay, L.ViewerDisplay(), func(m *ui.Menu) {
		sc.mu.Lock()
		original, dynamic, showHUD, muted := sc.original, sc.dynamicResize, sc.showHUD, sc.soundMuted
		resolution, scalePref, disableHiDPI := sc.resolution, sc.scalePref, sc.disableHiDPI
		curQuality, curVol := sc.quality, sc.volume
		displays := sc.displays
		sc.mu.Unlock()
		if curVol <= 0 && !muted {
			curVol = 100
		}
		m.Item(L.ViewerFit()).Checked(!original && !dynamic).OnClick(func() {
			sc.mu.Lock()
			sc.original, sc.dynamicResize = false, false
			sc.mu.Unlock()
			sc.saveServicePrefs()
			sc.bump()
			back()
		})
		m.Item(L.ViewerOriginal()).Checked(original).OnClick(func() {
			sc.mu.Lock()
			sc.original, sc.dynamicResize = true, false
			sc.mu.Unlock()
			sc.saveServicePrefs()
			sc.bump()
			back()
		})
		m.Item(L.ViewerDynamicResize()).Checked(!original && dynamic).OnClick(func() {
			sc.mu.Lock()
			sc.original, sc.dynamicResize, sc.resolution = false, true, ""
			sc.mu.Unlock()
			sc.saveServicePrefs()
			sc.scheduleDisplaySync(true)
			sc.bump()
			back()
		})
		m.Separator()
		m.Item(L.ViewerHiDPI()).Checked(!disableHiDPI).OnClick(func() {
			sc.mu.Lock()
			sc.disableHiDPI = !sc.disableHiDPI
			sc.mu.Unlock()
			sc.saveServicePrefs()
			sc.applyScaleNow()
			sc.bump()
			back()
		})
		m.Submenu(L.ViewerScale(), func(sm *ui.Menu) {
			for _, pct := range remoteScales {
				p := pct
				label := L.ViewerScaleAuto()
				if p > 0 {
					label = strconv.Itoa(p) + "%"
				}
				sm.Item(label).Checked(scalePref == p).OnClick(func() {
					sc.mu.Lock()
					sc.scalePref = p
					sc.mu.Unlock()
					sc.saveServicePrefs()
					sc.applyScaleNow()
					back()
				})
			}
		})
		m.Submenu(L.ViewerResolution(), func(rm *ui.Menu) {
			rm.Item(L.ViewerDynamicResize()).Checked(!original && dynamic && resolution == "").OnClick(func() {
				sc.mu.Lock()
				sc.original, sc.dynamicResize, sc.resolution = false, true, ""
				sc.mu.Unlock()
				sc.saveServicePrefs()
				sc.scheduleDisplaySync(true)
				sc.bump()
				back()
			})
			rm.Item(L.ViewerResolutionDefault()).Checked(!dynamic && resolution == "").OnClick(func() {
				sc.mu.Lock()
				sc.dynamicResize, sc.resolution = false, ""
				sc.mu.Unlock()
				sc.saveServicePrefs()
				sc.bump()
				back()
			})
			rm.Separator()
			for _, spec := range remoteResolutions {
				res := spec
				rm.Item(formatResolution(res)).Checked(!original && !dynamic && resolution == res).OnClick(func() {
					sc.mu.Lock()
					sc.original, sc.dynamicResize, sc.resolution = false, false, res
					sc.mu.Unlock()
					sc.saveServicePrefs()
					sc.scheduleDisplaySync(true)
					sc.bump()
					back()
				})
			}
		})
		if len(displays) > 1 {
			m.Separator()
			for i, d := range displays {
				idx := i
				m.Item(L.ViewerDisplayN(strconv.Itoa(i + 1))).Checked(d.Active).OnClick(func() {
					if sc.desk != nil {
						go func() { _ = sc.desk.selectDisplay(idx) }()
					}
					back()
				})
			}
		}
		m.Separator()
		sc.mu.Lock()
		revScroll := sc.reverseScroll
		sc.mu.Unlock()
		m.Submenu(L.ViewerScrollDirection(), func(sm *ui.Menu) {
			sm.Item(L.ViewerScrollStandard()).Checked(!revScroll).OnClick(func() {
				sc.mu.Lock()
				sc.reverseScroll = false
				sc.mu.Unlock()
				sc.saveServicePrefs()
				back()
			})
			sm.Item(L.ViewerScrollReverse()).Checked(revScroll).OnClick(func() {
				sc.mu.Lock()
				sc.reverseScroll = true
				sc.mu.Unlock()
				sc.saveServicePrefs()
				back()
			})
		})
		m.Submenu(L.MobileQuality(), func(qm *ui.Menu) {
			type qOpt struct {
				q     remotedesk.Quality
				label string
			}
			opts := []qOpt{
				{remotedesk.QualityAuto, L.QualityAuto()},
				{remotedesk.QualityLow, L.QualityLow()},
				{remotedesk.QualityBalanced, L.QualityBalanced()},
				{remotedesk.QualityHigh, L.QualityHigh()},
				{remotedesk.QualityUltra, L.QualityUltra()},
				{remotedesk.QualityLossless, L.QualityLossless()},
			}
			for _, o := range opts {
				opt := o
				qm.Item(opt.label).Checked(curQuality == opt.q).OnClick(func() {
					sc.mu.Lock()
					sc.quality = opt.q
					desk := sc.desk
					sc.mu.Unlock()
					sc.saveServicePrefs()
					if desk != nil {
						go func() { _ = desk.setQuality(opt.q) }()
					}
					sc.bump()
					back()
				})
			}
		})
		sv := s.app.serviceViewerPrefs(s.device, s.service)
		m.Item(L.ViewerHardwareCodec()).Checked(!sv.DisableHardwareCodec).OnClick(func() {
			sv.DisableHardwareCodec = !sv.DisableHardwareCodec
			s.app.setServiceViewerPrefs(s.device, s.service, sv)
			back()
		})
		m.Submenu(L.ViewerVolume(), func(vm *ui.Menu) {
			vm.Item(L.ViewerVolumeMute()).Checked(muted).OnClick(func() {
				sc.mu.Lock()
				sc.soundMuted = !sc.soundMuted
				if sc.soundMuted && sc.sound != nil {
					snd := sc.sound
					sc.sound = nil
					go snd.close()
				}
				sc.mu.Unlock()
				sc.saveServicePrefs()
				sc.bump()
				back()
			})
			vm.Separator()
			for _, pct := range []int{100, 75, 50, 25} {
				p := pct
				vm.Item(strconv.Itoa(p) + "%").Checked(!muted && curVol == p).OnClick(func() {
					sc.mu.Lock()
					sc.soundMuted = false
					sc.volume = p
					snd := sc.sound
					sc.mu.Unlock()
					if snd != nil {
						snd.setVolume(float64(p) / 100.0)
					}
					sc.saveServicePrefs()
					sc.bump()
					back()
				})
			}
		})
		m.Item(L.ViewerDebugHUD()).Checked(showHUD).OnClick(func() {
			sc.mu.Lock()
			sc.showHUD = !sc.showHUD
			sc.mu.Unlock()
			sc.saveServicePrefs()
			sc.bump()
			back()
		})
	})
	if grabsKeyboard {
		barMenu(s.app, "screen-keyboard", barKeyboard, L.ViewerKeyboard(), func(m *ui.Menu) {
			mode := s.app.keyboardMode()
			for i, label := range []string{L.ViewerKeyboardMap(), L.ViewerKeyboardTranslate(), L.ViewerKeyboardLegacy()} {
				m.Item(label).Checked(keyboardModes[i] == mode).OnClick(func() {
					s.app.setKeyboardMode(keyboardModes[i])
					back()
				})
			}
		}).Style(style.MarginLeft(tabCtlGap))
	}
	barMenu(s.app, "screen-actions", barActions, L.ViewerActions(), func(m *ui.Menu) {
		m.Item(L.ViewerTypeClipboard()).OnClick(func() {
			sc.typeClipboard(s)
			back()
		})
		m.Item(L.ViewerCtrlAltDel()).OnClick(func() {
			go sc.ctrlAltDel()
			back()
		})
	})
	if w := s.tabWindow(); w != nil {
		w.ensureSigs()
		ui.DynamicOn(func() bool {
			w.rev.Get()
			return w.fullScreen()
		}, func(full bool) {
			icon, label := barFullScreen, L.ViewerFullScreen()
			if full {
				icon, label = barExitFullScreen, L.ViewerExitFullScreen()
			}
			barButton("screen-full-screen", icon, label).OnClick(func() {
				w.win.SetFullScreen(!full)
				back()
			})
		})
	}
}
