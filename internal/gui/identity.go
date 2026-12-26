package gui

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// identityBackup is Device identity's rows of back up or restore, and
// reset. The passphrase field is write-only and cleared after each use.
func (a *App) identityBackup(r *rows) {
	a.ensureSigs()
	pass := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.passphrase
	}, a.uiRev)
	busy := func() bool {
		a.uiRev.Get()
		return a.isBusy("identity")
	}
	r.row("backup", tile(rowArchive), setting{title: L.BackupTitle(), about: L.BackupAbout(), more: L.BackupHint()}, func() {
		ui.TextInput(pass).Password(true).Placeholder(L.BackupPassphrase()).Key("backup-pass").Label(L.BackupPassphrase()).Style(s.Width(170)).Disabled(busy).OnChange(func() {
			a.mu.Lock()
			a.passphrase = pass.Peek()
			a.mu.Unlock()
		})
		ui.Button(L.ActionBackUp()).Key("backup-save").Disabled(func() bool { return busy() || pass.Get() == "" }).OnClick(func() {
			a.mu.Lock()
			id := ""
			if a.status != nil {
				id = a.status.DeviceID
			}
			a.mu.Unlock()
			go a.backUp(pass.Peek(), id)
		})
		ui.Button(L.ActionRestore()).Key("backup-restore").Disabled(func() bool { return busy() || pass.Get() == "" }).OnClick(func() {
			go a.restore(pass.Peek())
		})
	})
	r.row("reset-id", tile(rowRefresh), setting{title: L.ResetTitle(), about: L.ResetAbout(), more: L.ResetHint()}, func() {
		ui.Button(L.ActionReset()).Key("reset-go").Disabled(busy).OnClick(func() {
			go a.resetIdentity()
		})
	})
}

// backUp asks where to save, then writes the encrypted backup there.
// Side effects: writes a file readable only by this user.
func (a *App) backUp(passphrase, deviceID string) {
	if runtime.GOOS == "android" {
		var doc []byte
		a.identityRequest(localapi.Request{Type: localapi.RequestIdentityExport, Backup: &localapi.IdentityBackup{Passphrase: passphrase}},
			func(resp *localapi.Response) { doc = []byte(resp.Document) })
		if doc == nil {
			return
		}
		dir, err := os.MkdirTemp("", "kyokai-identity-*")
		if err != nil {
			a.update(func() { a.setToast(err.Error(), true) })
			return
		}
		defer os.RemoveAll(dir)
		tmp := filepath.Join(dir, "backup.json")
		if err := os.WriteFile(tmp, doc, 0o600); err != nil {
			a.update(func() { a.setToast(err.Error(), true) })
			return
		}
		saved, err := mygo.Dialog.SaveCopy(tmp, "kyokai-identity-"+deviceID+".json")
		a.update(func() {
			if err != nil {
				a.setToast(err.Error(), true)
			} else if saved != "" {
				a.setToast(L.BackupSaved(), false)
			}
		})
		return
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: a.window, Title: L.ActionBackUp(), DefaultPath: "kyokai-identity-" + deviceID + ".json",
		Filters: []mygo.FileFilter{{Name: L.BackupFileKind(), Extensions: []string{"json"}}},
	})
	if err != nil || path == "" {
		return
	}
	// The file is written after the request, outside a.mu (identityRequest
	// runs then under it, on this goroutine).
	var doc []byte
	a.identityRequest(localapi.Request{Type: localapi.RequestIdentityExport, Backup: &localapi.IdentityBackup{Passphrase: passphrase}},
		func(resp *localapi.Response) { doc = []byte(resp.Document) })
	if doc == nil {
		return
	}
	err = os.WriteFile(path, doc, 0o600)
	a.update(func() {
		if err != nil {
			a.setToast(err.Error(), true)
			return
		}
		a.setToast(L.BackupSaved(), false)
	})
}

// restore asks for a backup file and replaces this device's identity.
func (a *App) restore(passphrase string) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: a.window, Title: L.ActionRestore(),
		Filters: []mygo.FileFilter{{Name: L.BackupFileKind(), Extensions: []string{"json"}}},
	})
	if err != nil || len(paths) == 0 {
		return
	}
	doc, err := os.ReadFile(paths[0])
	if err != nil {
		a.update(func() { a.setToast(err.Error(), true) })
		return
	}
	if !a.confirm(L.RestoreConfirm(), L.ActionRestore()) {
		return
	}
	a.identityRequest(localapi.Request{Type: localapi.RequestIdentityImport,
		Backup: &localapi.IdentityBackup{Document: string(doc), Passphrase: passphrase}},
		func(*localapi.Response) { a.setToast(L.IdentityReplaced(), false) })
}

// resetIdentity gives this device a new identity after the user confirms.
func (a *App) resetIdentity() {
	if !a.confirm(L.ResetConfirm(), L.ActionReset()) {
		return
	}
	a.identityRequest(localapi.Request{Type: localapi.RequestIdentityReset},
		func(*localapi.Response) { a.setToast(L.IdentityReplaced(), false) })
}

// confirm asks a yes/no question about a step that cannot be undone.
func (a *App) confirm(message, action string) bool {
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: a.window, Type: mygo.MessageWarning, Title: action, Message: message,
		Buttons: []string{action, L.ActionCancel()}, DefaultButton: 1, CancelButton: 1,
	})
	return err == nil && res.Button == 0
}

// identityRequest sends one identity request; then runs on success, under
// a.mu on the calling goroutine (a.update), so it does no I/O. The
// passphrase field is cleared either way.
func (a *App) identityRequest(req localapi.Request, then func(*localapi.Response)) {
	a.update(func() { a.busy["identity"] = true })
	resp, err := a.requestWith(req)
	a.update(func() {
		delete(a.busy, "identity")
		a.passphrase = ""
		var refused *localapi.RequestError
		switch {
		case errors.As(err, &refused):
			a.setToast(refused.Message, true)
		case err != nil:
			a.setToast(L.EngineDown(), true)
		default:
			then(resp)
		}
	})
}

// startOver gives up the saved identity that cannot be unlocked: the engine
// moves it aside, untouched, and keeps a new identity from now on.
// Side effects: a new Device ID; the network reconnects with it.
func (a *App) startOver() {
	a.update(func() { a.busy["start-over"] = true })
	go func() {
		_, err := a.request(localapi.RequestStartOver)
		a.update(func() {
			delete(a.busy, "start-over")
			if err != nil {
				a.setToast(err.Error(), true)
			} else {
				a.setToast(L.StartOverDone(), false)
			}
		})
	}()
}
