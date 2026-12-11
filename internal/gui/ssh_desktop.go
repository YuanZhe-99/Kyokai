//go:build !android

package gui

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

func init() { serviceDials[serviceSSH] = dialSSH }

// sshClient is a running SSH pane: MyGo's terminal on the shell, in the
// look chosen for the device, with its find bar, beside the files panel
// while it shows (sshpanel.go); pic is the terminal's view. find and
// panel are the main thread's.
type sshClient struct {
	s       *serviceTab
	term    *terminal.Terminal
	conn    *sshTerm
	pic     ui.Element
	windows bool
	// title is what the program running set as the window's title.
	title atomic.Pointer[string]
	// files are the server's files once the panel first opened them.
	files   atomic.Pointer[remoteFiles]
	opening sync.Once
	find    findBar
	panel   filesPanel
}

// findBar is the terminal's find bar: open, what it looks for, and how
// many it found.
type findBar struct {
	open   bool
	text   string
	status terminal.SearchStatus

	sigOnce   sync.Once
	openSig   *ui.Signal[bool]
	textSig   *ui.Signal[string]
	statusSig *ui.Signal[terminal.SearchStatus]
}

// ensureSigs initializes the find bar's reactive signals on first use.
func (f *findBar) ensureSigs() {
	f.sigOnce.Do(func() {
		f.openSig = ui.NewSignal(f.open)
		f.textSig = ui.NewSignal(f.text)
		f.statusSig = ui.NewSignal(f.status)
	})
}

// newTerminal starts a terminal (tests replace it: the terminal loads
// libghostty-vt).
var newTerminal = terminal.New

// shownTitle is the title the program running set, "" when none.
func (c *sshClient) shownTitle() string {
	if t := c.title.Load(); t != nil {
		return *t
	}
	return ""
}

// findKey reports whether a key opens the find bar: ⌘F on macOS,
// Ctrl+Shift+F elsewhere (Ctrl+F is the shell's).
func findKey(mods ui.Modifiers, key ui.Key) bool {
	if key != ui.KeyF {
		return false
	}
	if runtime.GOOS == "darwin" {
		return mods == ui.Super
	}
	return mods == ui.Ctrl|ui.Shift
}

// remote starts reading the server's files the first time it is asked,
// and returns them once SFTP answered (or SCP alone stands), else nil.
func (c *sshClient) remote() *remoteFiles {
	c.opening.Do(func() {
		go func() {
			c.files.Store(openRemoteFiles(c.conn.client, c.windows, c.bumpPanel))
			c.bumpPanel()
		}()
	})
	return c.files.Load()
}

// bumpPanel updates the SSH files panel on the main thread when remote listings
// or transfers change.
func (c *sshClient) bumpPanel() {
	c.s.update(func() {
		c.panel.bump()
	})
}

func (c *sshClient) view(s *serviceTab) {
	c.find.ensureSigs()
	c.panel.ensureSigs()
	key := s.tabKey()
	body := ui.Row().Key("ssh-"+key).Style(style.Width(style.Fill), style.Height(style.Fill))
	bodySize := body.Size()
	panelMode := func() int {
		if !c.panel.openSig.Get() {
			return 0
		}
		w := bodySize.Get().Width
		if w > 0 && w < filesPanelW+filesTermMinW {
			return 2
		}
		return 1
	}
	body.Children(func() {
		ui.Box().Key("ssh-term-"+key).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
			terminal.View(c.term).Style(style.Width(style.Fill), style.Height(style.Fill)).AutoFocus().Ref(&c.pic)
			c.findView(key)
		})
		ui.DynamicOn(panelMode, func(mode int) {
			switch mode {
			case 1:
				c.panelView(key, false)
			case 2:
				c.panelView(key, true)
			}
		})
	})
}

// findView is the find bar over the terminal's top right: what to find,
// how many there are, the next and the one before, and close; Escape
// closes it.
func (c *sshClient) findView(key string) {
	f := &c.find
	f.ensureSigs()
	ui.Show(f.openSig.Get, func() {
		ui.Row().Key("ssh-find-"+key).Style(style.Position(style.Absolute), style.Top(8), style.Right(12), style.Width(findBarW), style.Padding(4, 4, 4, 8), style.Gap(2), style.Align(style.Center), style.Radius(cardRadius), style.Background(style.Palette.
			Background), style.BorderWidth(1), style.BorderColor(style.Palette.
			Border), style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 16, Spread: 0, Color: sheetShadow})).Children(func() {
			ui.TextInput(f.textSig).Placeholder(L.TermFind()).
				OnSubmit(func() {
					c.term.SearchNext()
				}).OnChange(func() {
				f.text = f.textSig.Peek()
				c.term.Search(f.text)
			}).
				Key("ssh-find-in-"+key).Label(L.TermFind()).Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).AutoFocus().OnShortcut(0, ui.KeyEscape, func() {
				c.endFind()
			})
			ui.Text(func() string {
				q := f.textSig.Get()
				st := f.statusSig.Get()
				switch {
				case q == "":
					return ""
				case st.Total == 0 && !st.Searching:
					return L.TermFindNone()
				default:
					return L.TermFindCount(st.Selected, st.Total)
				}
			}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			iconButton("ssh-find-prev-"+key, filesUp, L.TermFindPrevious(), func() {
				c.term.SearchPrevious()
			})
			iconButton("ssh-find-next-"+key, filesDown, L.TermFindNext(), func() {
				c.term.SearchNext()
			})
			iconButton("ssh-find-close-"+key, paneClose, L.ActionClose(), func() {
				c.endFind()
			})
		})
	})
}

// endFind closes the find bar and its search.
func (c *sshClient) endFind() {
	c.find.ensureSigs()
	c.find.open, c.find.text, c.find.status = false, "", terminal.SearchStatus{}
	c.find.openSig.Set(false)
	c.find.textSig.Set("")
	c.find.statusSig.Set(terminal.SearchStatus{})
	c.term.EndSearch()
}

func (c *sshClient) close() {
	if f := c.files.Load(); f != nil {
		f.close()
	}
	if c.term != nil {
		_ = c.term.Close()
	}
	_ = c.conn.Close()
}

func (c *sshClient) grabs() bool        { return false }
func (c *sshClient) scan(core.KeyEvent) {}
func (c *sshClient) setFront(bool)      {}

func (c *sshClient) keys() ui.Element { return c.pic }
func (c *sshClient) sendInput(p []byte) {
	if c.term != nil {
		c.term.Send(p)
	}
}

// dialSSH is the SSH tab's serviceDial.
func dialSSH(ctx context.Context, s *serviceTab, typed *credForm) (serviceClient, error) {
	saved := s.savedCredential(ctx)
	plan, ok := s.ask(typed, saved)
	if !ok {
		return nil, errNeedSignIn
	}
	pinned := ""
	if saved != nil {
		pinned = saved.HostKey
	}
	s.mu.Lock()
	trust := s.hostKey
	s.mu.Unlock()
	conn, seen, err := sshDial(ctx, s.app.link, s.device, s.address, plan, typed != nil, pinned, trust)
	if errors.Is(err, errHostKeyChanged) {
		s.mu.Lock()
		s.changed = seen
		s.mu.Unlock()
	}
	if err != nil {
		return nil, err
	}
	c := &sshClient{s: s, conn: conn, windows: s.app.deviceOS(s.device) == "windows"}
	look := s.app.termLook(s.device)
	light, dark := look.themes()
	cursor, still := look.cursor()
	term, err := newTerminal(terminal.Options{
		Conn: conn, Theme: light, DarkTheme: dark, Font: look.font(), Cursor: cursor, NoBlink: still,
		MinimumContrast: termContrast,
		OnExit:          func(int) { s.ended(c, L.ServiceEnded()) },
		OnTitle: func(title string) {
			title = cleanTitle(title, sshTitleMax)
			c.title.Store(&title)
			s.redraw()
		},
		// A program's notice (OSC 9, OSC 777) shows as Kyokai's, naming
		// the pane it came from.
		OnNotify: func(title, body string) {
			text := cleanTitle(strings.TrimSpace(title+" "+body), sshNoticeMax)
			if text != "" {
				s.app.update(func() { s.app.setToast(L.TermNotice(s.title, text), false) })
			}
		},
		OnKey: func(mods ui.Modifiers, key ui.Key) bool {
			if !findKey(mods, key) {
				return false
			}
			c.find.ensureSigs()
			c.find.open = true
			c.find.openSig.Set(true)
			return true
		},
		OnSearch: func(st terminal.SearchStatus) {
			c.find.ensureSigs()
			c.find.status = st
			c.find.statusSig.Set(st)
		},
		// A program may not write the clipboard (OSC 52): a server could
		// swap what this user copied before a paste.
		NoClipboardWrite: true,
		// Command or Control+click opens only web and mail links; any other
		// target (a file, a share, another scheme) is swallowed, since a
		// program names it and the system would run it.
		OpenLink: func(link string) bool { return !ui.SafeToOpen(link) },
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	c.term = term
	return c, nil
}
