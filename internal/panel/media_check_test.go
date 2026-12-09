package panel

import (
	"encoding/json"
	"testing"
	"time"

	polarisv1 "github.com/cuijianzhuang/polaris/api/gen/polaris/v1"
	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

func mediaCheckFixture(t *testing.T) (*Server, *apiClient) {
	t.Helper()
	s, _, admin := newAdminClient(t)
	for _, id := range []string{"media", "plain"} {
		if err := s.st.DB.Create(&store.Node{ID: id, Name: id}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.st.DB.Model(&store.Node{}).Where("id = ?", "media").Update("agent_features", store.NewJSON([]string{model.MediaCheckFeature})).Error; err != nil {
		t.Fatal(err)
	}
	return s, admin
}

// fakeMediaAgent answers media-check commands for node "media" with a
// canned two-family report.
func fakeMediaAgent(t *testing.T, s *Server) func() {
	t.Helper()
	conn := s.hub.register("media")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case m := <-conn.out:
				cmd := m.GetCommand()
				if cmd == nil || cmd.Kind != model.MediaCheckFeature {
					continue
				}
				now := time.Now().UTC()
				results := []model.MediaCheckResult{
					{Family: "v4", ExitIP: "203.0.113.7", CheckedAt: now, DurationMs: 900, Services: map[string]model.MediaServiceResult{
						"netflix": {Status: model.MediaStatusFull, Region: "US"},
						"chatgpt": {Status: model.MediaStatusBlocked, Detail: "http 403"},
					}},
					{Family: "v6", ExitIP: "2001:db8::7", CheckedAt: now, DurationMs: 800, Services: map[string]model.MediaServiceResult{
						"netflix": {Status: model.MediaStatusPartial, Region: "US"},
					}},
				}
				b, _ := json.Marshal(results)
				s.hub.resolve("media", &polarisv1.CommandResult{Id: cmd.Id, Ok: true, Output: string(b)})
			}
		}
	}()
	return func() { close(stop); s.hub.unregister(conn) }
}

func TestMediaCheckAPI(t *testing.T) {
	s, c := mediaCheckFixture(t)

	// Unsupported node: GET explains, POST conflicts.
	if st, out := c.do("GET", "/nodes/plain/media-check", nil); st != 200 || out["supported"] != false {
		t.Fatal("plain get", st, out)
	}
	if st, out := c.do("POST", "/nodes/plain/media-check", nil); st != 409 {
		t.Fatal("plain post", st, out)
	}
	// Supported but offline.
	if st, out := c.do("POST", "/nodes/media/media-check", nil); st != 409 {
		t.Fatal("offline post", st, out)
	}

	stop := fakeMediaAgent(t, s)
	defer stop()

	if st, out := c.do("POST", "/nodes/media/media-check", nil); st != 200 {
		t.Fatal("trigger", st, out)
	} else if fams, _ := out["families"].([]any); len(fams) != 2 {
		t.Fatal("families", out)
	}
	var rows []store.NodeMediaCheck
	if err := s.st.DB.Where("node_id = ?", "media").Find(&rows).Error; err != nil || len(rows) != 2 {
		t.Fatal("stored rows", len(rows), err)
	}
	// Cooldown: an immediate second trigger is refused.
	if st, out := c.do("POST", "/nodes/media/media-check", nil); st != 429 {
		t.Fatal("cooldown", st, out)
	}
	// The bulk endpoint carries the node for list badges.
	if st, out := c.do("GET", "/nodes/media-checks", nil); st != 200 {
		t.Fatal("bulk", st, out)
	} else if nodes, _ := out["nodes"].(map[string]any); nodes["media"] == nil {
		t.Fatal("bulk missing node", out)
	}
}
