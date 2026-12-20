package localapi

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/YuanZhe-99/MyGo-Helper/storemove"
)

// ErrOtherIdentity reports a destination with history that needs explicit replacement consent.
var ErrOtherIdentity = errors.New("the other engine holds another identity with its own settings")

// MoveOptions names the destination run mode and records consent to replace a different identity.
type MoveOptions struct {
	To      string
	Replace bool
}

// movePeer pins one socket's run mode and records the full key fingerprint from its last status.
type movePeer struct {
	client      *Client
	mode        string
	fingerprint string
	allowParked bool
}

// status checks the reported run mode and storage. Only an initial destination may be parked.
func (p *movePeer) status(ctx context.Context) (storemove.Status, error) {
	r, err := p.client.Do(ctx, Request{Type: RequestStatus})
	if err != nil {
		return storemove.Status{}, err
	}
	s := r.Status
	if s == nil || s.RunMode != p.mode {
		return storemove.Status{}, errors.New("unexpected engine run mode")
	}
	if s.Moved != "" && (!p.allowParked || s.DeviceID != "" || s.Moved == s.RunMode || (s.Moved != "user" && s.Moved != "helper")) {
		return storemove.Status{}, storemove.ErrIdentity
	}
	if !p.allowParked && s.Fingerprint == "" {
		return storemove.Status{}, storemove.ErrIdentity
	}
	switch s.Persistence {
	case "os-store", "memory-only", "unreadable", "denied":
	default:
		return storemove.Status{}, errors.New("unknown engine storage status")
	}
	p.fingerprint, p.allowParked = s.Fingerprint, false
	return storemove.Status{Version: s.Version, Build: s.Build, DeviceID: s.DeviceID, Persistence: s.Persistence}, nil
}

// MoveStore transfers a sealed document between the user engine and helper of the same build.
// Side effects: imports once, then verifies the source again before requesting its shutdown.
func MoveStore(ctx context.Context, from, to *Client, o MoveOptions) (string, error) {
	var sourceMode string
	switch o.To {
	case "helper":
		sourceMode = "user"
	case "user":
		sourceMode = "helper"
	default:
		return "", errors.New("invalid move destination")
	}
	a, _ := os.Stat(from.SocketPath)
	b, _ := os.Stat(to.SocketPath)
	if SameSocketPath(from.SocketPath, to.SocketPath) || a != nil && b != nil && os.SameFile(a, b) {
		return "", errors.New("the two sockets name the same engine")
	}
	src := movePeer{client: from, mode: sourceMode}
	dst := movePeer{client: to, mode: o.To, allowParked: true}
	source := storemove.Endpoint{Status: src.status,
		Export: func(ctx context.Context, pass string) (string, error) {
			r, err := from.Do(ctx, Request{Type: RequestStoreExport, Backup: &IdentityBackup{Passphrase: pass}})
			if err != nil {
				return "", err
			}
			return r.Document, nil
		},
		Park: func(ctx context.Context, before storemove.Status) error {
			// The nine-digit Device ID alone cannot identify the full public key.
			expected := src.fingerprint
			if dst.fingerprint != expected {
				return storemove.ErrIdentity
			}
			current, err := src.status(ctx)
			if err != nil {
				return err
			}
			if current != before || src.fingerprint != expected {
				return storemove.ErrIdentity
			}
			_, err = from.Do(ctx, Request{Type: RequestStoreClear, MovedTo: o.To, DeviceID: before.DeviceID, Fingerprint: expected})
			return err
		},
	}
	destination := storemove.Endpoint{Status: dst.status,
		Import: func(ctx context.Context, doc, pass string, replace bool) error {
			_, err := to.Do(ctx, Request{Type: RequestStoreImport, Backup: &IdentityBackup{Document: doc, Passphrase: pass}, Replace: replace})
			var re *RequestError
			if errors.As(err, &re) && strings.Contains(re.Message, "another identity") {
				return ErrOtherIdentity
			}
			return err
		},
	}
	return storemove.Move(ctx, source, destination, o.Replace)
}
