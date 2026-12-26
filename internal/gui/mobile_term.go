package gui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// miniTerm is a lightweight ANSI/VT100 terminal screen buffer used on mobile
// platforms where libghostty-vt is not bundled yet, providing clean interactive
// SSH terminal sessions with scrollback, colors and cursor navigation.
type miniTerm struct {
	mu      sync.Mutex
	cols    int
	rows    int
	curX    int
	curY    int
	grid    [][]rune
	scroll  [][]rune
	parser  int // 0 plain, 1 ESC, 2 CSI, 3 OSC, 4 OSC-ESC
	csi     string
	osc     string
	utf8Buf []byte
	altGrid [][]rune
	altX    int
	altY    int
	inAlt   bool
	onTitle func(string)
	redraw  func()
}

func newMiniTerm(cols, rows int, onTitle func(string), redraw func()) *miniTerm {
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	m := &miniTerm{cols: cols, rows: rows, onTitle: onTitle, redraw: redraw}
	m.grid = makeGrid(cols, rows)
	return m
}

func makeGrid(cols, rows int) [][]rune {
	g := make([][]rune, rows)
	for y := range rows {
		row := make([]rune, cols)
		for x := range cols {
			row[x] = ' '
		}
		g[y] = row
	}
	return g
}

func (m *miniTerm) Resize(cols, rows int) (changed bool) {
	if cols < 20 {
		cols = 20
	}
	if rows < 6 {
		rows = 6
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cols == m.cols && rows == m.rows {
		return false
	}
	next := makeGrid(cols, rows)
	for y := 0; y < min(rows, m.rows); y++ {
		copy(next[y][:min(cols, m.cols)], m.grid[y][:min(cols, m.cols)])
	}
	m.cols, m.rows = cols, rows
	m.grid = next
	if m.curX >= cols {
		m.curX = cols - 1
	}
	if m.curY >= rows {
		m.curY = rows - 1
	}
	return true
}

func (m *miniTerm) Feed(data []byte) {
	var title string
	m.mu.Lock()
	m.utf8Buf = append(m.utf8Buf, data...)
	for len(m.utf8Buf) > 0 {
		if m.utf8Buf[0] < 0x80 {
			ch := rune(m.utf8Buf[0])
			m.utf8Buf = m.utf8Buf[1:]
			if t := m.stepLocked(ch); t != "" {
				title = t
			}
			continue
		}
		if !utf8.FullRune(m.utf8Buf) {
			break
		}
		r, n := utf8.DecodeRune(m.utf8Buf)
		m.utf8Buf = m.utf8Buf[n:]
		if t := m.stepLocked(r); t != "" {
			title = t
		}
	}
	m.mu.Unlock()
	if title != "" && m.onTitle != nil {
		m.onTitle(title)
	}
	if m.redraw != nil {
		m.redraw()
	}
}

func (m *miniTerm) stepLocked(ch rune) string {
	switch m.parser {
	case 1: // ESC
		switch ch {
		case '[':
			m.parser = 2
			m.csi = ""
		case ']':
			m.parser = 3
			m.osc = ""
		case 'c':
			m.grid = makeGrid(m.cols, m.rows)
			m.curX, m.curY = 0, 0
			m.parser = 0
		default:
			m.parser = 0
		}
		return ""
	case 2: // CSI
		if ch >= 0x40 && ch <= 0x7E {
			m.execCSILocked(m.csi, ch)
			m.parser = 0
		} else if len(m.csi) < 64 {
			m.csi += string(ch)
		} else {
			m.parser = 0
		}
		return ""
	case 3: // OSC
		if ch == 0x07 {
			m.parser = 0
			return m.parseOSCLocked(m.osc)
		}
		if ch == 0x1B {
			m.parser = 4
			return ""
		}
		if len(m.osc) < 256 {
			m.osc += string(ch)
		}
		return ""
	case 4: // OSC + ESC
		m.parser = 0
		if ch == '\\' {
			return m.parseOSCLocked(m.osc)
		}
		return ""
	}

	switch ch {
	case 0x1B:
		m.parser = 1
	case '\r':
		m.curX = 0
	case '\n':
		m.lineFeedLocked()
	case '\b':
		if m.curX > 0 {
			m.curX--
		}
	case '\t':
		m.curX = min((m.curX/8+1)*8, m.cols-1)
	default:
		if ch >= 0x20 {
			if m.curX >= m.cols {
				m.curX = 0
				m.lineFeedLocked()
			}
			m.grid[m.curY][m.curX] = ch
			m.curX++
		}
	}
	return ""
}

func (m *miniTerm) lineFeedLocked() {
	if m.curY+1 < m.rows {
		m.curY++
		return
	}
	if !m.inAlt {
		saved := make([]rune, m.cols)
		copy(saved, m.grid[0])
		m.scroll = append(m.scroll, saved)
		if len(m.scroll) > 500 {
			m.scroll = m.scroll[len(m.scroll)-500:]
		}
	}
	copy(m.grid[0:], m.grid[1:])
	blank := make([]rune, m.cols)
	for i := range blank {
		blank[i] = ' '
	}
	m.grid[m.rows-1] = blank
}

func (m *miniTerm) parseOSCLocked(osc string) string {
	if strings.HasPrefix(osc, "0;") || strings.HasPrefix(osc, "2;") {
		return cleanTitle(osc[2:], sshTitleMax)
	}
	return ""
}

func parseCSIParams(s string) []int {
	s = strings.TrimLeft(s, "?><=")
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ";")
	out := make([]int, len(parts))
	for i, p := range parts {
		var v int
		_, _ = fmt.Sscanf(p, "%d", &v)
		out[i] = v
	}
	return out
}

func paramAt(p []int, i, def int) int {
	if i < len(p) && p[i] > 0 {
		return p[i]
	}
	return def
}

func (m *miniTerm) execCSILocked(params string, final rune) {
	priv := strings.HasPrefix(params, "?")
	nums := parseCSIParams(params)
	switch final {
	case 'A':
		m.curY = max(0, m.curY-paramAt(nums, 0, 1))
	case 'B':
		m.curY = min(m.rows-1, m.curY+paramAt(nums, 0, 1))
	case 'C':
		m.curX = min(m.cols-1, m.curX+paramAt(nums, 0, 1))
	case 'D':
		m.curX = max(0, m.curX-paramAt(nums, 0, 1))
	case 'G':
		m.curX = min(max(paramAt(nums, 0, 1)-1, 0), m.cols-1)
	case 'H', 'f':
		r := min(max(paramAt(nums, 0, 1)-1, 0), m.rows-1)
		c := min(max(paramAt(nums, 1, 1)-1, 0), m.cols-1)
		m.curY, m.curX = r, c
	case 'J':
		mode := 0
		if len(nums) > 0 {
			mode = nums[0]
		}
		switch mode {
		case 0:
			for x := m.curX; x < m.cols; x++ {
				m.grid[m.curY][x] = ' '
			}
			for y := m.curY + 1; y < m.rows; y++ {
				for x := 0; x < m.cols; x++ {
					m.grid[y][x] = ' '
				}
			}
		case 1:
			for y := 0; y < m.curY; y++ {
				for x := 0; x < m.cols; x++ {
					m.grid[y][x] = ' '
				}
			}
			for x := 0; x <= min(m.curX, m.cols-1); x++ {
				m.grid[m.curY][x] = ' '
			}
		case 2, 3:
			m.grid = makeGrid(m.cols, m.rows)
			if mode == 3 {
				m.scroll = nil
			}
		}
	case 'K':
		mode := 0
		if len(nums) > 0 {
			mode = nums[0]
		}
		switch mode {
		case 0:
			for x := m.curX; x < m.cols; x++ {
				m.grid[m.curY][x] = ' '
			}
		case 1:
			for x := 0; x <= min(m.curX, m.cols-1); x++ {
				m.grid[m.curY][x] = ' '
			}
		case 2:
			for x := 0; x < m.cols; x++ {
				m.grid[m.curY][x] = ' '
			}
		}
	case 'P':
		n := paramAt(nums, 0, 1)
		row := m.grid[m.curY]
		if m.curX < m.cols {
			end := min(m.curX+n, m.cols)
			copy(row[m.curX:], row[end:])
			for x := m.cols - (end - m.curX); x < m.cols; x++ {
				row[x] = ' '
			}
		}
	case 'h':
		if priv && (paramAt(nums, 0, 0) == 1049 || paramAt(nums, 0, 0) == 47) && !m.inAlt {
			m.inAlt = true
			m.altGrid, m.altX, m.altY = m.grid, m.curX, m.curY
			m.grid = makeGrid(m.cols, m.rows)
			m.curX, m.curY = 0, 0
		}
	case 'l':
		if priv && (paramAt(nums, 0, 0) == 1049 || paramAt(nums, 0, 0) == 47) && m.inAlt {
			m.inAlt = false
			if m.altGrid != nil {
				m.grid, m.curX, m.curY = m.altGrid, m.altX, m.altY
				m.altGrid = nil
			}
		}
	}
}

func (m *miniTerm) Lines() ([]string, int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	total := len(m.scroll) + m.rows
	out := make([]string, 0, total)
	for _, r := range m.scroll {
		out = append(out, strings.TrimRight(string(r), " "))
	}
	for y, r := range m.grid {
		line := r
		if y == m.curY && m.curX >= 0 && m.curX < len(r) {
			cp := make([]rune, len(r))
			copy(cp, r)
			if cp[m.curX] == ' ' {
				cp[m.curX] = '▋'
			}
			line = cp
		}
		out = append(out, strings.TrimRight(string(line), " "))
	}
	return out, m.cols, m.rows
}

// mobileTermSession manages an SSH shell + SFTP/SCP session on Android.
type mobileTermSession struct {
	app            *App
	device         string
	name           string
	address        string
	conn           *sshTerm
	dialCancel     context.CancelFunc
	dialGeneration uint64
	term           *miniTerm
	ctrl           bool
	alt            bool
	input          string
	files          *remoteFiles
	filesOn        bool
	panel          filesPanel
	state          string // "connecting", "form", "hostkey", "connected", "ended"
	errNote        string
	changed        string
	trust          string
	form           credForm
	mu             sync.Mutex
	sigOnce        sync.Once
	rev            *ui.Signal[uint64]
	filesRev       *ui.Signal[uint64]
	inputSig       *ui.Signal[string]
	outScroll      *ui.ScrollState
}

// live excludes idle credential prompts and ended terminals from power demand.
func (s *mobileTermSession) live() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == "connecting" || s.state == "connected"
}

// ensureSigs initializes the reactive signals for this mobile SSH session.
func (s *mobileTermSession) ensureSigs() {
	s.sigOnce.Do(func() {
		s.rev = ui.NewSignal[uint64](0)
		s.filesRev = ui.NewSignal[uint64](0)
		s.inputSig = ui.NewSignal(s.input)
		s.outScroll = ui.NewScrollState()
	})
}

// bump notifies reactive views observing this mobile SSH session.
func (s *mobileTermSession) bump() {
	if s == nil {
		return
	}
	s.ensureSigs()
	bumpSignal(s.rev)
}

// bumpFiles notifies the SFTP files view without tying it to raw terminal output.
func (s *mobileTermSession) bumpFiles() {
	if s == nil {
		return
	}
	s.ensureSigs()
	bumpSignal(s.filesRev)
}

func (s *mobileTermSession) writeBytes(b []byte) {
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		_, _ = conn.Write(b)
	}
}

func (s *mobileTermSession) sendText(txt string) {
	if txt == "" {
		return
	}
	if len(txt) == 1 && (s.ctrl || s.alt) {
		ch := txt[0]
		var out []byte
		if s.alt {
			out = append(out, 0x1B)
		}
		if s.ctrl {
			if ch >= 'a' && ch <= 'z' {
				ch = ch - 'a' + 1
			} else if ch >= 'A' && ch <= 'Z' {
				ch = ch - 'A' + 1
			}
		}
		out = append(out, ch)
		s.ctrl, s.alt = false, false
		s.bump()
		s.writeBytes(out)
		return
	}
	s.writeBytes([]byte(txt))
}

func (s *mobileTermSession) sendSpecial(seq string) {
	mygo.Haptics.Selection()
	if s.alt {
		seq = "\x1b" + seq
	}
	hadMod := s.ctrl || s.alt
	s.ctrl, s.alt = false, false
	if hadMod {
		s.bump()
	}
	s.writeBytes([]byte(seq))
}

func (s *mobileTermSession) viewExtraBar(key string) {
	s.ensureSigs()
	extra := func(id, label string, active func() bool, tap func()) {
		b := ui.ButtonBase().Key(key+"-ex-"+id).Style(
			style.MinWidth(44), style.Height(38), style.Padding(0, 10, 0, 10), style.Radius(8),
			style.Background(func() style.Color {
				if active != nil {
					s.rev.Get()
					if active() {
						return style.Palette.Accent
					}
				}
				return style.Palette.SurfaceHover
			}),
			style.Align(style.Center), style.Justify(style.Center),
		).Label(label)
		b.Children(func() {
			ui.Text(label).Style(
				style.FontSize(13), style.FontWeight(600),
				style.TextColor(func() style.Color {
					if active != nil {
						s.rev.Get()
						if active() {
							return style.RGB(255, 255, 255)
						}
					}
					return style.Palette.Text
				}),
				style.NoWrap(true),
			)
		})
		b.OnClick(func() {
			tap()
		})
	}
	ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.NoShrink(true), style.Background(style.Palette.Surface), style.Padding(4, 6), style.Gap(4)).Key(key + "-extrabar").Children(func() {
		extra("esc", "Esc", nil, func() { s.sendSpecial("\x1b") })
		extra("tab", "Tab", nil, func() { s.sendSpecial("\t") })
		extra("ctrl", "Ctrl", func() bool { return s.ctrl }, func() { s.ctrl = !s.ctrl; s.bump() })
		extra("alt", "Alt", func() bool { return s.alt }, func() { s.alt = !s.alt; s.bump() })
		extra("left", "←", nil, func() { s.sendSpecial("\x1b[D") })
		extra("up", "↑", nil, func() { s.sendSpecial("\x1b[A") })
		extra("down", "↓", nil, func() { s.sendSpecial("\x1b[B") })
		extra("right", "→", nil, func() { s.sendSpecial("\x1b[C") })
		for _, ch := range []string{"|", "~", "/", "-", "_", "$"} {
			ch := ch
			extra("ch-"+ch, ch, nil, func() { s.sendText(ch) })
		}
		extra("home", "Home", nil, func() { s.sendSpecial("\x1b[H") })
		extra("end", "End", nil, func() { s.sendSpecial("\x1b[F") })
		extra("pgup", "PgUp", nil, func() { s.sendSpecial("\x1b[5~") })
		extra("pgdn", "PgDn", nil, func() { s.sendSpecial("\x1b[6~") })
	})
}
