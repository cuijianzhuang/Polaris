package store

import "time"

// NodeTrafficDaily is a node's NIC traffic per day (panel local time).
type NodeTrafficDaily struct {
	NodeID            string `gorm:"primaryKey;size:32" json:"nodeId"`
	Day               string `gorm:"primaryKey;size:10;index" json:"day"`
	Rx                int64  `json:"rx"`
	Tx                int64  `json:"tx"`
	AccountingVersion int    `json:"accountingVersion"` // 0 = legacy/unverified collection; 1 = identified samples
}

// TrafficHourly keeps hourly traffic per user and node (90 days).
// InboundID attributes the row to one inbound on the node when the
// metering core is per-inbound (OpenVPN); "" is unattributed — every
// row written before the inbound dimension existed, and every other
// core's rows. It joined the primary key in schema migration 4, which
// rebuilt the key on existing databases (AutoMigrate never changes a
// primary key on its own).
type TrafficHourly struct {
	UserID    string    `gorm:"primaryKey;size:32"`
	NodeID    string    `gorm:"primaryKey;size:32"`
	Hour      time.Time `gorm:"primaryKey;index:idx_traffic_hourlies_hour"`
	InboundID string    `gorm:"primaryKey;size:32;not null;default:''"`
	Up        int64
	Down      int64
	// Older rows have no raw/account evidence. RecordedUp/Down track only
	// the portion captured after this schema, including mixed upgrade hours.
	RawRecorded  bool    `gorm:"not null;default:false"`
	RawUp        int64   `gorm:"not null;default:0"`
	RawDown      int64   `gorm:"not null;default:0"`
	RecordedUp   int64   `gorm:"not null;default:0"`
	RecordedDown int64   `gorm:"not null;default:0"`
	AccountUp    int64   `gorm:"not null;default:0"`
	AccountDown  int64   `gorm:"not null;default:0"`
	RateMin      float64 `gorm:"not null;default:0"`
	RateMax      float64 `gorm:"not null;default:0"`
}

// TrafficDaily is a user's traffic on a node per day (panel local time). It
// outlives the hourly rows, which expire after 90 days.
type TrafficDaily struct {
	UserID string `gorm:"primaryKey;size:32"`
	NodeID string `gorm:"primaryKey;size:32"`
	Day    string `gorm:"primaryKey;size:10;index"` // YYYY-MM-DD
	// InboundID: see TrafficHourly — "" is unattributed (pre-dimension
	// history and non-per-inbound cores).
	InboundID string `gorm:"primaryKey;size:32;not null;default:''"`
	Up        int64
	Down      int64
}

// TrafficInbox holds traffic the panel has acknowledged to an agent but
// not yet settled into users and statistics. It is written in the same
// transaction as the batch markers below, so an acknowledged batch is never
// lost or counted twice. UserID may also be a tag counter ("inbound>>>tag").
type TrafficInbox struct {
	NodeID string `gorm:"primaryKey;size:32"`
	UserID string `gorm:"primaryKey;size:200"`
	// InboundID carries a delta's inbound attribution (see
	// TrafficHourly) through settlement; "" is unattributed.
	InboundID string `gorm:"primaryKey;size:32;not null;default:''"`
	Up        int64  `gorm:"not null;default:0"`
	Down      int64  `gorm:"not null;default:0"`
}

// TrafficCursor is the highest batch sequence number accepted from an
// agent's traffic queue (Epoch names the queue).
type TrafficCursor struct {
	NodeID    string `gorm:"primaryKey;size:32"`
	Epoch     string `gorm:"primaryKey;size:64"`
	LastSeq   int64  `gorm:"not null;default:0"`
	UpdatedAt time.Time
}

// TrafficBatchSeen remembers batch IDs from agents that send no sequence
// numbers, for 30 days.
type TrafficBatchSeen struct {
	NodeID    string    `gorm:"primaryKey;size:32"`
	BatchID   string    `gorm:"primaryKey;size:64"`
	CreatedAt time.Time `gorm:"index"`
}

// TagTrafficDaily is an inbound's or outbound's traffic per day (raw bytes).
type TagTrafficDaily struct {
	NodeID string `gorm:"primaryKey;size:32"`
	Kind   string `gorm:"primaryKey;size:16"`
	Tag    string `gorm:"primaryKey;size:128"`
	Day    string `gorm:"primaryKey;size:10;index"`
	Up     int64
	Down   int64
}

// NodeMetric is a node's resource usage averaged over a 5-minute slot.
type NodeMetric struct {
	NodeID string    `gorm:"primaryKey;size:32" json:"-"`
	At     time.Time `gorm:"primaryKey" json:"t"`
	CPU    float64   `json:"cpu"`
	Mem    float64   `json:"mem"`
	Disk   float64   `json:"disk"`
	RxBps  uint64    `json:"rx"`
	TxBps  uint64    `json:"tx"`
	Load1  float64   `json:"load"`
	Load5  float64   `json:"load5"`
	Load15 float64   `json:"load15"`
	Swap   float64   `json:"swap"`
	N      int       `json:"-"` // samples averaged so far
}

// NodeResourceAlert is the persisted breach state of one (node, metric)
// resource threshold rule. Keeping it in the database means a leader
// change neither replays an alert that already went out nor loses the
// recovery notice for a breach the old leader reported.
type NodeResourceAlert struct {
	NodeID    string    `gorm:"primaryKey;size:32"`
	Metric    string    `gorm:"primaryKey;size:16"` // cpu / mem / disk
	Active    bool      // a breach alert is outstanding
	Since     time.Time // first slot of the current breach
	LastValue float64   // latest slot value seen for the metric
	UpdatedAt time.Time
}

// NodeExternalMetric is the latest value of a custom metric an outside
// service (a monitoring plugin) reports for a node, such as a latency seen
// from somewhere. It is shown as reported, labelled with its source, and
// never feeds node status, heartbeats or billing.
type NodeExternalMetric struct {
	NodeID      string    `gorm:"primaryKey;size:32" json:"nodeId"`
	Source      string    `gorm:"primaryKey;size:64" json:"source"` // plugin id, or "token:<id>" / "admin"
	SourceLabel string    `gorm:"size:64" json:"sourceLabel,omitempty"`
	Name        string    `gorm:"primaryKey;size:40" json:"name"`
	Label       string    `gorm:"size:40" json:"label,omitempty"`
	Unit        string    `gorm:"size:8" json:"unit"`
	Value       float64   `json:"value"`
	At          time.Time `gorm:"index" json:"at"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// UserNodeQuota is a user's traffic on one node beyond the account quota:
// a node-only traffic pack (used before the account quota, one-off: it does
// not refill on a traffic reset) and a per-period cap on the node. Bytes are
// counted after the node's multiplier.
type UserNodeQuota struct {
	UserID    string `gorm:"primaryKey;size:32" json:"userId"`
	NodeID    string `gorm:"primaryKey;size:32;index" json:"nodeId"`
	Extra     int64  `json:"extra"`     // traffic pack size
	ExtraUsed int64  `json:"extraUsed"` // drawn from the pack so far
	Limit     int64  `json:"limit"`     // cap on this node per period, 0 = none
	Used      int64  `json:"used"`      // traffic on this node this period
	// Source says who owns Limit: "" / "manual" = an admin set it in the
	// user drawer, "plan" = materialised from the user's plan. The pack
	// (Extra) is always the admin's, whatever the source.
	Source    string    `gorm:"size:8" json:"source"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// PackLeft is what remains of the traffic pack.
func (q UserNodeQuota) PackLeft() int64 { return max(q.Extra-q.ExtraUsed, 0) }

// Capped reports whether the per-node cap is reached.
func (q UserNodeQuota) Capped() bool { return q.Limit > 0 && q.Used >= q.Limit }

// OnlineDevice is one source IP a user is connected from, with the nodes it
// reached and, when the same IP fetched the subscription, the client's model.
type OnlineDevice struct {
	IP       string    `json:"ip"`
	Nodes    []string  `json:"nodes"`
	Seen     time.Time `json:"seen"`
	Model    string    `json:"model,omitempty"`
	OS       string    `json:"os,omitempty"`
	Excluded string    `json:"excluded,omitempty"` // trusted, cdn, or node; not counted toward IPLimit
	// Geo comes from the route city database when one is enabled, and
	// GeoState says why it is empty otherwise. Network is the carrier or
	// organisation, from the same row or the ASN database.
	Geo      string `json:"geo,omitempty"`
	Network  string `json:"network,omitempty"`
	GeoState string `json:"geoState,omitempty"`
	// RelayNodes identifies upstream nodes whose known address matches IP.
	// An address match is evidence of a hop, never proof of a client's identity.
	RelayNodes []OnlineNodeRef `json:"relayNodes,omitempty"`
}

// OnlineNodeRef retains stable IDs alongside display names (names may change).
type OnlineNodeRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// OnlineNode is a node that currently reports this user's connections.
// Relay paths describe configured topology, not proof that a particular flow
// traversed every configured node.
type OnlineNode struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Seen         time.Time       `json:"seen"`
	RelayTargets []OnlineNodeRef `json:"relayTargets,omitempty"`
}

// UserDevice is a client device (HWID) that fetched a user's subscription.
// UserIPSighting is one (user, source IP) pair the fleet has seen online:
// the raw material for IP-churn abuse detection (many distinct IPs in a
// day = the account is being shared in rotation, which the simultaneous
// ip_limit cannot see). Rows are pruned after a week.
type UserIPSighting struct {
	UserID    string    `gorm:"primaryKey;size:32" json:"userId"`
	IP        string    `gorm:"primaryKey;size:64" json:"ip"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `gorm:"index" json:"lastSeen"`
}

// SubFetchStat aggregates subscription fetches per user, hour, source IP
// and client UA: the raw material for leak detection (one subscription
// pulled from many IPs / by many different clients in a day). Rows are
// pruned after a week.
type SubFetchStat struct {
	UserID string    `gorm:"primaryKey;size:32" json:"userId"`
	Hour   time.Time `gorm:"primaryKey" json:"hour"`
	IP     string    `gorm:"primaryKey;size:64" json:"ip"`
	UA     string    `gorm:"primaryKey;size:255" json:"ua"`
	Count  int       `json:"count"`
}

// UserDestStat is one user's destination-shape aggregate for one hour on
// one node, reported by the agent (counts only — raw destinations never
// leave the node): the raw material for P2P-shape detection. DstIPs is a
// lower bound when Saturated (the agent's dedup set overflowed). Rows
// are pruned after a week.
type UserDestStat struct {
	UserID         string    `gorm:"primaryKey;size:32" json:"userId"`
	Hour           time.Time `gorm:"primaryKey" json:"hour"`
	NodeID         string    `gorm:"primaryKey;size:32" json:"nodeId"`
	DstIPs         int       `json:"dstIps"`
	Connections    int       `json:"connections"`
	UDPConnections int       `json:"udpConnections"`
	Saturated      bool      `json:"saturated"`
	// Approx: the bucket's user attribution is approximate (sing-box
	// source-IP ownership, design batch 2); alerts say so.
	Approx bool `json:"approx"`
}

type UserDevice struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	UserID    string    `gorm:"size:32;uniqueIndex:idx_user_hwid" json:"userId"`
	HWID      string    `gorm:"column:hwid;size:128;uniqueIndex:idx_user_hwid" json:"hwid"`
	OS        string    `gorm:"size:64" json:"os"`
	Model     string    `gorm:"size:128" json:"model"`
	UserAgent string    `gorm:"size:255" json:"userAgent"`
	IP        string    `gorm:"size:64" json:"ip"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
	// SubLastSeen / GameLastSeen stamp the most recent fetch in each
	// scope: the ordinary subscription and the game config (design
	// game-acceleration D7). One row serves both scopes — the unique
	// (user, hwid) index forbids a row per scope — but the device
	// limits count per scope: a row is a subscription device when
	// SubLastSeen is set, a game device when GameLastSeen is set.
	// Rows predating scoped counting have neither stamp and count as
	// subscription devices, which is all they ever fetched.
	SubLastSeen  *time.Time `json:"subLastSeen"`
	GameLastSeen *time.Time `json:"gameLastSeen"`
}

// TagTraffic accumulates the bytes an inbound or outbound of a node carried
// since its last reset (Kind "inbound" / "outbound").
type TagTraffic struct {
	NodeID    string    `gorm:"size:32;uniqueIndex:idx_tag_traffic" json:"nodeId"`
	Kind      string    `gorm:"size:16;uniqueIndex:idx_tag_traffic" json:"kind"`
	Tag       string    `gorm:"size:128;uniqueIndex:idx_tag_traffic" json:"tag"`
	Up        int64     `json:"up"`
	Down      int64     `json:"down"`
	UpdatedAt time.Time `json:"updatedAt"`
}
