package panel

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN device dimension batch 3 (design openvpn-devices §6, §11):
// live sessions are attributed to devices — rich rows by CN lookup
// in the live certificate table, IP-only rows (old agents) only by
// an exact pinned-static-IP match — and the per-CN kill stays
// scoped to exactly the one device named in the request.

func TestAttributeOVPNSessionDevice(t *testing.T) {
	defCert := &store.UserOVPNCert{DeviceID: "", DeviceName: ""}
	phoneCert := &store.UserOVPNCert{DeviceID: "abcd1234", DeviceName: "我的 iPhone"}
	cnMap := map[string]ovpnCNRef{
		"alice-vpn":          {UserID: "alice", Cert: defCert},
		"alice-vpn~abcd1234": {UserID: "alice", Cert: phoneCert},
		"bob-vpn":            {UserID: "bob", Cert: defCert},
	}
	staticByIP := map[ovpnStaticIPKey]string{
		{UserID: "alice", InboundID: "o1", IP: "10.11.0.2"}: "",
		{UserID: "alice", InboundID: "o1", IP: "10.11.0.3"}: "abcd1234",
	}

	// Rich rows resolve by CN, default and named alike.
	if dev, ok := attributeOVPNSessionDevice("alice-vpn", "alice", "o1", "10.11.0.9", cnMap, staticByIP); !ok || dev.DeviceID != "" {
		t.Fatalf("default rich: %+v ok=%v", dev, ok)
	}
	if dev, ok := attributeOVPNSessionDevice("alice-vpn~abcd1234", "alice", "o1", "10.11.0.9", cnMap, staticByIP); !ok ||
		dev.DeviceID != "abcd1234" || dev.DeviceName != "我的 iPhone" {
		t.Fatalf("named rich: %+v ok=%v", dev, ok)
	}
	// Unknown CN (a revoked device's lingering session): no
	// attribution, and no static-IP fallback even on a pinned IP.
	if _, ok := attributeOVPNSessionDevice("alice-vpn~deadbeef", "alice", "o1", "10.11.0.3", cnMap, staticByIP); ok {
		t.Fatal("unknown CN must not attribute")
	}
	// A CN belonging to another user must not attribute to this row.
	if _, ok := attributeOVPNSessionDevice("bob-vpn", "alice", "o1", "10.11.0.9", cnMap, staticByIP); ok {
		t.Fatal("another user's CN must not attribute")
	}
	// IP-only rows: exact pinned-IP match attributes (name resolved
	// from the live cert), any other IP does not.
	if dev, ok := attributeOVPNSessionDevice("", "alice", "o1", "10.11.0.3", cnMap, staticByIP); !ok ||
		dev.DeviceID != "abcd1234" || dev.DeviceName != "我的 iPhone" {
		t.Fatalf("static named: %+v ok=%v", dev, ok)
	}
	if dev, ok := attributeOVPNSessionDevice("", "alice", "o1", "10.11.0.2", cnMap, staticByIP); !ok || dev.DeviceID != "" {
		t.Fatalf("static default: %+v ok=%v", dev, ok)
	}
	if _, ok := attributeOVPNSessionDevice("", "alice", "o1", "10.11.0.99", cnMap, staticByIP); ok {
		t.Fatal("unpinned IP must not attribute")
	}
	if _, ok := attributeOVPNSessionDevice("", "alice", "o2", "10.11.0.3", cnMap, staticByIP); ok {
		t.Fatal("pinned IP on a different inbound must not attribute")
	}
	// Nil tables must not panic.
	if _, ok := attributeOVPNSessionDevice("alice-vpn", "alice", "o1", "10.11.0.2", nil, nil); ok {
		t.Fatal("nil cnMap must not attribute")
	}
	if _, ok := attributeOVPNSessionDevice("", "alice", "o1", "10.11.0.2", nil, nil); ok {
		t.Fatal("nil static map must not attribute")
	}
}

type ovpnSessRow struct {
	UserID     string  `json:"userId"`
	VirtualIP  string  `json:"virtualIp"`
	CN         *string `json:"cn"`
	DeviceID   *string `json:"deviceId"`
	DeviceName *string `json:"deviceName"`
	BytesIn    *uint64 `json:"bytesIn"`
	BytesOut   *uint64 `json:"bytesOut"`
}

func getOVPNSessRows(t *testing.T, c *apiClient) []ovpnSessRow {
	t.Helper()
	req, _ := http.NewRequest("GET", c.base+"/openvpn/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("sessions status %d", resp.StatusCode)
	}
	var rows []ovpnSessRow
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatalf("sessions decode: %v", err)
	}
	return rows
}

func sessRowByIP(rows []ovpnSessRow, ip string) *ovpnSessRow {
	for i := range rows {
		if rows[i].VirtualIP == ip {
			return &rows[i]
		}
	}
	return nil
}

// Two devices of the same user online at once: two rows, each with
// its own device and its own (row-level) byte counters.
func TestOVPNSessionsTwoDevicesAttributed(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	if _, err := s.issueOVPNCert(alice); err != nil {
		t.Fatal(err)
	}
	dev, err := s.issueOVPNDeviceCert(alice, "我的 iPhone")
	if err != nil {
		t.Fatal(err)
	}
	devCN := "alice-vpn~" + dev.DeviceID

	now := time.Now()
	s.setOVPNSessions(aliceID, "n1", []ovpnRichSession{
		{InboundID: "o1", CN: "alice-vpn", VirtualIP: "10.11.0.5", BytesIn: 100, BytesOut: 200, LastSeen: now},
		{InboundID: "o1", CN: devCN, VirtualIP: "10.11.0.6", BytesIn: 300, BytesOut: 400, LastSeen: now},
		// A revoked/unknown device's lingering session: CN with no
		// live certificate. Must surface unattributed, not crash.
		{InboundID: "o1", CN: "alice-vpn~deadbeef", VirtualIP: "10.11.0.7", BytesIn: 1, BytesOut: 2, LastSeen: now},
	}, now)
	s.shared.setNodeIPs(aliceID, "n1", []string{"10.11.0.5", "10.11.0.6", "10.11.0.7"}, now)

	rows := getOVPNSessRows(t, c)
	if len(rows) != 3 {
		t.Fatalf("sessions = %+v, want 3", rows)
	}
	def := sessRowByIP(rows, "10.11.0.5")
	if def == nil || def.DeviceID == nil || *def.DeviceID != "" {
		t.Fatalf("default row device = %+v, want present deviceId \"\"", def)
	}
	phone := sessRowByIP(rows, "10.11.0.6")
	if phone == nil || phone.DeviceID == nil || *phone.DeviceID != dev.DeviceID ||
		phone.DeviceName == nil || *phone.DeviceName != "我的 iPhone" {
		t.Fatalf("phone row device = %+v, want %s/我的 iPhone", phone, dev.DeviceID)
	}
	// Row-level counters: each device row carries its own bytes,
	// not the user's aggregate (100+300 / 200+400).
	if phone.BytesIn == nil || *phone.BytesIn != 300 || phone.BytesOut == nil || *phone.BytesOut != 400 {
		t.Fatalf("phone bytes = %v/%v, want its own 300/400", phone.BytesIn, phone.BytesOut)
	}
	if def.BytesIn == nil || *def.BytesIn != 100 || def.BytesOut == nil || *def.BytesOut != 200 {
		t.Fatalf("default bytes = %v/%v, want its own 100/200", def.BytesIn, def.BytesOut)
	}
	ghost := sessRowByIP(rows, "10.11.0.7")
	if ghost == nil || ghost.DeviceID != nil || ghost.DeviceName != nil {
		t.Fatalf("unknown-CN row must carry no device fields: %+v", ghost)
	}
}

// IP-only rows (old agent): attribution only via the pinned static
// IP; a pool IP nobody pinned stays unattributed.
func TestOVPNSessionsIPOnlyStaticAttribution(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	if _, err := s.issueOVPNCert(alice); err != nil {
		t.Fatal(err)
	}
	dev, err := s.issueOVPNDeviceCert(alice, "家里路由器")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.OVPNStaticIP{
		{UserID: aliceID, DeviceID: "", InboundID: "o1", IP: "10.11.0.2"},
		{UserID: aliceID, DeviceID: dev.DeviceID, InboundID: "o1", IP: "10.11.0.3"},
	} {
		if err := s.st.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	s.shared.setNodeIPs(aliceID, "n1", []string{"10.11.0.2", "10.11.0.3", "10.11.0.4"}, time.Now())

	rows := getOVPNSessRows(t, c)
	if len(rows) != 3 {
		t.Fatalf("sessions = %+v, want 3", rows)
	}
	if r := sessRowByIP(rows, "10.11.0.2"); r == nil || r.DeviceID == nil || *r.DeviceID != "" {
		t.Fatalf("pinned default row = %+v, want present deviceId \"\"", r)
	}
	if r := sessRowByIP(rows, "10.11.0.3"); r == nil || r.DeviceID == nil || *r.DeviceID != dev.DeviceID ||
		r.DeviceName == nil || *r.DeviceName != "家里路由器" {
		t.Fatalf("pinned named row = %+v, want %s/家里路由器", r, dev.DeviceID)
	}
	if r := sessRowByIP(rows, "10.11.0.4"); r == nil || r.DeviceID != nil || r.DeviceName != nil {
		t.Fatalf("unpinned row must carry no device fields: %+v", r)
	}
}

// Killing by a device CN dispatches exactly that CN — the other
// device of the same user is never named in the command.
func TestOVPNKillSessionByDeviceCNOnlyThatDevice(t *testing.T) {
	s, c, aliceID := ovpnFixture(t, []string{model.VPNOpenVPNFeature})
	alice := ovpnUser(t, s, aliceID)
	dev, err := s.issueOVPNDeviceCert(alice, "我的 iPhone")
	if err != nil {
		t.Fatal(err)
	}
	devCN := "alice-vpn~" + dev.DeviceID

	conn := s.hub.register("n1")
	got := make(chan map[string]string, 4)
	stop := make(chan struct{})
	defer func() { close(stop); s.hub.unregister(conn) }()
	go func() {
		for {
			select {
			case <-stop:
				return
			case m := <-conn.out:
				cmd := m.GetCommand()
				if cmd == nil || cmd.Kind != "ovpn_kill_session" {
					continue
				}
				got <- cmd.Args
				s.hub.resolve("n1", &polarisv1.CommandResult{Id: cmd.Id, Ok: true})
			}
		}
	}()

	code, out := c.do("POST", "/openvpn/sessions/kill", map[string]any{
		"nodeId": "n1", "inboundId": "o1", "cn": devCN,
	})
	if code != 200 || out["ok"] != true {
		t.Fatalf("kill device: %d %v", code, out)
	}
	select {
	case args := <-got:
		if args["cn"] != devCN || args["inbound_id"] != "o1" {
			t.Fatalf("dispatched args = %v, want exactly cn=%s", args, devCN)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("kill command never dispatched")
	}
}
