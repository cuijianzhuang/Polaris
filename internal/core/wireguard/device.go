// Package wireguard adapts the kernel WireGuard data plane to the
// panel's CoreAdapter contract (design wireguard-mesh): there is no
// daemon process to supervise — the adapter owns a set of wg
// interfaces on the node, one per inbound, and converges them onto
// the spec through the DeviceOps seam (wgctrl + netlink in
// production, a fake in tests). Peer identity is the public key;
// the panel has already resolved users, devices, pinned addresses
// and announced subnets into the spec's per-device entries.
package wireguard

import (
	"context"
	"time"
)

// Peer is one WireGuard peer as the device layer sees it: an
// identity key, the optional preshared key, and the AllowedIPs the
// kernel routes to (and accepts from) this peer — the device's
// pinned /32 plus its announced subnets.
type Peer struct {
	PublicKey    string
	PresharedKey string // "" = no PSK on this peer
	AllowedIPs   []string
}

// Interface is the desired state of one inbound's wg interface.
type Interface struct {
	Name       string
	PrivateKey string // server private key (base64); never logged
	ListenPort int
	MTU        int
	Addresses  []string // interface addresses as CIDRs (server address inside the pool)
	Peers      []Peer
}

// PeerState is one peer's live state as read back from the device:
// the metering and session source. ReceiveBytes counts bytes the
// device received FROM the peer (the user's upload), TransmitBytes
// bytes sent TO the peer (the user's download) — the kernel's
// naming, kept verbatim so the direction mapping stays auditable.
type PeerState struct {
	PublicKey     string
	Endpoint      string // ip:port as seen by the kernel; "" until the first handshake
	LastHandshake time.Time
	ReceiveBytes  uint64
	TransmitBytes uint64
}

// DeviceOps abstracts every host mutation the adapter needs, so the
// reconcile logic is testable without a WireGuard-capable host.
// Implementations must be idempotent: Ensure / Sync calls converge
// the host onto the given state and tolerate being re-run.
type DeviceOps interface {
	// EnsureInterface creates the interface when missing (kernel
	// link, or the userspace fallback) and applies the
	// interface-level configuration: private key, listen port,
	// MTU, addresses, link up. Peers are NOT touched here.
	EnsureInterface(ctx context.Context, cfg Interface) error
	// SyncPeers replaces the interface's whole peer set with the
	// given one (peers absent from the list are removed).
	SyncPeers(ctx context.Context, name string, peers []Peer) error
	// SyncRoutes converges the routes pointing into the interface
	// onto exactly the given CIDR set (the announced subnets of the
	// current peer set). Only routes this adapter manages (marked
	// with its routing protocol number) are ever removed.
	SyncRoutes(ctx context.Context, name string, cidrs []string) error
	// RemoveInterface deletes the interface (and, with it, its
	// peers and routes). A missing interface is not an error.
	RemoveInterface(ctx context.Context, name string) error
	// Peers reads the interface's live peer table (cumulative
	// counters, last handshake, endpoint) for metering and
	// sessions. A missing interface is an error: the caller treats
	// it as "no data this round", never as zero counters.
	Peers(ctx context.Context, name string) ([]PeerState, error)
}
