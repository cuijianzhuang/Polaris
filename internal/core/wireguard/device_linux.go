package wireguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"sort"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// routeProtoWG marks the routes this adapter manages (announced
// subnets into its own interfaces). SyncRoutes only ever deletes
// routes carrying this protocol number on its own links, so
// admin-owned routes are never touched. 202 is an unassigned
// rtnetlink protocol value in the "static/admin" range.
const routeProtoWG = 202

// netlinkOps is the production DeviceOps: kernel WireGuard through
// netlink (link, addresses, routes) and wgctrl (device / peer
// configuration), with wireguard-go as the fallback data plane when
// the kernel module is unavailable (design wireguard-mesh §2/§8).
type netlinkOps struct {
	// binPath is the wireguard-go binary resolved by the installer,
	// "" when the node has none (kernel-only operation).
	binPath string
}

func newNetlinkOps(binPath string) *netlinkOps { return &netlinkOps{binPath: binPath} }

func (o *netlinkOps) client() (*wgctrl.Client, error) {
	return wgctrl.New()
}

// ensureDevice makes sure a WireGuard device named name exists:
// kernel link first, wireguard-go (which registers with the same
// control protocol) when the kernel cannot create one.
func (o *netlinkOps) ensureDevice(name string) error {
	if _, err := netlink.LinkByName(name); err == nil {
		return nil
	}
	link := &netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: name}}
	if err := netlink.LinkAdd(link); err == nil {
		return nil
	} else if o.binPath == "" {
		return fmt.Errorf("wireguard: create interface %s: %w (kernel module unavailable and no wireguard-go binary)", name, err)
	}
	// Userspace fallback: wireguard-go daemonises itself and
	// creates the tun-backed device under the same name; wgctrl
	// then configures it through its control socket.
	cmd := exec.Command(o.binPath, name)
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("wireguard: start wireguard-go for %s: %w", name, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := netlink.LinkByName(name); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wireguard: wireguard-go did not create interface %s", name)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (o *netlinkOps) EnsureInterface(ctx context.Context, cfg Interface) error {
	if err := o.ensureDevice(cfg.Name); err != nil {
		return err
	}
	link, err := netlink.LinkByName(cfg.Name)
	if err != nil {
		return fmt.Errorf("wireguard: interface %s: %w", cfg.Name, err)
	}
	if cfg.MTU > 0 {
		if err := netlink.LinkSetMTU(link, cfg.MTU); err != nil {
			return fmt.Errorf("wireguard: set MTU on %s: %w", cfg.Name, err)
		}
	}
	for _, cidr := range cfg.Addresses {
		addr, err := netlink.ParseAddr(cidr)
		if err != nil {
			return fmt.Errorf("wireguard: bad interface address %q: %w", cidr, err)
		}
		if err := netlink.AddrAdd(link, addr); err != nil && !errors.Is(err, syscall.EEXIST) {
			return fmt.Errorf("wireguard: add address %s to %s: %w", cidr, cfg.Name, err)
		}
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("wireguard: bring %s up: %w", cfg.Name, err)
	}
	priv, err := wgtypes.ParseKey(cfg.PrivateKey)
	if err != nil {
		return fmt.Errorf("wireguard: server private key for %s: %w", cfg.Name, err)
	}
	port := cfg.ListenPort
	c, err := o.client()
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.ConfigureDevice(cfg.Name, wgtypes.Config{PrivateKey: &priv, ListenPort: &port}); err != nil {
		return fmt.Errorf("wireguard: configure %s: %w", cfg.Name, err)
	}
	return nil
}

func (o *netlinkOps) SyncPeers(ctx context.Context, name string, peers []Peer) error {
	pcs := make([]wgtypes.PeerConfig, 0, len(peers))
	for _, p := range peers {
		pub, err := wgtypes.ParseKey(p.PublicKey)
		if err != nil {
			return fmt.Errorf("wireguard: peer public key on %s: %w", name, err)
		}
		pc := wgtypes.PeerConfig{PublicKey: pub, ReplaceAllowedIPs: true}
		if p.PresharedKey != "" {
			psk, err := wgtypes.ParseKey(p.PresharedKey)
			if err != nil {
				return fmt.Errorf("wireguard: peer preshared key on %s: %w", name, err)
			}
			pc.PresharedKey = &psk
		}
		for _, cidr := range p.AllowedIPs {
			_, ipnet, err := net.ParseCIDR(cidr)
			if err != nil {
				return fmt.Errorf("wireguard: peer allowed IP %q on %s: %w", cidr, name, err)
			}
			pc.AllowedIPs = append(pc.AllowedIPs, *ipnet)
		}
		pcs = append(pcs, pc)
	}
	c, err := o.client()
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.ConfigureDevice(name, wgtypes.Config{ReplacePeers: true, Peers: pcs}); err != nil {
		return fmt.Errorf("wireguard: sync peers on %s: %w", name, err)
	}
	return nil
}

// Peers reads the interface's live peer table through wgctrl: the
// kernel (or wireguard-go) reports cumulative byte counters, the
// last handshake time and the current endpoint per peer — the raw
// material for metering and session rows.
func (o *netlinkOps) Peers(ctx context.Context, name string) ([]PeerState, error) {
	c, err := o.client()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	dev, err := c.Device(name)
	if err != nil {
		return nil, fmt.Errorf("wireguard: read peers on %s: %w", name, err)
	}
	out := make([]PeerState, 0, len(dev.Peers))
	for _, p := range dev.Peers {
		st := PeerState{
			PublicKey:     p.PublicKey.String(),
			LastHandshake: p.LastHandshakeTime,
		}
		if p.Endpoint != nil {
			st.Endpoint = p.Endpoint.String()
		}
		if p.ReceiveBytes > 0 {
			st.ReceiveBytes = uint64(p.ReceiveBytes)
		}
		if p.TransmitBytes > 0 {
			st.TransmitBytes = uint64(p.TransmitBytes)
		}
		out = append(out, st)
	}
	return out, nil
}

func (o *netlinkOps) SyncRoutes(ctx context.Context, name string, cidrs []string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return fmt.Errorf("wireguard: interface %s: %w", name, err)
	}
	desired := map[string]*net.IPNet{}
	for _, cidr := range cidrs {
		_, ipnet, err := net.ParseCIDR(cidr)
		if err != nil {
			return fmt.Errorf("wireguard: bad route %q: %w", cidr, err)
		}
		desired[ipnet.String()] = ipnet
	}
	routes, err := netlink.RouteList(link, netlink.FAMILY_V4)
	if err != nil {
		return fmt.Errorf("wireguard: list routes on %s: %w", name, err)
	}
	have := map[string]netlink.Route{}
	for _, r := range routes {
		if int(r.Protocol) == routeProtoWG && r.Dst != nil {
			have[r.Dst.String()] = r
		}
	}
	for dst, ipnet := range desired {
		if _, ok := have[dst]; ok {
			continue
		}
		rt := &netlink.Route{LinkIndex: link.Attrs().Index, Dst: ipnet, Protocol: netlink.RouteProtocol(routeProtoWG)}
		if err := netlink.RouteAdd(rt); err != nil && !errors.Is(err, syscall.EEXIST) {
			return fmt.Errorf("wireguard: add route %s dev %s: %w", dst, name, err)
		}
	}
	var stale []string
	for dst := range have {
		if _, ok := desired[dst]; !ok {
			stale = append(stale, dst)
		}
	}
	sort.Strings(stale)
	for _, dst := range stale {
		r := have[dst]
		if err := netlink.RouteDel(&r); err != nil {
			return fmt.Errorf("wireguard: delete stale route %s dev %s: %w", dst, name, err)
		}
	}
	return nil
}

func (o *netlinkOps) RemoveInterface(ctx context.Context, name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return nil // already gone
	}
	if err := netlink.LinkDel(link); err != nil {
		return fmt.Errorf("wireguard: delete interface %s: %w", name, err)
	}
	return nil
}
