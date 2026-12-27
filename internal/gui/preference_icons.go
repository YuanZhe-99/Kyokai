package gui

import (
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/YuanZhe-99/MyGo-UI/chrome"
	"github.com/egoist/mygo/ui"
)

// preferenceMark supplies the host's 24-unit line icons for shared controls.
func preferenceMark(paths string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" stroke="currentColor" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">` + paths + `</svg>`))
}

var (
	prefSystem   = preferenceMark(`<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M12 4h7q2 0 2 2v8q0 2-2 2h-7z" fill="currentColor" stroke="none"/><path d="M12 16v4M8 20h8"/>`)
	prefDay      = preferenceMark(`<circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1.5 1.5m11 11L19 19M5 19l1.5-1.5m11-11L19 5"/>`)
	prefNight    = preferenceMark(`<path d="M12 3a9 9 0 1 0 9 9A7 7 0 0 1 12 3Z"/>`)
	prefLanguage = preferenceMark(`<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3q-7 9 0 18q7-9 0-18Z"/>`)
	prefLayout   = preferenceMark(`<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>`)
	prefGeneral  = preferenceMark(`<path d="M3 5h3m4 0h11M3 12h11m4 0h3M3 19h5m4 0h9"/><circle cx="8" cy="5" r="2"/><circle cx="16" cy="12" r="2"/><circle cx="10" cy="19" r="2"/>`)
	prefClose    = preferenceMark(`<path d="M6 6l12 12M18 6 6 18"/>`)
)

// preferenceLanguages keeps the system option independent of the selected language tag.
func preferenceLanguages() []string { return []string{"en", "zh-Hans", "zh-Hant", "ja"} }

// preferenceAppearance labels the current mode and the next action in every navigation layout.
func preferenceAppearance(key string, read func() string, set func(string)) {
	chrome.AppearanceButton(key, chrome.Appearance{Current: read, Apply: set, Names: [3]string{L.AppearanceSystemHint(), L.AppearanceLightHint(), L.AppearanceDarkHint()}, Icons: [3]*ui.SVG{prefSystem, prefDay, prefNight}})
}
