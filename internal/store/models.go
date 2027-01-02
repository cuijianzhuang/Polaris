package store

import "time"

// Setting is a key/value system setting.
type Setting struct {
	Key   string `gorm:"primaryKey;size:64" json:"key"`
	Value string `gorm:"type:text" json:"value"`
}

// NotificationState coordinates operational notice attempts across instances.
// Message bodies and credentials are never persisted here.
type NotificationState struct {
	Key         string `gorm:"primaryKey;size:64"`
	NodeID      string `gorm:"size:32;index"`
	Fingerprint string `gorm:"size:64"`
	Token       string `gorm:"size:32"`
	Open        bool
	LastAttempt *time.Time
	Suppressed  int64
	UpdatedAt   time.Time `gorm:"index"`
}

// TGAdmin is a Telegram chat allowed to administer the panel. Owners see
// everything; operators only the nodes they are bound to.
// AIKnowledgeDocument is an owner-managed document used by the AI assistant.
// Audience controls whether a portal conversation may retrieve it.
type AIKnowledgeDocument struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Title     string    `gorm:"size:160" json:"title"`
	Body      string    `gorm:"type:text" json:"body"`
	Audience  string    `gorm:"size:16;index" json:"audience"` // portal / admin
	Enabled   bool      `json:"enabled"`
	Revision  int       `json:"revision"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type TGAdmin struct {
	AvatarEmail string         `gorm:"size:254" json:"-"` // avatar preference only
	ID          string         `gorm:"primaryKey;size:32" json:"id"`
	ChatID      int64          `gorm:"uniqueIndex" json:"chatId"`
	Name        string         `gorm:"size:64" json:"name"`
	Role        string         `gorm:"size:16" json:"role"` // owner / operator
	NodeIDs     JSON[[]string] `json:"nodeIds"`
	Notify      bool           `json:"notify"`
	CreatedAt   time.Time      `json:"createdAt"`
}

// AllModels lists every table for migration.
func AllModels() []any {
	return []any{
		&Website{}, &RestoreDrill{}, &Node{}, &Core{}, &Inbound{}, &MuxGroup{}, &User{}, &Group{}, &GroupInbound{}, &UserGroup{}, &UserAccess{},
		&TrafficHourly{}, &Certificate{}, &ConfigRevision{}, &Admin{}, &Passkey{}, &UserPasskey{}, &AccountRecoveryCode{}, &AuditLog{},
		&Endpoint{}, &CDNProfile{}, &Outbound{}, &Chain{}, &RoutingRule{}, &InboundTemplate{}, &TemplateRun{},
		&SubProcessingGroup{}, &SubProcessingGroupVersion{}, &SubViewGroup{}, &Setting{}, &AIKnowledgeDocument{}, &SubTemplate{}, &DNSProvider{}, &DomainBinding{}, &SubSource{}, &SubSourceNode{}, &SubSourceRefresh{}, &SubProfile{}, &TGAdmin{},
		&UserDevice{}, &TagTraffic{}, &ForwardRule{}, &UserNodeQuota{}, &ShareSubscription{},
		&UserIPSighting{}, &SubFetchStat{}, &UserDestStat{},
		&TrafficDaily{}, &TagTrafficDaily{}, &NodeMetric{}, &NodeResourceAlert{}, &AdminSession{}, &PortalSession{}, &PortalSessionEpoch{}, &LoginBan{}, &InboundHealth{}, &SSOProvider{}, &SSOBinding{}, &UserSSOBinding{}, &GroupNode{}, &NodeTrafficDaily{}, &NodeNetBoot{}, &NodeCost{},
		&DNSConfig{}, &RuleSet{}, &APIToken{}, &IdempotencyKey{}, &Webhook{}, &WebhookDelivery{}, &Plugin{},
		&Order{}, &RedeemCode{}, &TrafficPack{}, &PlanNodeRate{}, &PlanNodeLimit{}, &UserNotice{},
		&ClusterOperation{}, &ClusterDelivery{}, &OperationalStatus{}, &NotificationState{}, &RelayBusinessStatus{}, &PaymentReceipt{}, &ShopBuyerLock{}, &RefundJob{}, &USDTReservation{}, &TrafficInbox{}, &TrafficCursor{}, &TrafficBatchSeen{}, &ClusterLease{}, &ClusterSecret{}, &AgentPresence{}, &BusPayload{}, &EphemeralKV{}, &ClusterMember{}, &Coupon{}, &CouponUse{}, &Ticket{}, &TicketMessage{}, &NodeProvider{}, &ProbeTarget{}, &NodeLatency{}, &NodeRouteTrace{}, &NodeRouteLine{}, &NodeRouteSchedule{}, &NodeRouteScheduleState{}, &NodeMediaCheck{}, &NodeUnlock{}, &UnlockClient{}, &UnlockTrafficDay{}, &NodeGame{}, &GameTrafficDay{}, &GameSession{}, &UpgradeRollout{}, &NodeExternalMetric{}, &CDNIPReport{}, &NodeLineAccess{},
		&RemotePanel{}, &HAJoinToken{}, &HAPeer{}, &VPNCa{}, &UserOVPNCert{}, &OVPNProfileToken{}, &OVPNServerCert{}, &OVPNStaticIP{}, &OVPNCertAlert{}, &OVPNEvent{}, &UserWGKey{}, &WGStaticIP{}, &WGProfileToken{}, &WGRegCode{}, &WGDeviceToken{}, &WGPeerPSK{}, &RDDevice{}, &RDSession{}, &RDFileTransfer{}, &ClientRelease{},
	}
}
