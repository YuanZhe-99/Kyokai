package gui

import (
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// filesPanel is an SSH pane's files panel as it shows (doc/en-us/gui.md,
// "Files over SSH"): Files or Transfers, the folder shown and the folders
// open in it, the entry chosen, one being renamed or deleted, the path
// typed for SCP, and why the last change failed. Main thread only.
type filesPanel struct {
	open bool
	tab  int
	// root is the folder the tree starts at ("" the home folder).
	root     string
	expanded map[string]bool
	chosen   string
	renaming string
	name     string
	deleting *remoteAt
	scpPath  string
	note     string
	// restToo answers a name taken for the rest of its batch too.
	restToo bool

	sigOnce     sync.Once
	rev         *ui.Signal[uint64]
	openSig     *ui.Signal[bool]
	tabSig      *ui.Signal[int]
	scpPathSig  *ui.Signal[string]
	dropOverSig *ui.Signal[string]
	treeOverSig *ui.Signal[bool]
}

// ensureSigs initializes the files panel's reactive signals on first use.
func (p *filesPanel) ensureSigs() {
	p.sigOnce.Do(func() {
		p.rev = ui.NewSignal[uint64](0)
		p.openSig = ui.NewSignal(p.open)
		p.tabSig = ui.NewSignal(p.tab)
		p.scpPathSig = ui.NewSignal(p.scpPath)
		p.dropOverSig = ui.NewSignal("")
		p.treeOverSig = ui.NewSignal(false)
	})
}

// bump marks a change in the files panel's state, listings, or transfers.
func (p *filesPanel) bump() {
	p.ensureSigs()
	bumpSignal(p.rev)
}

// setTab switches the active panel tab and notifies its signal.
func (p *filesPanel) setTab(tab int) {
	p.ensureSigs()
	p.tab = tab
	p.tabSig.Set(tab)
}

// remoteAt is an entry of the server by its path.
type remoteAt struct {
	path string
	dir  bool
}

// The panel's tabs.
const (
	tabFiles = iota
	tabTransfers
	tabSettings
)

// headButtons are an SSH pane's own header buttons: its files panel.
func (s *serviceTab) headButtons() {
	s.ensureSigs()
	ui.DynamicOn(func() *sshClient {
		s.rev.Get()
		sc, _ := s.running().(*sshClient)
		return sc
	}, func(sc *sshClient) {
		if sc == nil {
			return
		}
		sc.panel.ensureSigs()
		key := s.tabKey()
		files := ui.ButtonBase().Key("head-files-"+key).Style(
			style.Width(paneButton), style.Height(paneButton), style.Radius(7),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
			style.Background(func() style.Color {
				if sc.panel.openSig.Get() {
					return style.Palette.Accent.Alpha(0.12)
				}
				return style.Transparent
			}),
			style.Hover(style.Background(style.Palette.SurfaceHover)),
		).Label(L.FilesPanel()).Tooltip(L.FilesPanel())
		files.Children(func() {
			ui.Icon(sshFiles).Style(style.FontSize(navIconSize), style.TextColor(func() style.Color {
				if sc.panel.openSig.Get() {
					return style.Palette.Accent
				}
				return style.Palette.TextMuted
			}))
		})
		files.OnClick(func() {
			open := !sc.panel.openSig.Peek()
			sc.panel.open = open
			sc.panel.openSig.Set(open)
		})
	})
}

// lookView is a device's terminal look: its own choice for each part, or
// the default from Settings, and Use the defaults for all of them.
func (s *serviceTab) lookView() {
	a := s.app
	a.ensureSigs()
	ui.Dynamic(func() {
		a.prefsRev.Get()
		a.mu.Lock()
		own, base := a.prefs.Terminals[s.device], a.prefs.Terminal
		a.mu.Unlock()
		ui.Text(L.TermLookFor(deviceShown(s.name))).Style(style.FontWeight(style.Bold))
		ui.Text(L.TermLookHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		termLookForm("look-"+s.tabKey(), own, &base, func(id, title string, control func()) {
			ui.Column().Key(id).Style(style.Gap(4), style.Width(style.Fill)).Children(func() {
				ui.Text(title).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				control()
			})
		}, func(l TermLook) {
			a.setTermLook(s.device, l)
		})
		ui.Text(L.TermPreview()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		termPreview("look-preview-"+s.tabKey(), own.over(base), true)
		ui.Text(L.TermCursorLater()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		ui.Button(L.TermUseDefaults()).Key("look-clear-" + s.tabKey()).Disabled(own == (TermLook{})).OnClick(func() {
			a.setTermLook(s.device, TermLook{})
		})
	})
}

// panelView is the files panel: beside the terminal, or over its right
// side (over) where the pane is too narrow for both.
func (c *sshClient) panelView(key string, over bool) {
	p := &c.panel
	p.ensureSigs()
	_ = c.remote()
	if !over {
		ui.Box().Key("ssh-files-line-"+key).Style(style.Width(1), style.Height(style.Fill), style.Background(style.Palette.Border))
	}
	colAttrs := []style.Attr{style.Width(filesPanelW), style.Height(style.Fill), style.Background(style.Palette.Background)}
	if over {
		colAttrs = append(colAttrs, style.Position(style.Absolute), style.Top(0), style.Right(0), style.Bottom(0),
			style.Shadow(style.BoxShadow{X: -8, Y: 0, Blur: 24, Spread: 0, Color: sheetShadow}))
	}
	ui.Column().Key("ssh-files-" + key).Style(colAttrs...).Children(func() {
		transfersLabel := func() string {
			p.rev.Get()
			if r := c.files.Load(); r != nil {
				if n := r.busy(); n > 0 {
					return L.FilesTransfersCount(n)
				}
			}
			return L.FilesTransfers()
		}
		ui.Box().Style(style.Padding(12, 12, 8, 12), style.Width(style.Fill)).Children(func() {
			panelTabs("ssh-files-tab-"+key, p.tabSig, func() {
				p.tab = p.tabSig.Peek()
			}, func() string { return L.FilesTab() }, transfersLabel, func() string { return L.FilesSettings() })
		})
		type panelKey struct {
			tab     int
			remote  *remoteFiles
			hasSFTP bool
		}
		mode := func() panelKey {
			tab := p.tabSig.Get()
			p.rev.Get()
			r := c.files.Load()
			return panelKey{tab: tab, remote: r, hasSFTP: r != nil && r.sftp != nil}
		}
		ui.DynamicOn(mode, func(st panelKey) {
			switch {
			case st.tab == tabSettings:
				ui.ScrollView().Key("ssh-look-"+key).Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Padding(4, 12, 12, 12), style.Gap(10)).Children(func() {
					c.s.lookView()
				})
			case st.remote == nil:
				ui.Row().Style(style.Padding(12), style.Gap(8), style.Align(style.Center)).Children(func() {
					busyMark(L.FilesOpening(), busySize)
					ui.Text(L.FilesOpening()).Style(style.TextColor(style.Palette.TextMuted))
				})
			case st.tab == tabTransfers:
				c.transfersView(key, st.remote)
			case !st.hasSFTP:
				c.scpView(key, st.remote)
			default:
				c.browseView(key, st.remote)
			}
		})
	})
	ui.Dynamic(func() {
		p.rev.Get()
		if r := c.files.Load(); r != nil {
			c.questionView(key, r)
		}
	})
}

// browseView is the Files tab over SFTP: where it is, what can be done
// there, the tree, and where files dropped go.
func (c *sshClient) browseView(key string, r *remoteFiles) {
	ctx := ui.Current()
	p := &c.panel
	p.ensureSigs()
	if p.root == "" {
		p.root = r.home
	}
	if p.expanded == nil {
		p.expanded = map[string]bool{}
	}
	app := c.s.app
	app.ensureSigs()
	ui.Row().Key("ssh-files-bar-"+key).Style(style.Padding(0, 8, 8, 12), style.Gap(2), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
		ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2), style.Align(style.Center), style.Overflow(style.Clip)).Children(func() {
			ui.Dynamic(func() {
				p.rev.Get()
				c.crumbs(key, r.home)
			})
		})
		iconButton("ssh-files-up-"+key, filesUp, L.FilesUp(), func() {
			if p.root != "/" {
				p.root = path.Dir(p.root)
				p.bump()
			}
		})
		iconButton("ssh-files-mkdir-"+key, filesNewDir, L.FilesNewFolder(), func() {
			c.newFolder(r, p.root)
		})
		iconButton("ssh-files-upload-"+key, filesUpload, L.FilesUpload(), func() {
			c.chooseUpload(r, p.root)
		})
		iconButton("ssh-files-refresh-"+key, rowRefresh, L.FilesRefresh(), func() {
			r.read(p.root)
			for d := range p.expanded {
				r.read(d)
			}
		})
		ui.DynamicOn(func() bool {
			app.prefsRev.Get()
			app.mu.Lock()
			defer app.mu.Unlock()
			return app.prefs.HiddenFiles
		}, func(hidden bool) {
			eye, label := rowEye, L.FilesShowHidden()
			if hidden {
				eye, label = rowEyeOff, L.FilesHideHidden()
			}
			iconButton("ssh-files-hidden-"+key, eye, label, func() {
				app.mu.Lock()
				pr := app.prefs
				app.mu.Unlock()
				pr.HiddenFiles = !hidden
				_ = app.setPrefs(pr)
			})
		})
	})
	ui.Show(func() bool {
		p.rev.Get()
		return p.note != ""
	}, func() {
		ui.Text(func() string {
			p.rev.Get()
			return p.note
		}).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Danger), style.Padding(0, 12, 8, 12))
	})
	// Only the rows in view are built (regression: 5,000 entries took 58 ms
	// a frame, and a terminal's output asks for frames).
	lines := func() []treeLine {
		p.rev.Get()
		app.prefsRev.Get()
		app.mu.Lock()
		hidden := app.prefs.HiddenFiles
		app.mu.Unlock()
		return c.treeLines(r, p.root, 0, hidden, nil)
	}
	ui.List(lines, func(l treeLine) string { return l.at }, func(l treeLine, _ ui.ListRow) {
		c.treeRow(key, r, l)
	}).Key("ssh-files-tree-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Padding(0, 6)).
		OnFileDrop(func(files []string) {
			if len(files) > 0 {
				r.upload(files, p.root)
				p.setTab(tabTransfers)
				p.bump()
			}
		}).
		OnFileDragOver(func(over bool) {
			p.treeOverSig.Set(over)
		})
	dropInfo := func() (hint string, active bool) {
		p.rev.Get()
		if over := p.dropOverSig.Get(); over != "" {
			return L.FilesDropInto(path.Base(over)), true
		}
		if p.treeOverSig.Get() {
			return L.FilesDropInto(path.Base(p.root)), true
		}
		return L.FilesDropHint(), false
	}
	ui.Row().Key("ssh-files-drop-"+key).Style(
		style.Margin(8, 12, 12, 12), style.Padding(10, 12), style.Gap(8), style.Align(style.Center),
		style.Radius(chipRadius), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			if _, active := dropInfo(); active {
				return style.Palette.Accent
			}
			return style.Palette.Border
		}),
		style.Background(func() style.Color {
			if _, active := dropInfo(); active {
				return style.Palette.Accent.Alpha(0.12)
			}
			return style.Palette.Background
		}),
	).Children(func() {
		ink := func() style.Color {
			if _, active := dropInfo(); active {
				return textTone(ctx.Theme(), style.Palette.Accent)
			}
			return style.Palette.TextMuted
		}
		ui.Icon(filesUpload).Style(style.FontSize(navIconSize), style.TextColor(ink))
		ui.Text(func() string {
			h, _ := dropInfo()
			return h
		}).Style(style.FontSize(sizeSmall), style.TextColor(ink))
	})
}

// crumbs are the folder shown as a path from the home folder ("~"), each
// folder on the way a button to it.
func (c *sshClient) crumbs(key, home string) {
	p := &c.panel
	type crumb struct{ name, at string }
	var way []crumb
	rest := p.root
	switch {
	case rest == home:
		way = []crumb{{"~", home}}
		rest = ""
	case strings.HasPrefix(rest, home+"/"):
		way = []crumb{{"~", home}}
		rest = strings.TrimPrefix(rest, home)
	default:
		way = []crumb{{"/", "/"}}
	}
	at := strings.TrimSuffix(way[0].at, "/")
	for _, part := range strings.Split(strings.Trim(rest, "/"), "/") {
		if part != "" {
			at += "/" + part
			way = append(way, crumb{part, at})
		}
	}
	// The folders nearest the shown one stay: the path is cut at its start.
	if len(way) > 3 {
		way = append([]crumb{{"…", way[len(way)-3].at}}, way[len(way)-2:]...)
	}
	for i, w := range way {
		if i > 0 {
			ui.Text("/").Style(style.TextColor(style.Palette.TextMuted))
		}
		last := i == len(way)-1
		b := ui.ButtonBase().Key("ssh-crumb-"+key+"-"+w.at).Style(
			style.Padding(2, 4), style.Radius(5), style.MinWidth(0), style.Shrink(1), style.Overflow(style.Clip),
			style.Hover(style.Background(style.Palette.SurfaceHover)),
		).Label(w.at)
		b.Children(func() {
			attrs := []style.Attr{style.SingleLine(true), style.TextColor(style.Palette.TextMuted)}
			if last {
				attrs = []style.Attr{style.SingleLine(true), style.FontWeight(style.Bold), style.TextColor(style.Palette.Text)}
			}
			ui.Text(w.name).Style(attrs...)
		})
		b.OnClick(func() {
			p.root = w.at
			p.bump()
		})
	}
}

// treeLine is one line of the files tree: an entry, or what a folder
// shows in place of its entries (reading, an error, nothing there).
type treeLine struct {
	e     remoteEntry
	at    string
	depth int
	// note replaces the entry; bad: it is an error.
	note string
	bad  bool
}

// treeLines are a folder's entries in the tree, the open folders' inside
// them, appended to out: plain values, built for every frame, of which the
// list builds only the rows in view.
func (c *sshClient) treeLines(r *remoteFiles, dir string, depth int, hidden bool, out []treeLine) []treeLine {
	d := r.snapshot(dir)
	switch {
	case d.err != nil:
		return append(out, treeLine{at: dir + "/\x00note", depth: depth, note: fileError(d.err), bad: true})
	case d.loading && d.entries == nil:
		return append(out, treeLine{at: dir + "/\x00note", depth: depth, note: L.FilesReading()})
	case len(d.entries) == 0 && depth == 0:
		return append(out, treeLine{at: dir + "/\x00note", depth: -1, note: L.FilesEmpty()})
	}
	for _, e := range d.entries {
		if !hidden && strings.HasPrefix(e.name, ".") {
			continue
		}
		at := path.Join(dir, e.name)
		out = append(out, treeLine{e: e, at: at, depth: depth})
		if e.dir && c.panel.expanded[at] {
			out = c.treeLines(r, at, depth+1, hidden, out)
		}
	}
	return out
}

// treeRow is one line of the tree.
func (c *sshClient) treeRow(key string, r *remoteFiles, l treeLine) {
	p := &c.panel
	pad := 4 + float32(l.depth)*filesIndent
	switch {
	case l.depth < 0:
		ui.Text(l.note).Key("ssh-f-"+key+"-"+l.at).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Padding(8, 12))
		return
	case l.note != "":
		ink := style.TextColor(style.Palette.TextMuted)
		if l.bad {
			ink = toneTextColor(style.Palette.Danger)
		}
		ui.Text(l.note).Key("ssh-f-"+key+"-"+l.at).Style(style.FontSize(sizeSmall), ink, style.Padding(4, 8, 4, pad+20))
		return
	}
	e, at := l.e, l.at
	rowOver := ui.NewSignal(false)
	row := ui.ButtonBase().Key("ssh-f-"+key+"-"+at).Style(
		style.Height(filesRowH), style.Width(style.Fill), style.Padding(0, 8, 0, pad),
		style.Gap(6), style.Align(style.Center), style.Radius(8),
		style.Background(func() style.Color {
			p.rev.Get()
			if rowOver.Get() || p.chosen == at {
				return style.Palette.Accent.Alpha(0.12)
			}
			return style.Transparent
		}),
		style.BorderWidth(func() float32 {
			if rowOver.Get() {
				return 2
			}
			return 0
		}),
		style.BorderColor(func() style.Color {
			if rowOver.Get() {
				return style.Palette.Accent
			}
			return style.Transparent
		}),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
	).Label(e.name)
	if e.dir {
		row.OnFileDrop(func(files []string) {
			if len(files) > 0 {
				r.upload(files, at)
				p.setTab(tabTransfers)
				p.bump()
			}
		}).OnFileDragOver(func(over bool) {
			rowOver.Set(over)
			if over {
				p.dropOverSig.Set(at)
			} else if p.dropOverSig.Peek() == at {
				p.dropOverSig.Set("")
			}
		}).OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks == 2 {
				p.root = at
				p.bump()
			}
		})
	}
	row.ContextMenu(func(m *ui.Menu) { c.entryMenu(m, r, at, e.dir) })
	row.Children(func() {
		ui.Box().Style(style.Width(14), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			if !e.dir {
				return
			}
			ui.DynamicOn(func() bool {
				p.rev.Get()
				return p.expanded[at]
			}, func(open bool) {
				icon := aiChevronRight
				if open {
					icon = aiChevron
				}
				ui.Icon(icon).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted))
			})
		})
		if e.dir {
			ui.Icon(rowFolder).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.Accent))
		} else {
			ui.Icon(filesFile).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
		}
		ui.DynamicOn(func() bool {
			p.rev.Get()
			return p.renaming == at
		}, func(renaming bool) {
			if renaming {
				nameSig := ui.NewSignal(p.name)
				ui.TextInput(nameSig).
					OnSubmit(func() {
						c.rename(r, at, nameSig.Peek())
					}).OnChange(func() {
					p.name = nameSig.Peek()
				}).
					Key("ssh-rename-"+key).Label(L.FilesRename()).Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).AutoFocus().OnShortcut(0, ui.KeyEscape, func() {
					p.renaming = ""
					p.bump()
				})
				return
			}
			ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() {
				ui.Text(e.name).Style(style.SingleLine(true))
			})
			if !e.dir {
				ui.Text(sizeLabel(e.size)).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			}
			ui.DynamicOn(func() string {
				p.rev.Get()
				return r.marks()[at]
			}, func(m string) {
				if m == "" {
					return
				}
				ink := style.Palette.Accent
				switch m {
				case "↓":
					ink = style.Palette.Success
				case "!":
					ink = style.Palette.Danger
				}
				ui.Text(m).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), toneTextColor(ink)).Tooltip(markLabel(m))
			})
		})
	})
	row.Tooltip(entryTip(e)).OnClick(func() {
		p.chosen = at
		if e.dir {
			open := p.expanded[at]
			p.expanded[at] = !open
			if !open {
				r.read(at)
			}
		}
		p.bump()
	})
}

// entryTip is an entry's size and when it last changed.
func entryTip(e remoteEntry) string {
	when := e.mod.Local().Format(time.DateTime)
	if e.dir {
		return L.FilesChangedAt(when)
	}
	return L.FilesSizeAt(sizeLabel(e.size), when)
}

// transferMarks are the tree's marks by remote path: ↑ uploading, ↓
// downloaded, ! a transfer that failed; the latest transfer of a path
// marks it.
func transferMarks(xs []*fileXfer) map[string]string {
	m := map[string]string{}
	for _, x := range xs {
		at := x.src
		if x.up {
			at = path.Join(x.dst, x.name)
		}
		switch x.state {
		case xferRunning, xferWaiting:
			if x.up {
				m[at] = "↑"
			} else {
				m[at] = "↓"
			}
		case xferDone:
			if x.up {
				delete(m, at)
			} else {
				m[at] = "↓"
			}
		case xferFailed:
			m[at] = "!"
		default:
			delete(m, at)
		}
	}
	return m
}

// markLabel words a tree's mark.
func markLabel(m string) string {
	switch m {
	case "↑":
		return L.FilesMarkUp()
	case "!":
		return L.FilesMarkFailed()
	}
	return L.FilesMarkDown()
}

// entryMenu is an entry's right-click menu.
func (c *sshClient) entryMenu(m *ui.Menu, r *remoteFiles, at string, dir bool) {
	p := &c.panel
	p.chosen = at
	p.bump()
	m.Item(L.FilesDownload()).OnClick(func() {
		c.downloadTo(r, at, "")
	})
	m.Item(L.FilesDownloadTo()).OnClick(func() {
		go func() {
			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: L.FilesDownloadTo(), Directory: true, CreateDirectories: true})
			if err == nil && len(paths) > 0 {
				c.s.update(func() { c.downloadTo(r, at, paths[0]) })
			}
		}()
	})
	if dir {
		m.Separator()
		m.Item(L.FilesUploadHere()).OnClick(func() {
			c.chooseUpload(r, at)
		})
		m.Item(L.FilesNewFolder()).OnClick(func() {
			c.newFolder(r, at)
		})
	}
	m.Separator()
	m.Item(L.FilesRename()).OnClick(func() {
		p.renaming, p.name = at, path.Base(at)
		p.bump()
	})
	m.Item(L.FilesCopyPath()).OnClick(func() {
		c.s.app.copyText(at)
	})
	m.Item(L.FilesOpenInTerminal()).OnClick(func() {
		folder := at
		if !dir {
			folder = path.Dir(at)
		}
		if cd, ok := cdCommand(folder, c.windows); ok {
			c.sendInput([]byte(cd + "\r"))
		} else {
			c.panel.note = L.FilesNoCd()
			c.panel.bump()
		}
	})
	m.Separator()
	m.Item(L.FilesDeleteAsk()).OnClick(func() {
		p.deleting = &remoteAt{at, dir}
		p.bump()
	})
}

// cdCommand is the shell command that goes to a folder: on Windows, from
// SFTP's /C:/path, cd "C:\path" (cmd and PowerShell alike).
// Returns: false for a name the shell could read as more than a folder:
// control characters (a line editor's keys, a newline), and on Windows a
// quote or what cmd and PowerShell expand ($, `, %). Any user of the
// server may name a folder.
func cdCommand(folder string, windows bool) (string, bool) {
	if strings.ContainsFunc(folder, unicode.IsControl) {
		return "", false
	}
	if windows {
		if strings.ContainsAny(folder, shellQuotes) {
			return "", false
		}
		f := strings.TrimPrefix(folder, "/")
		return `cd "` + strings.ReplaceAll(f, "/", `\`) + `"`, true
	}
	return "cd " + scpQuote(folder, false), true
}

// downloadTo downloads an entry into a local folder: Downloads for "".
func (c *sshClient) downloadTo(r *remoteFiles, at, local string) {
	if local == "" {
		d, err := downloadsDir()
		if err != nil {
			c.panel.note = fileError(err)
			c.panel.bump()
			return
		}
		local = d
	}
	r.download([]string{at}, local)
	c.panel.setTab(tabTransfers)
	c.panel.bump()
}

// chooseUpload asks for files to upload into a remote folder.
func (c *sshClient) chooseUpload(r *remoteFiles, to string) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: L.FilesUpload(), Multiple: true})
		if err == nil && len(paths) > 0 {
			c.s.update(func() {
				r.upload(paths, to)
				c.panel.setTab(tabTransfers)
				c.panel.bump()
			})
		}
	}()
}

// newFolder makes a folder in parent and starts naming it.
func (c *sshClient) newFolder(r *remoteFiles, parent string) {
	go func() {
		at, err := r.mkdir(parent, L.FilesNewFolderName())
		c.s.update(func() {
			p := &c.panel
			if err != nil {
				p.note = fileError(err)
				p.bump()
				return
			}
			p.note = ""
			if parent != p.root {
				p.expanded[parent] = true
			}
			p.chosen, p.renaming, p.name = at, at, path.Base(at)
			p.bump()
		})
	}()
}

// rename gives an entry the name typed.
func (c *sshClient) rename(r *remoteFiles, at, name string) {
	p := &c.panel
	p.renaming = ""
	name = strings.TrimSpace(name)
	if name == path.Base(at) {
		p.bump()
		return
	}
	if !validName(name) {
		p.note = L.FilesBadName()
		p.bump()
		return
	}
	p.bump()
	go func() {
		err := r.rename(at, name)
		c.s.update(func() {
			p.note = ""
			if err != nil {
				p.note = fileError(err)
				p.bump()
				return
			}
			p.chosen = path.Join(path.Dir(at), name)
			p.bump()
		})
	}()
}

// scpView is the Files tab where the server has no SFTP: a path typed,
// downloaded, or files chosen and uploaded into its folder.
func (c *sshClient) scpView(key string, r *remoteFiles) {
	p := &c.panel
	p.ensureSigs()
	download := func() {
		if target := strings.TrimSpace(p.scpPathSig.Peek()); target != "" {
			c.downloadTo(r, target, "")
		}
	}
	ui.Column().Key("ssh-scp-"+key).Style(style.Padding(4, 12, 12, 12), style.Gap(12), style.Width(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(12), style.Gap(4), style.Radius(chipRadius), style.Background(style.Palette.Surface), style.Width(style.Fill)).Children(func() {
			ui.Text(L.FilesNoSFTP()).Style(style.FontWeight(style.Bold))
			ui.Text(L.FilesNoSFTPHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
		ui.TextInput(p.scpPathSig).Placeholder("~/").
			OnSubmit(download).OnChange(func() {
			p.scpPath = p.scpPathSig.Peek()
		}).Key("ssh-scp-path-" + key).Label(L.FilesPathOn(deviceShown(c.s.name))).Style(style.Width(style.Fill))
		empty := func() bool { return strings.TrimSpace(p.scpPathSig.Get()) == "" }
		ui.Row().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
			ui.PrimaryButton(L.FilesDownload()).Key("ssh-scp-get-" + key).Style(style.Grow(1)).Disabled(empty).OnClick(download)
			ui.Button(L.FilesUploadHere()).Key("ssh-scp-put-" + key).Style(style.Grow(1)).Disabled(empty).OnClick(func() {
				to := strings.TrimSpace(p.scpPathSig.Peek())
				if to == "" {
					return
				}
				if !strings.HasSuffix(to, "/") {
					to = pathDir(to)
				}
				c.chooseUpload(r, to)
			})
		})
		ui.Text(L.FilesSCPHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	})
}

// pathDir is the folder of a path typed for SCP, "~" for a bare name.
func pathDir(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return "~"
}

// transfersView lists the transfers, newest first, with Cancel, Show in
// folder or Try again, and Clear finished.
func (c *sshClient) transfersView(key string, r *remoteFiles) {
	p := &c.panel
	p.ensureSigs()
	type xferItem struct {
		x *fileXfer
		i int
	}
	items := func() []xferItem {
		p.rev.Get()
		xs := r.list()
		out := make([]xferItem, len(xs))
		for k := range xs {
			idx := len(xs) - 1 - k
			out[k] = xferItem{x: xs[idx], i: idx}
		}
		return out
	}
	ui.DynamicOn(func() bool {
		p.rev.Get()
		return len(r.list()) == 0
	}, func(empty bool) {
		if empty {
			ui.Text(L.FilesNoTransfers()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 12, 12, 12))
			ui.Box().Style(style.Grow(1))
			return
		}
		// Newest first; only the rows in view are built.
		ui.List(items, func(it xferItem) *fileXfer { return it.x }, func(it xferItem, _ ui.ListRow) {
			c.transferRow(key, r, it.x, it.i)
		}).Key("ssh-xfers-"+key).
			Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Padding(4, 12, 12, 12), style.Gap(6))
	})
	ui.Row().Style(style.Padding(0, 12, 12, 12)).Children(func() {
		ui.Button(L.FilesClearFinished()).Key("ssh-xfers-clear-" + key).OnClick(func() {
			r.clearFinished()
			p.bump()
		})
	})
}

// transferRow is one transfer: its direction and name, where it goes, its
// progress, and what can be done with it.
func (c *sshClient) transferRow(key string, r *remoteFiles, x *fileXfer, i int) {
	ctx := ui.Current()
	p := &c.panel
	arrow, where, ink := filesDown, L.FilesTo(x.dst), style.Palette.Success
	if x.up {
		arrow, ink = filesUpload, style.Palette.Accent
	}
	id := key + "-" + strconv.Itoa(i)
	readState := func() (state, why, at string, started time.Time, size, done int64) {
		p.rev.Get()
		r.mu.Lock()
		state, why, at, started = x.state, x.err, x.at, x.started
		r.mu.Unlock()
		return state, why, at, started, x.size.Load(), x.done.Load()
	}
	ui.Column().Key("ssh-xfer-"+id).Style(style.Padding(10, 12), style.Gap(6), style.Radius(chipRadius), style.Background(style.Palette.Surface), style.Width(style.Fill)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			ui.Icon(arrow).Style(style.FontSize(navIconSize), toneTextColor(ink))
			ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).Children(func() { ui.Text(x.name).Style(style.FontWeight(style.Bold), style.SingleLine(true)) })
			ui.DynamicOn(func() [2]string {
				st, _, at, _, _, _ := readState()
				return [2]string{st, at}
			}, func(sa [2]string) {
				state, at := sa[0], sa[1]
				switch state {
				case xferWaiting, xferRunning:
					ui.Button(L.ActionCancel()).Key("ssh-xfer-stop-" + id).OnClick(func() {
						x.cancel()
					})
				case xferDone:
					if at != "" && !x.up {
						ui.Button(L.FilesShowInFolder()).Key("ssh-xfer-show-" + id).OnClick(func() {
							ctx.OpenURL(fileURL(filepath.Dir(at)))
						})
					}
				default:
					ui.Button(L.FilesTryAgain()).Key("ssh-xfer-again-" + id).OnClick(func() {
						r.again(x)
					})
				}
			})
		})
		ui.Text(where).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		ui.ProgressBar(func() float64 {
			state, _, _, _, size, done := readState()
			frac := float64(0)
			if size > 0 {
				frac = min(float64(done)/float64(size), 1)
			}
			if state == xferDone {
				frac = 1
			}
			return frac
		}).Style(style.Width(style.Fill))
		ui.Row().Style(style.Width(style.Fill)).Children(func() {
			ui.Text(func() string {
				state, why, _, _, _, _ := readState()
				switch state {
				case xferRunning:
					if x.up {
						return L.FilesUploading()
					}
					return L.FilesDownloading()
				case xferDone:
					return L.FilesDone()
				case xferCanceled:
					return L.FilesCanceled()
				case xferFailed:
					return why
				}
				return L.FilesWaiting()
			}).Style(style.FontSize(sizeSmall), style.Grow(1), style.TextColor(func() style.Color {
				state, _, _, _, _, _ := readState()
				if state == xferFailed {
					return textTone(ctx.Theme(), style.Palette.Danger)
				}
				return style.Palette.Text
			}))
			ui.Text(func() string {
				state, _, _, started, size, done := readState()
				if state != xferRunning {
					return sizeLabel(size)
				}
				amount := L.FilesOf(sizeLabel(done), sizeLabel(size))
				if secs := time.Since(started).Seconds(); secs >= 1 {
					amount += " · " + sizeLabel(int64(float64(done)/secs)) + "/s"
				}
				return amount
			}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
	})
}

// questionView asks over the pane what a transfer waits on (a name taken),
// or whether to delete what was chosen.
func (c *sshClient) questionView(key string, r *remoteFiles) {
	p := &c.panel
	q := r.question()
	if q == nil && p.deleting == nil {
		return
	}

	ui.Box().Key("ssh-ask-"+key).Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0), style.Background(paletteScrim), style.Align(style.Center), style.Justify(style.Center), style.Padding(16)).Children(func() {
		ui.Column().Key("ssh-ask-card-"+key).Style(style.Width(style.Fill), style.MaxWidth(connectPanelW), style.Padding(20), style.Gap(12), style.Radius(paneRadius), style.Background(style.Palette.Background), style.BorderWidth(1), style.BorderColor(style.Palette.
			Border), style.Shadow(style.BoxShadow{X: 0, Y: 16, Blur: 40, Spread: 0, Color: sheetShadow})).Children(func() {
			if q != nil {
				c.conflictView(key, r, q)
				return
			}
			d := p.deleting
			ui.Text(L.FilesDeleteTitle(path.Base(d.path), deviceShown(c.s.name))).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
			ui.Text(L.FilesDeleteHint()).Style(style.TextColor(style.Palette.TextMuted))
			ui.Row().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
				ui.Row().Style(style.Grow(1))
				ui.Button(L.ActionCancel()).Key("ssh-del-no-" + key).OnClick(func() {
					p.deleting = nil
					p.bump()
				})
				ui.Button(L.FilesDelete()).Key("ssh-del-yes-" + key).OnClick(func() {
					p.deleting = nil
					p.bump()
					go func() {
						err := r.remove(d.path, d.dir)
						c.s.update(func() {
							p.note = ""
							if err != nil {
								p.note = fileError(err)
							}
							p.bump()
						})
					}()
				})
			})
		})
	})
}

// conflictView asks what to do with a name taken: Replace, Keep both or
// Skip, for this one or for the rest of what it came with.
func (c *sshClient) conflictView(key string, r *remoteFiles, q *fileQuestion) {
	where := q.where
	if where == "" {
		where = "/"
	}
	ui.Text(L.FilesTaken(q.name, path.Base(filepath.ToSlash(where)))).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
	ui.Text(L.FilesTakenHint(sizeWhen(q.there), sizeWhen(q.coming))).Style(style.TextColor(style.Palette.TextMuted))
	restSig := ui.NewSignal(c.panel.restToo)
	labelled(func() {
		ui.Switch(restSig, "").Key("ssh-ask-rest-" + key).Label(L.FilesForTheRest()).OnChange(func() {
			c.panel.restToo = restSig.Peek()
		})
	}, L.FilesForTheRest())
	ui.Row().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
		ui.Row().Style(style.Grow(1))
		answer := func(policy string) {
			r.answer(fileAnswer{policy: policy, rest: restSig.Peek()})
			c.panel.restToo = false
			restSig.Set(false)
			c.panel.bump()
		}
		ui.Button(L.FilesSkip()).Key("ssh-ask-skip-" + key).OnClick(func() {
			answer(policySkip)
		})
		ui.Button(L.FilesKeepBoth()).Key("ssh-ask-both-" + key).OnClick(func() {
			answer(policyBoth)
		})
		ui.PrimaryButton(L.FilesReplace()).Key("ssh-ask-replace-" + key).OnClick(func() {
			answer(policyReplace)
		})
	})
}

// sizeWhen words an entry by its size and when it changed.
func sizeWhen(e remoteEntry) string {
	when := ""
	if !e.mod.IsZero() {
		when = e.mod.Local().Format(time.DateTime)
	}
	switch {
	case e.dir && when == "":
		return L.FilesFolder()
	case e.dir:
		return L.FilesFolderAt(when)
	case when == "":
		return sizeLabel(e.size)
	}
	return L.FilesSizeAt(sizeLabel(e.size), when)
}

// deviceShown is a device's name without its Device ID.
func deviceShown(name string) string {
	shown, _ := splitTitle(name)
	return shown
}

// fileURL is a local folder as a file: URL, which the system opens.
func fileURL(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// panelTabs are the files panel's tabs: a segmented choice across its
// whole width, each tab as wide as the others.
func panelTabs(key string, tab *ui.Signal[int], onChange func(), labels ...func() string) {
	parts := ui.SegmentedBase(tab)
	parts.Group.Key(key).Style(
		style.Width(style.Fill), style.Padding(3), style.Gap(2), style.Radius(chipRadius),
		style.Background(style.Palette.Surface), style.BorderWidth(1), style.BorderColor(style.Palette.Border),
	).Label(L.FilesPanel()).OnChange(func() {
		if onChange != nil {
			onChange()
		}
	}).Children(func() {
		for _, label := range labels {
			parts.Segment().Style(
				style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(filesTabH),
				style.Align(style.Center), style.Justify(style.Center), style.Radius(chipRadius-2),
				style.Hover(style.Background(style.Palette.SurfaceHover)),
				style.Checked(
					style.Background(style.Palette.Background),
					style.Shadow(style.BoxShadow{X: 0, Y: 1, Blur: 2, Spread: 0, Color: paneShadow}),
				),
			).Children(func() { ui.Text(label).Style(style.SingleLine(true)) })
		}
	})
}
