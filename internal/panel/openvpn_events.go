package panel

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/cuijianzhuang/polaris/internal/model"
	"github.com/cuijianzhuang/polaris/internal/store"
)

// OpenVPN connection / authentication event history (admin console
// /openvpn "事件" tab): the panel-side read end of the event
// pipeline — nodes' openvpn adapters observe connect / disconnect
// on the management feed and auth_failed in the auth hook, the
// events ride the traffic queue and land in store.OVPNEvent via
// ingestTraffic. Retention is 30 days (see the cleanup job and
// store.OVPNEvent).

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// ovpnEventRetention is how long connection / auth events are kept.
// Daemon logs rotate after 7 days, but these rows are structured
// audit data — small, and the questions they answer (failed-login
// patterns, last month's usage by a departed user) reach further
// back than a week. The daily cleanup enforces it.
const ovpnEventRetention = 30 * 24 * time.Hour

// ovpnEventsQuery builds the filtered event query shared by the
// list and CSV endpoints, so an export always matches exactly what
// the admin sees on screen. Filters: q (CN / username / remote IP
// substring), user (panel user id), inbound (inbound id), kind,
// from / to (RFC 3339, on the event time).
func (s *Server) ovpnEventsQuery(c *gin.Context) (*gorm.DB, error) {
	q := s.st.DB.Model(&store.OVPNEvent{})
	if v := strings.TrimSpace(c.Query("q")); v != "" {
		like := "%" + v + "%"
		byName := s.st.DB.Model(&store.User{}).Select("id").Where("username LIKE ?", like)
		q = q.Where("cn LIKE ? OR remote_ip LIKE ? OR user_id IN (?)", like, like, byName)
	}
	if v := c.Query("user"); v != "" {
		q = q.Where("user_id = ?", v)
	}
	if v := c.Query("inbound"); v != "" {
		q = q.Where("inbound_id = ?", v)
	}
	switch kind := c.Query("kind"); kind {
	case "":
	case model.OVPNEventConnect, model.OVPNEventDisconnect, model.OVPNEventAuthFailed, model.OVPNEventLocked:
		q = q.Where("kind = ?", kind)
	default:
		return nil, fmt.Errorf("未知事件类型 %q", kind)
	}
	for key, op := range map[string]string{"from": "at >= ?", "to": "at <= ?"} {
		if v := c.Query(key); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return nil, fmt.Errorf("%s 不是有效时间（RFC 3339）: %q", key, v)
			}
			q = q.Where(op, t.UTC())
		}
	}
	return q, nil
}

// ovpnEventRows decorates stored events with the display names the
// page renders (username, inbound tag, node name). Deleted users /
// inbounds fall back to their ids — the history must stay readable
// after the things it names are gone.
func (s *Server) ovpnEventRows(events []store.OVPNEvent) []gin.H {
	userNames := map[string]string{}
	nodeNames := map[string]string{}
	inboundTags := map[string]string{}
	{
		ids := map[string]bool{}
		for _, e := range events {
			if e.UserID != "" {
				ids[e.UserID] = true
			}
		}
		if len(ids) > 0 {
			list := make([]string, 0, len(ids))
			for id := range ids {
				list = append(list, id)
			}
			var us []store.User
			s.st.DB.Select("id", "username").Where("id IN ?", list).Find(&us)
			for _, u := range us {
				userNames[u.ID] = u.Username
			}
		}
		var ins []store.Inbound
		s.st.DB.Select("id", "tag").Find(&ins)
		for _, in := range ins {
			inboundTags[in.ID] = in.Tag
		}
		var ns []store.Node
		s.st.DB.Select("id", "name").Find(&ns)
		for _, n := range ns {
			nodeNames[n.ID] = n.Name
		}
	}
	out := make([]gin.H, 0, len(events))
	for _, e := range events {
		out = append(out, gin.H{
			"id": e.ID, "at": e.At, "kind": e.Kind,
			"userId": e.UserID, "username": userNames[e.UserID], "cn": e.CN,
			"inboundId": e.InboundID, "inboundTag": inboundTags[e.InboundID],
			"nodeId": e.NodeID, "nodeName": nodeNames[e.NodeID],
			"remoteIp": e.RemoteIP, "virtualIp": e.VirtualIP,
			"bytesIn": e.BytesIn, "bytesOut": e.BytesOut,
			"lockedUntil": e.LockedUntil,
		})
	}
	return out
}

// listOVPNEventsHandler serves GET /openvpn/events with the shared
// q / limit / offset pagination envelope ({items, total}), newest
// first.
func (s *Server) listOVPNEventsHandler(c *gin.Context) {
	q, err := s.ovpnEventsQuery(c)
	if err != nil {
		badRequest(c, err)
		return
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		serverError(c, err)
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	var events []store.OVPNEvent
	if err := q.Order("at DESC, id DESC").Limit(limit).Offset(offset).Find(&events).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": s.ovpnEventRows(events), "total": total})
}

// ovpnEventsCSVHandler serves GET /openvpn/events.csv with the
// same filters as the list: the export is the on-screen view, not a
// separate report. Capped so a careless full-history export stays a
// single bounded response.
const ovpnEventsCSVMax = 10000

func (s *Server) ovpnEventsCSVHandler(c *gin.Context) {
	q, err := s.ovpnEventsQuery(c)
	if err != nil {
		badRequest(c, err)
		return
	}
	var events []store.OVPNEvent
	if err := q.Order("at DESC, id DESC").Limit(ovpnEventsCSVMax).Find(&events).Error; err != nil {
		serverError(c, err)
		return
	}
	rows := s.ovpnEventRows(events)
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=\"openvpn-events.csv\"")
	w := csv.NewWriter(c.Writer)
	_ = w.Write([]string{"time", "kind", "username", "cn", "inbound", "node", "remote_ip", "virtual_ip", "bytes_in", "bytes_out", "locked_until"})
	for _, r := range rows {
		at, _ := r["at"].(time.Time)
		lockedUntil := ""
		if lu, _ := r["lockedUntil"].(time.Time); !lu.IsZero() {
			lockedUntil = lu.UTC().Format(time.RFC3339)
		}
		_ = w.Write([]string{
			at.UTC().Format(time.RFC3339),
			r["kind"].(string),
			r["username"].(string),
			r["cn"].(string),
			r["inboundTag"].(string),
			r["nodeName"].(string),
			r["remoteIp"].(string),
			r["virtualIp"].(string),
			strconv.FormatInt(r["bytesIn"].(int64), 10),
			strconv.FormatInt(r["bytesOut"].(int64), 10),
			lockedUntil,
		})
	}
	w.Flush()
}
