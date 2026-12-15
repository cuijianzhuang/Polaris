package core

import (
	"context"
	"errors"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// ErrOVPNSessionNotFound marks a kill that reached the daemon but
// matched no live session: the session is already gone. Callers must
// surface it as a failure, never as a successful disconnect.
var ErrOVPNSessionNotFound = errors.New("openvpn session not found")

// OVPNSessionSource is implemented by adapters that can report rich
// per-connection session rows and disconnect a single session on
// demand (only the openvpn adapter: one daemon per inbound, its
// management interface carries both). The agent collects sessions
// on the OnlineIPs cadence and answers the panel's kill command
// through it.
type OVPNSessionSource interface {
	// OnlineSessions returns every live session across the
	// adapter's instances, attributed to panel user / inbound ids.
	OnlineSessions(ctx context.Context) ([]model.OVPNSession, error)
	// KillOVPNSession disconnects the one session identified by
	// (inboundID, cn) — a user's common name is unique per daemon
	// instance. ErrOVPNSessionNotFound means no such live session.
	KillOVPNSession(ctx context.Context, inboundID, cn string) error
}
