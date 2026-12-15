package agent

import (
	"context"
	"testing"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/core"
	"github.com/cuijianzhuang/polaris/internal/model"
)

// ovpnSessCore is a fakeCore that also speaks the rich-session
// interface, recording kills for the command-dispatch test.
type ovpnSessCore struct {
	*fakeCore
	killed [][2]string
}

func (f *ovpnSessCore) OnlineSessions(context.Context) ([]model.OVPNSession, error) {
	return []model.OVPNSession{{UserID: "u1", InboundID: "i1", CN: "alice", VirtualIP: "10.11.0.2"}}, nil
}

func (f *ovpnSessCore) KillOVPNSession(_ context.Context, inboundID, cn string) error {
	f.killed = append(f.killed, [2]string{inboundID, cn})
	return nil
}

var _ core.OVPNSessionSource = (*ovpnSessCore)(nil)

// The panel's ovpn_kill_session command must reach the openvpn
// adapter with the (inbound, CN) pair untouched.
func TestOVPNKillSessionCommandDispatch(t *testing.T) {
	fc := &ovpnSessCore{fakeCore: newFake(model.CoreOpenVPN, &callLog{}, false)}
	a := newFakeAgent(t, fc.fakeCore)
	a.cores[model.CoreOpenVPN].adapter = fc
	a.handleCommand(context.Background(), &polarisv1.Command{
		Id: "c1", Kind: "ovpn_kill_session",
		Args: map[string]string{"inbound_id": "i1", "cn": "alice"},
	})
	if len(fc.killed) != 1 || fc.killed[0] != [2]string{"i1", "alice"} {
		t.Fatalf("killed = %v, want exactly [(i1, alice)]", fc.killed)
	}
}
