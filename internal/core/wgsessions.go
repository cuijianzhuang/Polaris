package core

import (
	"context"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// WGSessionSource is implemented by adapters that can report
// per-peer WireGuard session rows (only the wireguard adapter: the
// kernel peer table carries each peer's last handshake, endpoint
// and byte counters). The agent collects sessions on the OnlineIPs
// cadence, like OVPNSessionSource but without a kill verb — a
// WireGuard peer is disconnected by removing it from the spec, not
// by a management command.
type WGSessionSource interface {
	// OnlineWGSessions returns every peer with a recent handshake
	// across the adapter's interfaces, attributed to panel user /
	// inbound ids.
	OnlineWGSessions(ctx context.Context) ([]model.WGSession, error)
}
