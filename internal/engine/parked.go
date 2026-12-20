package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// movedMarker is the file a moved-out store leaves in its state folder
// (the core's backup::MOVED_MARKER).
const movedMarker = "moved.json"

// movedTo reads where this state folder's store went in a run-mode switch.
// Returns: an empty destination only if the file is absent. A damaged marker blocks startup.
func movedTo(stateDir string) (string, error) {
	var m struct {
		To string `json:"to"`
	}
	data, err := fsutil.ReadRegularFileLimited(filepath.Join(stateDir, movedMarker), 4096)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if json.Unmarshal(data, &m) != nil || (m.To != "helper" && m.To != "user") {
		return "", errors.New("invalid moved.json: check the other engine before recovery")
	}
	return m.To, nil
}

// parked is the engine of a state folder whose store moved to the other
// run mode: it starts no core, so no identity of its own appears, and
// serves only what lets the GUI see that and bring a store back, until a
// store is imported or the person starts over; from then on it is the
// ordinary engine.
type parked struct {
	moved, runMode, stateDir, version string
	started                           time.Time
	stop                              context.CancelFunc
	// start starts the core and makes the ordinary handler.
	start    func() (*handler, error)
	activate func(*handler)
	remove   func() error
	update   func(string) error

	mu    sync.Mutex
	inner *handler
	woke  chan struct{}
}

// awake serializes recovery and publishes the ordinary handler only after a successful import.
// Side effects: an explicit fresh start removes the marker. Failed imports stop the temporary core.
func (p *parked) awake(ctx context.Context, req localapi.Request) localapi.Response {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inner != nil || p.start == nil {
		return localapi.Fail(localapi.CodeInvalid, "the engine is no longer parked")
	}
	h, err := p.start()
	if err != nil {
		return localapi.Fail(localapi.CodeInternal, "%v", err)
	}
	p.start = nil
	if req.Type == localapi.RequestStoreForgetMove {
		if err := os.Remove(filepath.Join(p.stateDir, movedMarker)); err != nil {
			p.stop()
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
	} else {
		if resp := h.Handle(ctx, req); !resp.OK {
			p.stop()
			return resp
		}
	}
	p.activate(h)
	p.inner = h
	if p.woke != nil {
		close(p.woke)
	}
	return localapi.Response{OK: true}
}

// current is the ordinary handler once the core runs, else nil.
func (p *parked) current() *handler {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner
}

// status is what a parked engine reports: no identity, and where its store
// went.
func (p *parked) status() *localapi.Status {
	return &localapi.Status{Version: p.version, Build: version.Build(), StateDir: p.stateDir, RunMode: p.runMode,
		Moved: p.moved, Persistence: "os-store", Started: p.started}
}

// Handle serves a parked engine's requests, or the ordinary handler's
// once the core runs.
// Notes: only the owner brings a store back or stops it (refuseTier).
func (p *parked) Handle(ctx context.Context, req localapi.Request) localapi.Response {
	if resp, refused := refuseTier(ctx, req); refused {
		return resp
	}
	if h := p.current(); h != nil {
		return h.Handle(ctx, req)
	}
	switch req.Type {
	case localapi.RequestStatus:
		return localapi.Response{OK: true, Status: p.status()}
	case localapi.RequestShutdown:
		p.stop()
		return localapi.Response{OK: true}
	case localapi.RequestStoreImport, localapi.RequestStoreForgetMove:
		return p.awake(ctx, req)
	case localapi.RequestHelperRemove, localapi.RequestHelperUpdate:
		// After a handoff the helper can restart parked before the GUI requests removal.
		return (&handler{remove: p.remove, update: p.update}).Handle(ctx, req)
	case localapi.RequestCaptureShow, localapi.RequestInputKyokai, localapi.RequestKyokaiShown, localapi.RequestSoundSource, localapi.RequestLogs:
		// What a GUI sends as it attaches: kept by the GUI and sent again
		// once the core runs.
		return localapi.Response{OK: true}
	}
	return localapi.Fail(localapi.CodeInvalid, "this device's identity is with the %s engine", p.moved)
}

// Stream sends the parked status until the core runs, then serves the
// ordinary session.
func (p *parked) Stream(ctx context.Context, req localapi.Request, send func(localapi.Response) error) {
	p.mu.Lock()
	if p.woke == nil {
		p.woke = make(chan struct{})
	}
	woke := p.woke
	p.mu.Unlock()
	if p.current() == nil {
		if send(localapi.Response{OK: true, Status: p.status()}) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-woke:
		}
	}
	p.current().Stream(ctx, req, send)
}

// Media serves media once the core runs; a parked engine has none.
func (p *parked) Media(ctx context.Context, req localapi.Request, open func() io.ReadWriter) localapi.Response {
	if h := p.current(); h != nil {
		return h.Media(ctx, req, open)
	}
	return localapi.Fail(localapi.CodeInvalid, "this device's identity is with the %s engine", p.moved)
}
