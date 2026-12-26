package gui

import "testing"

// TestSurfaceSleepOrder keeps a suspend ahead of a restore while the attachment is busy.
func TestSurfaceSleepOrder(t *testing.T) {
	a := &App{visible: true, statusShown: true, statusUpdates: make(chan bool, 2)}
	other := &viewerWindow{surfaceVisible: true}
	a.viewerWins = []*viewerWindow{other}
	a.visible = false
	a.homeVisibilityChanged()
	if len(a.statusUpdates) != 0 {
		t.Fatal("main minimize hid detached surface")
	}
	a.suspended = true
	a.homeVisibilityChanged()
	other.surfaceVisible = false
	a.trayPanelOpen = true
	a.suspended = false
	a.homeVisibilityChanged()
	// The temporary panel closes before the reader runs and another window returns.
	a.trayPanelOpen = false
	a.homeVisibilityChanged()
	other.surfaceVisible = true
	a.homeVisibilityChanged()
	if len(a.statusUpdates) != 2 || <-a.statusUpdates || !<-a.statusUpdates {
		t.Fatal("missing suspend before detached restore")
	}
	a.suspended = true
	a.homeVisibilityChanged()
	other.surfaceVisible = false
	a.trayPanelOpen = true
	a.homeVisibilityChanged()
	a.trayPanelOpen = false
	a.suspended = false
	a.homeVisibilityChanged()
	if len(a.statusUpdates) != 1 || <-a.statusUpdates {
		t.Fatal("closed panel revived on resume")
	}
}

// TestSurfaceResumeLocked leaves all surfaces withdrawn until both inhibitors clear.
func TestSurfaceResumeLocked(t *testing.T) {
	a := &App{trayPanelOpen: true, statusShown: true, statusUpdates: make(chan bool, 2)}
	a.suspended = true
	a.homeVisibilityChanged()
	a.locked = true
	a.suspended = false
	a.homeVisibilityChanged()
	if len(a.statusUpdates) != 1 || <-a.statusUpdates {
		t.Fatal("resume overrode lock")
	}
	a.locked = false
	a.homeVisibilityChanged()
	if len(a.statusUpdates) != 1 || !<-a.statusUpdates {
		t.Fatal("unlock lost tray demand")
	}
}
