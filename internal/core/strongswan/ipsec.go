package strongswan

import (
	"fmt"
	"net"
	"strings"

	"github.com/cuijianzhuang/polaris/internal/model"
)

// IKEv1 + XAUTH remote access (the standalone "IPsec" client type on
// iOS, "IPSec Xauth PSK" on Android): two authentication rounds — the
// shared group PSK, then the per-user XAUTH username/password (the
// panel's VPN credentials) — with addresses handed out by a swanctl
// mode-config pool. With a group name the connection runs aggressive
// mode and uses the group as its IKE identity (Cisco style); without
// one it runs main mode.

// IKEv1 proposal set with the sha1 / modp1024 compatibility tail the
// built-in IKEv1 clients still offer (same discipline as IKEv2).
const ikev1Proposals = "aes256-sha256-modp2048,aes256-sha1-modp1024,aes128-sha1-modp1024,3des-sha1-modp1024"

const xauthESPProposals = "aes256-sha256-modp2048,aes128-sha1-modp1024,3des-sha1-modp1024"

// renderIPSec writes one XAUTH connection plus its address pool into
// the swanctl configuration. The XAUTH user secrets are rendered with
// the shared secrets block (see Render), not here.
func (a *Adapter) renderIPSec(b *strings.Builder, in model.Inbound) error {
	if in.Protocol.VPNPSK == "" {
		return fmt.Errorf("strongswan: IPsec inbound %s has no group PSK (fail-closed)", in.Tag)
	}
	if in.Protocol.VPNPoolV4 == "" {
		return fmt.Errorf("strongswan: IPsec inbound %s needs an IPv4 pool for mode-config assignment", in.Tag)
	}
	if _, _, err := net.ParseCIDR(in.Protocol.VPNPoolV4); err != nil {
		return fmt.Errorf("strongswan: IPsec inbound %s: bad IPv4 pool %q", in.Tag, in.Protocol.VPNPoolV4)
	}
	group := in.Protocol.VPNGroup
	var c strings.Builder
	fmt.Fprintf(&c, "connections {\n  %s {\n    version = 1\n    proposals = %s\n    encap = yes\n    pools = %s\n",
		in.Tag, ikev1Proposals, in.Tag)
	if group != "" {
		c.WriteString("    aggressive = yes\n")
	}
	c.WriteString("    local {\n      auth = psk\n")
	if group != "" {
		fmt.Fprintf(&c, "      id = %s\n", quote(group))
	}
	c.WriteString("    }\n    remote {\n      auth = psk\n    }\n    remote2 {\n      auth = xauth\n    }\n")
	fmt.Fprintf(&c, "    children {\n      net {\n        local_ts = 0.0.0.0/0\n        esp_proposals = %s\n      }\n    }\n  }\n}\n", xauthESPProposals)
	b.WriteString(c.String())

	dns := in.Protocol.VPNDNS
	if len(dns) == 0 {
		dns = []string{"1.1.1.1"}
	}
	fmt.Fprintf(b, "pools {\n  %s {\n    addrs = %s\n    dns = %s\n  }\n}\n",
		in.Tag, in.Protocol.VPNPoolV4, strings.Join(dns, ","))
	fmt.Fprintf(b, "secrets {\n  ike-%s {\n", in.Tag)
	if group != "" {
		fmt.Fprintf(b, "    id = %s\n", quote(group))
	}
	fmt.Fprintf(b, "    secret = %s\n  }\n}\n", quote(in.Protocol.VPNPSK))
	return nil
}
