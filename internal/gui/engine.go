package gui

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// EngineEnv overrides where kyokai-svc is (development).
const EngineEnv = "KYOKAI_SVC"

// engineChild runs the No privileges engine as a child tied to this process:
// by a lifeline pipe on macOS, by watching our PID on Windows (a pipe cannot
// be handed to a child there). When the GUI exits, even by a crash, the
// engine stops.
type engineChild struct {
	mu       sync.Mutex
	cmd      *exec.Cmd
	done     chan struct{}
	lifeline *os.File // write end, held for the GUI's lifetime
	starts   []time.Time
}

// engineBinary finds kyokai-svc: $KYOKAI_SVC, the app's resources/bin, then
// next to the GUI.
func engineBinary() (string, error) {
	name := "kyokai-svc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if p := os.Getenv(EngineEnv); p != "" {
		return p, nil
	}
	var dirs []string
	if res, err := mygo.App.Path(mygo.PathResources); err == nil && res != "" {
		dirs = append(dirs, filepath.Join(res, "bin"))
	}
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(exe), "bin"), filepath.Dir(exe))
	}
	for _, d := range dirs {
		if p := filepath.Join(d, name); fileExists(p) {
			return p, nil
		}
	}
	return "", errors.New("kyokai-svc not found")
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ensure starts the engine unless one already answers on the socket, and
// waits until it does.
// Notes: a child that is still running (for example, waiting on a Linux Secret
// Service unlock prompt) is waited on instead of killed and respawned; three
// fresh starts within a minute are reported instead of retried.
func (e *engineChild) ensure(ctx context.Context, socket string) error {
	client := localapi.NewClient(socket)
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, err := client.Do(probeCtx, localapi.Request{Type: localapi.RequestStatus})
	cancel()
	if err == nil {
		return nil
	}
	e.mu.Lock()
	if ctx.Err() != nil {
		e.mu.Unlock()
		return ctx.Err()
	}
	if e.cmd != nil && e.done != nil {
		select {
		case <-e.done:
		default:
			done := e.done
			e.mu.Unlock()
			return waitEngineReady(ctx, client, done, 10*time.Second)
		}
	}
	now := time.Now()
	recent := e.starts[:0]
	for _, t := range e.starts {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	e.starts = recent
	if len(e.starts) >= 3 {
		e.mu.Unlock()
		return errors.New("the engine keeps stopping")
	}
	bin, err := engineBinary()
	if err != nil {
		e.mu.Unlock()
		return err
	}
	var cmd *exec.Cmd
	var r, w *os.File
	if runtime.GOOS == "windows" {
		cmd = exec.Command(bin, "run", "--host", "user", "--socket", socket, "--parent-pid", strconv.Itoa(os.Getpid()))
		hideWindow(cmd)
	} else {
		if r, w, err = os.Pipe(); err != nil {
			e.mu.Unlock()
			return err
		}
		cmd = exec.Command(bin, "run", "--host", "user", "--socket", socket, "--lifeline-fd", "3")
		cmd.ExtraFiles = []*os.File{r}
	}
	if err := cmd.Start(); err != nil {
		if r != nil {
			r.Close()
			w.Close()
		}
		e.mu.Unlock()
		return fmt.Errorf("start the engine: %w", err)
	}
	if r != nil {
		r.Close()
	}
	if e.lifeline != nil {
		e.lifeline.Close()
	}
	done := make(chan struct{})
	e.cmd, e.done, e.lifeline = cmd, done, w
	e.starts = append(e.starts, now)
	e.mu.Unlock()
	// An engine that ends with an error (a crash among them) is noted in
	// the GUI's crash log, where its standard logger writes.
	go func() {
		if err := cmd.Wait(); err != nil {
			log.Printf("the engine ended: %v", err)
		}
		e.mu.Lock()
		if e.cmd == cmd {
			e.cmd, e.done = nil, nil
		}
		e.mu.Unlock()
		close(done)
	}()
	return waitEngineReady(ctx, client, done, 10*time.Second)
}

// waitEngineReady polls client until RequestStatus answers, done closes (the
// child exited), ctx ends, or timeout expires. Each probe is capped at 2 s so
// a socket bound while store::open waits on an unlock prompt cannot overrun
// timeout or block past child exit.
func waitEngineReady(ctx context.Context, client *localapi.Client, done <-chan struct{}, timeout time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if done != nil {
		go func() {
			select {
			case <-done:
				cancel()
			case <-waitCtx.Done():
			}
		}()
	}
	for {
		pctx, pcancel := context.WithTimeout(waitCtx, 2*time.Second)
		_, err := client.Do(pctx, localapi.Request{Type: localapi.RequestStatus})
		pcancel()
		if err == nil {
			return nil
		}
		if done != nil {
			select {
			case <-done:
				return errors.New("the engine stopped while starting")
			default:
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if waitCtx.Err() != nil {
			return errors.New("the engine did not start")
		}
		select {
		case <-waitCtx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// stop ends the engine and waits briefly for the child to exit: the engine is
// asked to shut down and the lifeline closes (macOS). On Windows the engine
// would also notice our exit, but an update must replace its files first.
func (e *engineChild) stop(socket string) {
	// A cancelled ensure may already be inside cmd.Start. Wait until it has
	// published the child before sending the shutdown request.
	e.mu.Lock()
	lifeline, done := e.lifeline, e.done
	e.lifeline = nil
	e.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client := localapi.NewClient(socket)
	_, _ = client.Do(ctx, localapi.Request{Type: localapi.RequestShutdown})
	if lifeline != nil {
		lifeline.Close()
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// nextAttachDelay limits repeated failed background starts while keeping interactive retries short.
func nextAttachDelay(previous time.Duration, visible bool) time.Duration {
	if visible || previous == 0 {
		return 2 * time.Second
	}
	return min(previous*2, 30*time.Second)
}

// connectLoop keeps a session attached to the engine, starting the engine
// when needed, until the GUI stops.
func (a *App) connectLoop() {
	var delay time.Duration
	for a.ctx.Err() == nil {
		attach, stop := context.WithCancel(a.ctx)
		a.mu.Lock()
		socket := a.socket
		a.reattach = stop
		if wait := a.installWait; wait != nil && socket == a.userSocket {
			a.mu.Unlock()
			select {
			case <-attach.Done():
			case <-wait:
			}
			stop()
			continue
		}
		a.mu.Unlock()
		client := localapi.NewClient(socket)
		// The helper is a service: only the GUI's own engine is started.
		var err error
		if runtime.GOOS == "android" {
			err = a.ensureInProcessEngine(attach, socket)
		} else if socket == a.userSocket {
			err = a.engine.ensure(attach, socket)
		}
		if err == nil {
			a.mu.Lock()
			visible := a.surfaceVisibleLocked()
			// One withdrawal can precede the latest surface state across sleep.
			updates := make(chan bool, 2)
			a.statusSuspended = false
			a.statusUpdates, a.statusShown = updates, visible
			a.mu.Unlock()
			stream, end := context.WithCancel(attach)
			err = client.AttachVisible(stream, &visible, updates, a.attachedStatus(stream))
			end()
		}
		// A handoff, shutdown or surface transition interrupts the retry delay.
		// Keep the attachment context intact until failure has been recorded.
		wake := make(chan bool, 1)
		a.updateStatus(func() {
			a.statusUpdates, a.statusShown = wake, a.surfaceVisibleLocked()
			a.statusSuspended = false
			if a.connected || attach.Err() != nil {
				delay = 0
			}
			delay = nextAttachDelay(delay, a.statusShown)
			if attach.Err() == nil {
				if a.connected {
					a.resetEngineLocked()
				}
				a.connected, a.engineErr = false, fmt.Sprint(err)
			}
		})
		select {
		case <-attach.Done():
		case <-wake:
		case <-time.After(delay):
		}
		stop()
	}
}

// attachedStatus is what an attached session does with each status: takes
// it, and with the first one from a running core (not parked) tells the
// engine this GUI's settings (sendSettings), again each second until they
// all arrive or the session ends.
// Notes: the engine starts with Kyokai's windows hidden and guarded and
// nothing shared. The settings once went before attaching, and a helper
// that was starting (after an update) or parked lost them for good: Kyokai
// showed in the picture but took no input, until the GUI restarted.
func (a *App) attachedStatus(ctx context.Context) func(*localapi.Status) error {
	sent := false
	return func(st *localapi.Status) error {
		if !a.acceptStatus(ctx, st) {
			return ctx.Err()
		}
		if !sent && st.Moved == "" {
			sent = true
			go func() {
				for ctx.Err() == nil && !a.sendSettings() {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Second):
					}
				}
			}()
		}
		return nil
	}
}

// statusPushed takes a status the engine pushed: the state changes under
// the lock, then what they announce outside it — a notification and the
// window for a controller waiting for this user (even with the window
// hidden) — and the connections' tabs on the main thread.
// Notes: MyGo's notifications and window calls wait for the main thread,
// which takes a.mu to draw: made under the lock they froze the app for good
// (the first connection to a Mac host, where the first notification of a
// run waits for macOS to answer whether Kyokai may show them).
func (a *App) statusPushed(st *localapi.Status) {
	a.acceptStatus(a.ctx, st)
}

// acceptStatus checks the attachment under the same lock as a socket handoff.
// Returns: false for late events, before any notification or settings request.
func (a *App) acceptStatus(ctx context.Context, st *localapi.Status) bool {
	var asking string
	var reloadNets bool
	var promotedChanged bool
	var syncSessions, watchChanged bool
	var accepted bool
	a.updateStatus(func() {
		if ctx.Err() != nil {
			return
		}
		accepted = true
		// If the engine restarted, rebuilt its core in place (for example when
		// a locked credential store unlocked), or an earlier network.profiles
		// fetch failed, clear stale caches so Networks and Keys re-fetch.
		identityChanged := a.status != nil && (a.status.DeviceID != st.DeviceID || a.status.Persistence != st.Persistence)
		reconnected := !a.connected || (a.status != nil && !st.Started.IsZero() && !a.status.Started.Equal(st.Started)) || identityChanged
		prev := a.status
		watchChanged = reconnected || prev == nil || prev.Protected != st.Protected
		syncSessions = a.mobile != nil || len(a.viewers) > 0 || len(a.closed) > 0
		for _, s := range st.Sessions {
			if s.Role == "controller" && s.State == "connected" {
				syncSessions = true
				break
			}
		}
		if reconnected {
			a.resetEngineLocked()
			prev = nil
		} else if prev == nil || prev.PasswordSerial != st.PasswordSerial {
			a.password, a.passwordFor, a.showPassword = "", 0, false
		}
		if fresh := newRequests(prev, st); len(fresh) > 0 {
			asking = fresh[0].DeviceID
		}
		if !a.busy["network"] && (reconnected || a.net.loadErr || (a.net.loaded && len(a.net.profiles) == 0 && len(st.Network.Networks) > 0)) {
			a.net.loaded = false
			a.net.loadErr = false
			reloadNets = true
		}
		a.permissionsChanged(st)
		a.helperChanged(st)
		a.storesChanged(st)
		if a.applyPromotedIDsLocked(st.PromotedIDs) {
			promotedChanged = true
		}
		a.recordSamples(st, time.Now())
		a.status, a.connected, a.engineErr = st, true, ""
	})
	if !accepted {
		return false
	}
	if watchChanged {
		a.homeVisibilityChanged()
	}
	if asking != "" {
		go a.notify("request", L.RequestTitle(formatDeviceID(asking)), L.RequestNotify())
		go a.Focus()
	}
	if !syncSessions && !promotedChanged && !reloadNets {
		return true
	}
	// The connections' tabs follow the sessions (main thread), with or
	// without the main window.
	a.later(func() {
		if promotedChanged {
			a.bumpPrefs()
		}
		if reloadNets {
			a.bumpUI()
		}
		if syncSessions {
			a.syncViewers()
		}
		if runtime.GOOS == "android" {
			a.mobileSyncSessions()
		}
	})
	return true
}

// resetEngineLocked retires requests and private UI state owned by an old engine.
// Notes: callers hold a.mu. A password serial and request IDs can repeat across engines.
func (a *App) resetEngineLocked() {
	if a.probeCancel != nil {
		a.probeCancel()
		a.probeCancel = nil
	}
	a.engineGen++
	a.watch.sent, a.watch.at, a.probedAt = lease{}, time.Time{}, time.Time{}
	a.password, a.passwordFor, a.showPassword = "", 0, false
	a.net, a.keys, a.access = netState{}, keysState{}, accessForm{}
	a.grants = make(map[uint64][]string)
	a.soundDevices, a.soundDevicesLoaded = nil, false
	delete(a.busy, "access")
	delete(a.busy, "network")
}

// engineClientLocked binds a page request to the current socket and reply generation.
func (a *App) engineClientLocked() (*localapi.Client, uint64) {
	return localapi.NewClient(a.socket), a.engineGen
}

// updateEngine publishes a page result only while the originating engine is current.
func (a *App) updateEngine(gen uint64, fn func()) {
	a.update(func() {
		if gen == a.engineGen && a.ctx.Err() == nil {
			fn()
		}
	})
}

// request sends one request to the engine.
func (a *App) request(t localapi.RequestType) (*localapi.Response, error) {
	return a.requestWith(localapi.Request{Type: t})
}

// requestWith sends one request with parameters to the engine.
func (a *App) requestWith(req localapi.Request) (*localapi.Response, error) {
	return localapi.NewClient(a.sock()).Do(a.ctx, req)
}

// revealPassword fetches the temporary password for the Home page or the
// clipboard; it never reaches a log or a file.
// Notes: `then` runs after the state is updated, without a.mu: it may call
// MyGo, which waits for the main thread (regression: Copy wrote the
// clipboard under the lock and could freeze the app).
func (a *App) revealPassword(then func(pw string)) {
	a.mu.Lock()
	if !a.connected || a.status == nil {
		a.mu.Unlock()
		return
	}
	client, gen := a.engineClientLocked()
	serial := a.status.PasswordSerial
	a.mu.Unlock()
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestPasswordReveal})
		ok := false
		a.updateEngine(gen, func() {
			if !a.connected || a.status == nil || serial != a.status.PasswordSerial {
				return
			}
			if err != nil {
				a.setToast(L.EngineDown(), true)
				return
			}
			a.password, a.passwordFor = resp.Password, serial
			ok = true
		})
		if ok && then != nil {
			then(resp.Password)
		}
	}()
}
