//go:build !android

package gui

import (
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// themes are the terminal's colors for light and dark windows.
func (l TermLook) themes() (light, dark *terminal.Theme) {
	return termTheme(l.Light, false), termTheme(l.Dark, true)
}

// font is the terminal's font.
func (l TermLook) font() terminal.Font {
	size := l.Size
	if size == 0 {
		size = termSize
	}
	return terminal.Font{Family: l.Font, Size: size}
}

// cursor is the terminal's cursor shape, and whether it keeps still.
func (l TermLook) cursor() (terminal.CursorStyle, bool) {
	shape := terminal.CursorBlock
	switch l.Cursor {
	case "bar":
		shape = terminal.CursorBar
	case "underline":
		shape = terminal.CursorUnderline
	}
	return shape, l.Blink == "off"
}

var (
	// termThemes are the Ghostty themes read so far, by name and darkness
	// (nil: a name Ghostty no longer has).
	termThemes   = map[string]*terminal.Theme{}
	termThemesMu sync.Mutex
	// termNames are the Ghostty themes' names, read once.
	termNames = sync.OnceValue(terminal.GhosttyThemes)
)

// termTheme is a Ghostty theme by name, or Kyokai's colors for "",
// termKyokai and a name Ghostty does not have: the terminal's own for the
// appearance, with the accent as the cursor and its tint as the selection.
func termTheme(name string, dark bool) *terminal.Theme {
	if name != "" && name != termKyokai {
		termThemesMu.Lock()
		th, ok := termThemes[name]
		if !ok {
			th, _ = terminal.GhosttyTheme(name)
			termThemes[name] = th
		}
		termThemesMu.Unlock()
		if th != nil {
			return th
		}
	}
	th, ut := terminal.LightTheme(), ui.LightTheme()
	if dark {
		th, ut = terminal.DarkTheme(), ui.DarkTheme()
	}
	th.Cursor = ut.Accent
	th.Selection = ut.Accent.Alpha(0.3)
	return th
}

// setTermLook changes the default look (device "") or a device's own
// choices; a zero look clears the device's.
// Side effects: writes gui.json; the device's open SSH panes, or all of
// them, take the colors and the font at once — the cursor with their next
// connection.
func (a *App) setTermLook(device string, l TermLook) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	if device == "" {
		p.Terminal = l
	} else {
		devs := make(map[string]TermLook, len(p.Terminals)+1)
		for k, v := range p.Terminals {
			devs[k] = v
		}
		if l == (TermLook{}) {
			delete(devs, device)
		} else {
			devs[device] = l
		}
		p.Terminals = devs
	}
	_ = a.setPrefs(p)
	a.mu.Lock()
	tabs := make([]*serviceTab, 0, len(a.services))
	for _, s := range a.services {
		if device == "" || s.device == device {
			tabs = append(tabs, s)
		}
	}
	a.mu.Unlock()
	for _, s := range tabs {
		if c, ok := s.running().(*sshClient); ok {
			look := p.Terminals[s.device].over(p.Terminal)
			c.term.SetTheme(look.themes())
			c.term.SetFont(look.font())
		}
	}
}

// termLookForm edits a look, a row each (row places a control under its
// title): the themes for light and dark windows (any of Ghostty's, typed
// to find), the font, its size, the cursor and its blinking. With base, a
// device's form, each choice first offers the default, which it words.
// onChange runs with the updated look whenever the user changes a field.
func termLookForm(key string, l TermLook, base *TermLook, row func(id, title string, control func()), onChange func(TermLook)) {
	// A device's form, in the files panel, takes the panel's width.
	fieldWidth := style.Width(termFieldW)
	if base != nil {
		fieldWidth = style.Width(style.Fill)
	}
	// pick is a choice of values worded by labels: def is the value a zero
	// field means in the default; a device's form adds the default first,
	// worded by its value from.
	pick := func(id, title string, combo bool, cur string, values, labels []string, def, from string, apply func(*TermLook, string)) {
		options, vals := labels, values
		if base != nil {
			if from == "" {
				from = def
			}
			word := from
			if i := slices.Index(values, from); i >= 0 {
				word = labels[i]
			}
			options = append([]string{L.TermUseDefault(word)}, labels...)
			vals = append([]string{""}, values...)
		} else if cur == "" {
			cur = def
		}
		at := max(slices.Index(vals, cur), 0)
		shown := ui.NewSignal(options[at])
		commit := func() {
			if i := slices.Index(options, shown.Peek()); i >= 0 {
				v := vals[i]
				if base == nil && v == def {
					v = ""
				}
				next := l
				apply(&next, v)
				if next != l && onChange != nil {
					onChange(next)
				}
			}
		}
		row(key+"-"+id, title, func() {
			if combo {
				ui.Combobox(shown, options).OnChange(commit).Key(key + "-" + id + "-in").Style(fieldWidth).Label(title)
			} else {
				ui.Select(shown, options).Key(key + "-" + id + "-in").Style(fieldWidth).Label(title).OnChange(commit)
			}
		})
	}
	names := termNames()
	themes := append([]string{termKyokai}, names...)
	themeLabels := append([]string{L.TermThemeKyokai()}, names...)
	pick("light", L.TermLight(), true, l.Light, themes, themeLabels, termKyokai, baseOf(base).Light, func(t *TermLook, v string) { t.Light = v })
	pick("dark", L.TermDark(), true, l.Dark, themes, themeLabels, termKyokai, baseOf(base).Dark, func(t *TermLook, v string) { t.Dark = v })
	row(key+"-font", L.TermFont(), func() {
		ph := L.TermFontSystem()
		switch {
		case base != nil && base.Font != "":
			ph = L.TermUseDefault(base.Font)
		case base != nil:
			ph = L.TermUseDefault(ph)
		}
		// The family typed stays a draft while the field has the focus and
		// is saved on Enter or as the focus leaves: saved per key, a family
		// with a space could not be typed (the saved value was trimmed and
		// the field took it back), and each key restyled every terminal.
		draft := ui.NewSignal(l.Font)
		commit := func() {
			if f := strings.TrimSpace(draft.Peek()); f != l.Font && onChange != nil {
				next := l
				next.Font = f
				onChange(next)
			}
		}
		ui.TextInput(draft).Placeholder(ph).OnSubmit(commit).Key(key + "-font-in").Style(fieldWidth).Label(L.TermFont()).OnFocus(func(in bool) {
			if !in {
				commit()
			}
		})
	})
	var sizes []string
	for s := termSizeMin; s <= termSizeMax; s++ {
		sizes = append(sizes, strconv.Itoa(int(s)))
	}
	size := ""
	if l.Size != 0 {
		size = strconv.Itoa(int(l.Size))
	}
	from := ""
	if b := baseOf(base); b.Size != 0 {
		from = strconv.Itoa(int(b.Size))
	}
	pick("size", L.TermSize(), false, size, sizes, sizes, strconv.Itoa(int(termSize)), from, func(t *TermLook, v string) {
		t.Size = 0
		if n, err := strconv.Atoi(v); err == nil {
			t.Size = float32(n)
		}
	})
	pick("cursor", L.TermCursor(), false, l.Cursor, termCursors,
		[]string{L.TermCursorBlock(), L.TermCursorBar(), L.TermCursorUnderline()}, termCursors[0], baseOf(base).Cursor, func(t *TermLook, v string) { t.Cursor = v })
	pick("blink", L.TermBlink(), false, l.Blink, termBlinks,
		[]string{L.TermBlinkOn(), L.TermBlinkOff()}, termBlinks[0], baseOf(base).Blink, func(t *TermLook, v string) { t.Blink = v })
}

// baseOf is a device form's default, or none.
func baseOf(base *TermLook) TermLook {
	if base == nil {
		return TermLook{}
	}
	return *base
}

// termPreview shows a look as a few lines of a shell, in light and dark
// mode side by side, or one above the other (stacked, where it is
// narrow): the themes' colors, the font at its size, and the cursor's
// shape.
func termPreview(key string, l TermLook, stacked bool) {
	light, dark := l.themes()
	var box ui.Element
	if stacked {
		box = ui.Column().Key(key)
	} else {
		box = ui.Row().Key(key)
	}
	box.Style(style.Gap(gap), style.Width(style.Fill)).Children(func() {
		termSample(key+"-light", light, l, L.TermPreviewLight(), stacked)
		termSample(key+"-dark", dark, l, L.TermPreviewDark(), stacked)
	})
}

// termSample is one theme's preview: a prompt, a listing, an error and a
// warning in the program colors a shell uses most, then the cursor.
func termSample(key string, th *terminal.Theme, l TermLook, label string, stacked bool) {
	f := l.font()
	family := f.Family
	if family == "" {
		family = "monospace"
	}
	fg, p := th.Foreground, th.Palette
	type span struct {
		text string
		col  style.Color
		bold bool
	}
	prompt := []span{{"me@studio", p[2], true}, {":", fg, false}, {"~/projects", p[4], true}, {" $", fg, false}}
	lines := [][]span{
		append(slices.Clone(prompt), span{" ls", fg, false}),
		{{"docs", p[4], true}, {"  build.sh", p[2], false}, {"  notes.md", fg, false}},
		{{"error:", p[1], true}, {" no such file", fg, false}},
		{{"warning:", p[3], true}, {" disk 91% full", fg, false}},
	}
	cursor := th.Cursor
	if cursor == (style.Color{}) {
		cursor = fg
	}
	lineH := f.Size * 1.4
	cellW := f.Size * 0.6
	cardAttrs := []style.Attr{
		style.MinWidth(0), style.Width(style.Fill), style.Padding(10, 12), style.Radius(chipRadius),
		style.Background(th.Background), style.BorderWidth(1), style.BorderColor(th.Foreground.Alpha(0.12)), style.Overflow(style.Clip),
	}
	if !stacked {
		cardAttrs = append(cardAttrs, style.Grow(1), style.Basis(0))
	}
	card := ui.Column().Key(key).Style(cardAttrs...).Label(label)
	card.Children(func() {
		text := func(s span) {
			attrs := []style.Attr{style.Font(family), style.FontSize(f.Size), style.TextColor(s.col), style.SingleLine(true)}
			if s.bold {
				attrs = append(attrs, style.FontWeight(style.Bold))
			}
			ui.Text(strings.ReplaceAll(s.text, " ", "\u00a0")).Style(attrs...)
		}
		for _, line := range lines {
			ui.Row().Style(style.Height(lineH), style.Align(style.Center)).Children(func() {
				for _, s := range line {
					text(s)
				}
			})
		}
		ui.Row().Style(style.Height(lineH), style.Align(style.Center)).Children(func() {
			for _, s := range prompt {
				text(s)
			}
			// A space after the prompt, then the cursor.
			switch l.Cursor {
			case "bar":
				ui.Box().Style(style.NoShrink(true), style.Margin(0, 0, 0, cellW), style.Background(cursor), style.Width(2), style.Height(f.Size*1.2))
			case "underline":
				ui.Box().Style(style.NoShrink(true), style.Margin(0, 0, 3, cellW), style.Background(cursor), style.Width(cellW), style.Height(2), style.AlignSelf(style.End))
			default:
				ui.Box().Style(style.NoShrink(true), style.Margin(0, 0, 0, cellW), style.Background(cursor), style.Width(cellW), style.Height(f.Size*1.2))
			}
		})
	})
}
