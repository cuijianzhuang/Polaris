//go:build !linux

package wireguard

import (
	"context"
	"fmt"
)

// netlinkOps is Linux-only (netlink + the kernel WireGuard module);
// other platforms get a stub that refuses every mutation, so the
// adapter can still be constructed for capability queries but can
// never pretend to serve an inbound. The capability probe on the
// agent gates the feature off long before this is reached.
type netlinkOps struct {
	binPath string
}

func newNetlinkOps(binPath string) *netlinkOps { return &netlinkOps{binPath: binPath} }

func (o *netlinkOps) EnsureInterface(ctx context.Context, cfg Interface) error {
	return fmt.Errorf("wireguard: device operations are only supported on Linux")
}

func (o *netlinkOps) SyncPeers(ctx context.Context, name string, peers []Peer) error {
	return fmt.Errorf("wireguard: device operations are only supported on Linux")
}

func (o *netlinkOps) SyncRoutes(ctx context.Context, name string, cidrs []string) error {
	return fmt.Errorf("wireguard: device operations are only supported on Linux")
}

func (o *netlinkOps) RemoveInterface(ctx context.Context, name string) error {
	return fmt.Errorf("wireguard: device operations are only supported on Linux")
}

func (o *netlinkOps) Peers(ctx context.Context, name string) ([]PeerState, error) {
	return nil, fmt.Errorf("wireguard: device operations are only supported on Linux")
}
