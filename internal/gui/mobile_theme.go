package gui

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
)

// Mobile Material Design 3 Expressive geometry and spacing tokens.
const (
	mobileWideMinW          float32 = 600
	mobileKeyboardThreshold float32 = 120
	mobileIslandH           float32 = 64
	mobileIslandBottom      float32 = 12
	mobileRailW             float32 = 88
	mobileTopBarH           float32 = 64
	mobileCardRadius        float32 = 20
	mobileSheetRadius       float32 = 28
	mobileBtnRadius         float32 = 24
	mobileChipRadius        float32 = 16
	mobileTileRadius        float32 = 16
	mobileNavPillW          float32 = 64
	mobileNavPillH          float32 = 32
	mobileNavPillRadius     float32 = 16
)

// mobileIslandShadow adapts the floating navigation island's drop shadow for
// light and dark appearances.
var mobileIslandShadow = s.LightDark(s.RGBA(0, 0, 0, 0.18), s.RGBA(0, 0, 0, 0.50))

// m3Morph gives Material 3 Expressive press-shape morphing: a pill or rounded
// corner at rest that smoothly squares to 12 dp while pressed.
func m3Morph(rest float32) s.Attr {
	return s.Of(
		s.Radius(rest),
		s.Pressed(s.Radius(12)),
		ui.Animate(&ui.Transition{
			Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut},
			Radius:    true,
		}),
	)
}

// mobileColors holds the Material Design 3 tonal palette and keyboard surface
// hierarchy used across Android controller views.
type mobileColors struct {
	Dark bool

	Primary              s.Color
	OnPrimary            s.Color
	PrimaryContainer     s.Color
	OnPrimaryContainer   s.Color
	SecondaryContainer   s.Color
	OnSecondaryContainer s.Color

	Surface                 s.Color
	SurfaceContainerLowest  s.Color
	SurfaceContainerLow     s.Color
	SurfaceContainer        s.Color
	SurfaceContainerHigh    s.Color
	SurfaceContainerHighest s.Color

	OnSurface        s.Color
	OnSurfaceVariant s.Color
	Outline          s.Color
	OutlineVariant   s.Color

	Error            s.Color
	OnError          s.Color
	ErrorContainer   s.Color
	OnErrorContainer s.Color

	Success s.Color
	Warning s.Color

	// On-screen keyboard tonal hierarchy (tray darker than functional keys,
	// character keys distinctly brighter/elevated in both light and dark modes).
	KbTray        s.Color
	KbKey         s.Color
	KbKeyPressed  s.Color
	KbFuncKey     s.Color
	KbFuncPressed s.Color
	KbKeyShadow   s.Color
}

// argbColor unpacks an Android 0xAARRGGBB color integer into style.Color.
func argbColor(c uint32) s.Color {
	return s.RGBA(uint8(c>>16), uint8(c>>8), uint8(c), float32(uint8(c>>24))/255)
}

// resolveMobileColors returns the active Material Design 3 tonal palette for
// dark, using Android 12+ Material You system colors when pal.Available is
// true, or Kyokai's jade-teal (#04342C seed) Material 3 palette otherwise.
func resolveMobileColors(dark bool, pal androidhost.MaterialPalette) mobileColors {
	if pal.Available {
		if dark {
			surf := argbColor(pal.SurfaceDark)
			low := argbColor(pal.SurfaceContainerLowDark)
			cont := argbColor(pal.SurfaceContainerDark)
			high := argbColor(pal.SurfaceContainerHighDark)
			highest := argbColor(pal.SurfaceContainerHighestDark)
			lowest := argbColor(pal.SurfaceContainerLowestDark)
			primary := argbColor(pal.PrimaryDark)
			return mobileColors{
				Dark:                    true,
				Primary:                 primary,
				OnPrimary:               argbColor(pal.OnPrimaryDark),
				PrimaryContainer:        argbColor(pal.PrimaryContainerDark),
				OnPrimaryContainer:      argbColor(pal.OnPrimaryContainerDark),
				SecondaryContainer:      argbColor(pal.SecondaryContainerDark),
				OnSecondaryContainer:    argbColor(pal.OnSecondaryContainerDark),
				Surface:                 surf,
				SurfaceContainerLowest:  lowest,
				SurfaceContainerLow:     low,
				SurfaceContainer:        cont,
				SurfaceContainerHigh:    high,
				SurfaceContainerHighest: highest,
				OnSurface:               argbColor(pal.OnSurfaceDark),
				OnSurfaceVariant:        argbColor(pal.OnSurfaceVariantDark),
				Outline:                 argbColor(pal.OutlineDark),
				OutlineVariant:          argbColor(pal.OutlineVariantDark),
				Error:                   s.Hex("#FFB4AB"),
				OnError:                 s.Hex("#690005"),
				ErrorContainer:          s.Hex("#93000A"),
				OnErrorContainer:        s.Hex("#FFDAD6"),
				Success:                 s.Hex("#6DD58C"),
				Warning:                 s.Hex("#FFB74D"),
				KbTray:                  lowest,
				KbKey:                   highest,
				KbKeyPressed:            highest.Mix(primary, 0.24),
				KbFuncKey:               cont,
				KbFuncPressed:           high,
				KbKeyShadow:             s.RGBA(0, 0, 0, 0.45),
			}
		}
		primary := argbColor(pal.PrimaryLight)
		cont := argbColor(pal.SurfaceContainerLight)
		high := argbColor(pal.SurfaceContainerHighLight)
		highest := argbColor(pal.SurfaceContainerHighestLight)
		lowest := argbColor(pal.SurfaceContainerLowestLight)
		return mobileColors{
			Dark:                    false,
			Primary:                 primary,
			OnPrimary:               argbColor(pal.OnPrimaryLight),
			PrimaryContainer:        argbColor(pal.PrimaryContainerLight),
			OnPrimaryContainer:      argbColor(pal.OnPrimaryContainerLight),
			SecondaryContainer:      argbColor(pal.SecondaryContainerLight),
			OnSecondaryContainer:    argbColor(pal.OnSecondaryContainerLight),
			Surface:                 argbColor(pal.SurfaceLight),
			SurfaceContainerLowest:  lowest,
			SurfaceContainerLow:     argbColor(pal.SurfaceContainerLowLight),
			SurfaceContainer:        cont,
			SurfaceContainerHigh:    high,
			SurfaceContainerHighest: highest,
			OnSurface:               argbColor(pal.OnSurfaceLight),
			OnSurfaceVariant:        argbColor(pal.OnSurfaceVariantLight),
			Outline:                 argbColor(pal.OutlineLight),
			OutlineVariant:          argbColor(pal.OutlineVariantLight),
			Error:                   s.Hex("#BA1A1A"),
			OnError:                 s.Hex("#FFFFFF"),
			ErrorContainer:          s.Hex("#FFDAD6"),
			OnErrorContainer:        s.Hex("#410002"),
			Success:                 s.Hex("#146C2E"),
			Warning:                 s.Hex("#B25E00"),
			KbTray:                  high,
			KbKey:                   lowest,
			KbKeyPressed:            highest.Mix(primary, 0.14),
			KbFuncKey:               highest.Mix(argbColor(pal.OutlineVariantLight), 0.35),
			KbFuncPressed:           highest.Mix(primary, 0.24),
			KbKeyShadow:             s.RGBA(0, 0, 0, 0.16),
		}
	}

	if dark {
		return mobileColors{
			Dark:                    true,
			Primary:                 s.Hex("#7FD8C5"),
			OnPrimary:               s.Hex("#00372E"),
			PrimaryContainer:        s.Hex("#005044"),
			OnPrimaryContainer:      s.Hex("#A6F2E2"),
			SecondaryContainer:      s.Hex("#334B46"),
			OnSecondaryContainer:    s.Hex("#CCE8E0"),
			Surface:                 s.Hex("#0F1513"),
			SurfaceContainerLowest:  s.Hex("#0A0F0E"),
			SurfaceContainerLow:     s.Hex("#171D1B"),
			SurfaceContainer:        s.Hex("#1B211F"),
			SurfaceContainerHigh:    s.Hex("#252B29"),
			SurfaceContainerHighest: s.Hex("#303634"),
			OnSurface:               s.Hex("#DEE4E1"),
			OnSurfaceVariant:        s.Hex("#BFC9C5"),
			Outline:                 s.Hex("#899390"),
			OutlineVariant:          s.Hex("#3F4946"),
			Error:                   s.Hex("#FFB4AB"),
			OnError:                 s.Hex("#690005"),
			ErrorContainer:          s.Hex("#93000A"),
			OnErrorContainer:        s.Hex("#FFDAD6"),
			Success:                 s.Hex("#6DD58C"),
			Warning:                 s.Hex("#FFB74D"),
			KbTray:                  s.Hex("#0B0F0E"),
			KbKey:                   s.Hex("#2B3230"),
			KbKeyPressed:            s.Hex("#3E4845"),
			KbFuncKey:               s.Hex("#1C2321"),
			KbFuncPressed:           s.Hex("#2C3633"),
			KbKeyShadow:             s.RGBA(0, 0, 0, 0.45),
		}
	}

	return mobileColors{
		Dark:                    false,
		Primary:                 s.Hex("#0E6B5C"),
		OnPrimary:               s.Hex("#FFFFFF"),
		PrimaryContainer:        s.Hex("#A6F2E2"),
		OnPrimaryContainer:      s.Hex("#00201A"),
		SecondaryContainer:      s.Hex("#CCE8E0"),
		OnSecondaryContainer:    s.Hex("#07201B"),
		Surface:                 s.Hex("#F5FBF9"),
		SurfaceContainerLowest:  s.Hex("#FFFFFF"),
		SurfaceContainerLow:     s.Hex("#EFF5F3"),
		SurfaceContainer:        s.Hex("#E9F0EE"),
		SurfaceContainerHigh:    s.Hex("#E2EAE8"),
		SurfaceContainerHighest: s.Hex("#DCE4E2"),
		OnSurface:               s.Hex("#171D1B"),
		OnSurfaceVariant:        s.Hex("#3F4946"),
		Outline:                 s.Hex("#6F7976"),
		OutlineVariant:          s.Hex("#BFC9C5"),
		Error:                   s.Hex("#BA1A1A"),
		OnError:                 s.Hex("#FFFFFF"),
		ErrorContainer:          s.Hex("#FFDAD6"),
		OnErrorContainer:        s.Hex("#410002"),
		Success:                 s.Hex("#146C2E"),
		Warning:                 s.Hex("#B25E00"),
		KbTray:                  s.Hex("#DCE3E2"),
		KbKey:                   s.Hex("#FFFFFF"),
		KbKeyPressed:            s.Hex("#D9E4E2"),
		KbFuncKey:               s.Hex("#C8D3D1"),
		KbFuncPressed:           s.Hex("#B4C2C0"),
		KbKeyShadow:             s.RGBA(0, 0, 0, 0.16),
	}
}

// mobileUITheme adapts MyGo's base theme to Material 3 tokens so even shared
// desktop sub-views (Networks, Sign-in Keys, About) render harmoniously on mobile.
func mobileUITheme(base *ui.Theme, mc mobileColors) *ui.Theme {
	r := *base
	r.Dark = mc.Dark
	r.Background = mc.Surface
	r.Surface = mc.SurfaceContainerLow
	r.SurfaceHover = mc.SurfaceContainerHigh
	r.SurfacePressed = mc.SurfaceContainerHighest
	r.Border = mc.OutlineVariant
	r.Text = mc.OnSurface
	r.TextMuted = mc.OnSurfaceVariant
	r.Accent = mc.Primary
	r.AccentHover = mc.Primary
	r.AccentPressed = mc.Primary
	r.AccentText = mc.OnPrimary
	r.Selection = mc.Primary.Alpha(0.25)
	r.Focus = mc.Primary.Alpha(0.55)
	r.Danger = mc.Error
	r.Warning = mc.Warning
	r.Success = mc.Success
	r.Radius = 16
	r.Spacing = 4
	return &r
}

// applyMobileThemes installs the Material 3 light and dark themes on c using
// pal so c.Theme() tracks system appearance without rewriting itself in a view.
func applyMobileThemes(c *ui.Context, pal androidhost.MaterialPalette) {
	c.SetThemes(
		mobileUITheme(ui.LightTheme(), resolveMobileColors(false, pal)),
		mobileUITheme(ui.DarkTheme(), resolveMobileColors(true, pal)),
	)
}

// mobilePaletteFor returns the Material 3 palette for the active context theme.
func (a *App) mobilePaletteFor() mobileColors {
	return a.mobilePaletteForCtx(ui.Current())
}

// mobilePaletteForCtx returns the Material 3 palette for c's theme; safe inside
// reactive closures that captured c from their enclosing view.
func (a *App) mobilePaletteForCtx(c *ui.Context) mobileColors {
	return a.mobilePaletteForDark(c.Theme().Dark)
}

// mobilePaletteForDark returns the Material 3 palette for an explicit dark
// flag without reading c.Theme() (safe inside untracked ui.DynamicOn builders).
func (a *App) mobilePaletteForDark(dark bool) mobileColors {
	var pal androidhost.MaterialPalette
	if a != nil && a.mobile != nil {
		pal = a.mobile.palette
	}
	return resolveMobileColors(dark, pal)
}

// m3TopBar renders a Material 3 TopAppBar with circular ripple action slots.
func m3TopBar(mc mobileColors, o mobile.TopBarOptions) {
	bg := mc.Surface
	if o.Background != (s.Color{}) {
		bg = o.Background
	}
	leftPad := float32(16)
	if o.Leading != nil {
		leftPad = 6
	}
	rightPad := float32(16)
	if o.Trailing != nil {
		rightPad = 10
	}
	ui.Row().Style(s.Width(s.Fill), s.Height(mobileTopBarH), s.Padding(0, rightPad, 0, leftPad), s.Gap(6), s.Background(bg), s.NoShrink(true), s.Align(s.Center)).Role(ui.RoleGroup).Children(func() {
		if o.Leading != nil {
			o.Leading()
		}
		ui.Text(o.Title).Style(s.FontSize(22), s.FontWeight(600), s.TextColor(mc.OnSurface), s.SingleLine(true), s.Grow(1), s.MinWidth(0)).
			Role(ui.RoleHeading).Level(1)
		if o.Trailing != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(4)).Children(o.Trailing)
		}
	})
}

// m3IconButton renders a circular 48dp Material 3 Expressive icon button with
// press-shape morphing and Ink ripple.
func m3IconButton(key string, icon *ui.SVG, label string, fg, bg s.Color) ui.Element {
	b := ui.ButtonBase().Key(key).Style(s.Width(48), s.Height(48), s.Background(bg), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip), m3Morph(24)).Label(label)
	mobile.Ink(b)
	b.Children(func() {
		ui.Icon(icon).Style(s.Width(22), s.Height(22), s.TextColor(fg))
	})
	return b
}

// m3FilledButton renders a full-pill Material 3 Expressive primary filled button.
func m3FilledButton(mc mobileColors, key, label string, disabled bool) ui.Element {
	bg, fg := mc.Primary, mc.OnPrimary
	if disabled {
		bg = mc.OnSurface.Alpha(0.12)
		fg = mc.OnSurface.Alpha(0.38)
	}
	b := ui.ButtonBase().Key(key).Style(s.Height(48), s.Padding(0, 20, 0, 20), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip), s.Background(bg), m3Morph(mobileBtnRadius)).Disabled(disabled).Label(label)
	mobile.Ink(b)
	b.Children(func() {
		ui.Text(label).Style(s.FontSize(14), s.FontWeight(600), s.TextColor(fg), s.SingleLine(true))
	})
	return b
}

// m3FilledIconButton renders a Material 3 Expressive primary filled action
// button with a leading icon and bold label.
func m3FilledIconButton(mc mobileColors, key string, icon *ui.SVG, label string, disabled bool) ui.Element {
	bg, fg := mc.Primary, mc.OnPrimary
	if disabled {
		bg = mc.OnSurface.Alpha(0.12)
		fg = mc.OnSurface.Alpha(0.38)
	}
	b := ui.ButtonBase().Key(key).Style(s.Height(52), s.Padding(0, 20, 0, 20), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip), s.Background(bg), m3Morph(26)).Disabled(disabled).Label(label)
	mobile.Ink(b)
	b.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
			ui.Icon(icon).Style(s.Width(20), s.Height(20), s.TextColor(fg), s.NoShrink(true))
			ui.Text(label).Style(s.FontSize(15), s.FontWeight(700), s.TextColor(fg), s.SingleLine(true))
		})
	})
	return b
}

// m3ActionTile renders a Material 3 Expressive rounded action tile with a
// leading icon and label for paired 2-column device actions (Wake, SSH, RDP,
// VNC, NanoKVM).
func m3ActionTile(mc mobileColors, key string, icon *ui.SVG, label string, tonal bool) ui.Element {
	attrs := []s.Attr{
		s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(52),
		s.Padding(0, 14, 0, 14), s.Align(s.Center), s.Justify(s.Start),
		s.Overflow(s.Clip), m3Morph(mobileTileRadius),
	}
	iconFg, textFg := mc.Primary, mc.OnSurface
	if tonal {
		attrs = append(attrs, s.Background(mc.SecondaryContainer))
		iconFg, textFg = mc.OnSecondaryContainer, mc.OnSecondaryContainer
	} else {
		attrs = append(attrs, s.Background(mc.SurfaceContainerHigh), s.BorderWidth(1), s.BorderColor(mc.OutlineVariant.Alpha(0.55)))
	}
	b := ui.ButtonBase().Key(key).Style(attrs...).Label(label)
	mobile.Ink(b)
	b.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.Icon(icon).Style(s.Width(18), s.Height(18), s.TextColor(iconFg), s.NoShrink(true))
			ui.Text(label).Style(s.FontSize(14), s.FontWeight(600), s.TextColor(textFg), s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
		})
	})
	return b
}

// m3TonalButton renders a full-pill Material 3 Expressive secondary tonal button.
func m3TonalButton(mc mobileColors, key, label string, disabled bool) ui.Element {
	bg, fg := mc.SecondaryContainer, mc.OnSecondaryContainer
	if disabled {
		bg = mc.OnSurface.Alpha(0.12)
		fg = mc.OnSurface.Alpha(0.38)
	}
	b := ui.ButtonBase().Key(key).Style(s.Height(46), s.Padding(0, 16, 0, 16), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip), s.Background(bg), m3Morph(mobileBtnRadius)).Disabled(disabled).Label(label)
	mobile.Ink(b)
	b.Children(func() {
		ui.Text(label).Style(s.FontSize(14), s.FontWeight(600), s.TextColor(fg), s.SingleLine(true))
	})
	return b
}

// m3OutlinedButton renders a full-pill Material 3 Expressive outlined button.
func m3OutlinedButton(mc mobileColors, key, label string, fg s.Color, disabled bool) ui.Element {
	if fg == (s.Color{}) {
		fg = mc.Primary
	}
	border := mc.OutlineVariant
	if disabled {
		fg = mc.OnSurface.Alpha(0.38)
		border = mc.OutlineVariant.Alpha(0.38)
	}
	b := ui.ButtonBase().Key(key).Style(s.Height(46), s.Padding(0, 16, 0, 16), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip), s.Background(mc.SurfaceContainerLow), s.BorderWidth(1), s.BorderColor(border), m3Morph(mobileBtnRadius)).Disabled(disabled).Label(label)
	mobile.Ink(b)
	b.Children(func() {
		ui.Text(label).Style(s.FontSize(14), s.FontWeight(600), s.TextColor(fg), s.SingleLine(true))
	})
	return b
}

// m3Card returns a soft Material 3 rounded container card.
func m3Card(mc mobileColors, key string) ui.Element {
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Padding(16), s.Gap(10), s.Radius(mobileCardRadius), s.Background(mc.SurfaceContainerLow), s.BorderWidth(1), s.BorderColor(mc.OutlineVariant.Alpha(0.45)))
}

// m3TonalCard returns an elevated-tone Material 3 container card without heavy borders.
func m3TonalCard(mc mobileColors, key string) ui.Element {
	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Padding(16), s.Gap(10), s.Radius(mobileCardRadius), s.Background(mc.SurfaceContainer))
}

// m3Segmented renders a Material 3 SegmentedButton pill with leading checkmark on
// the active segment and Ink ripples.
func m3Segmented(mc mobileColors, key string, selected int, onChange func(int), labels ...string) {
	sel := ui.NewSignal(selected)
	parts := ui.SegmentedBase(sel)
	track := parts.Group.Key(key).Style(
		s.Width(s.Fill), s.Height(42), s.Radius(21),
		s.Background(mc.SurfaceContainerLow),
		s.BorderWidth(1), s.BorderColor(mc.OutlineVariant),
		s.Overflow(s.Clip),
	).OnChange(func() {
		if onChange != nil {
			onChange(sel.Peek())
		}
	})
	track.Children(func() {
		for i, label := range labels {
			if i > 0 {
				ui.Box().Style(s.Width(1), s.Height(s.Fill), s.Background(mc.OutlineVariant))
			}
			idx := i
			seg := parts.Segment().Style(
				s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(s.Fill),
				s.Padding(0, 8), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip),
				s.Checked(s.Background(mc.SecondaryContainer)),
			)
			mobile.Ink(seg)
			seg.Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Gap(5)).Children(func() {
					ui.Show(func() bool { return sel.Get() == idx }, func() {
						ui.Icon(rowCheck).Style(s.FontSize(15), s.TextColor(mc.OnSecondaryContainer))
					})
					ui.Text(label).Style(
						s.FontSize(13),
						s.FontWeight(func() s.Weight {
							if sel.Get() == idx {
								return 600
							}
							return 500
						}),
						s.TextColor(func() s.Color {
							if sel.Get() == idx {
								return mc.OnSecondaryContainer
							}
							return mc.OnSurfaceVariant
						}),
						s.SingleLine(true),
					)
				})
			})
		}
	})
}

// m3Switch renders Material's animated Switch widget with haptics and notifies
// onChange whenever the user toggles it.
func m3Switch(key string, on bool, label string, onChange func(bool)) {
	sig := ui.NewSignal(on)
	mobile.Switch(sig, label).Key(key)
	if onChange != nil {
		cur := on
		ui.Watch(sig.Get, func(v, _ bool) {
			if v != cur {
				cur = v
				onChange(v)
			}
		})
	}
}

// m3StatusChip renders a pill-shaped status badge with a leading colored dot,
// optionally clickable with an Ink ripple.
func m3StatusChip(mc mobileColors, key, text string, col s.Color, clickable bool) ui.Element {
	c := ui.Current()
	t := c.Theme()
	bg := col.Alpha(0.14)
	if mc.Dark {
		bg = col.Alpha(0.18)
	}
	fg := textTone(t, col)
	if col == mc.OnSurfaceVariant || col == t.TextMuted || col == s.Palette.TextMuted {
		bg = mc.SurfaceContainerHigh
		fg = mc.OnSurfaceVariant
	}
	var pill ui.Element
	if clickable {
		pill = ui.ButtonBase().Key(key).Style(s.Height(30), s.Padding(0, 12), s.Radius(15), s.Background(bg), s.Align(s.Center), s.Justify(s.Center), s.Overflow(s.Clip)).Label(text)
		mobile.Ink(pill)
	} else {
		pill = ui.Row().Style(s.Height(28), s.Padding(0, 10), s.Radius(14), s.Background(bg), s.Align(s.Center))
	}
	pill.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.Width(7), s.Height(7), s.Radius(3.5), s.Background(col), s.NoShrink(true))
			ui.Text(text).Style(s.FontSize(12), s.FontWeight(600), s.TextColor(fg), s.SingleLine(true), s.MaxWidth(homeCardMinW/2))
		})
	})
	return pill
}
