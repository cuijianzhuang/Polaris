package store

import "time"

// PaymentReceipt is written before acknowledging a trusted payment callback.
// A delivery transaction can be retried independently without charging twice.
type PaymentReceipt struct {
	Ref        string    `gorm:"primaryKey;size:128" json:"ref"`
	OrderID    string    `gorm:"size:32;index" json:"orderId"`
	Method     string    `gorm:"size:16" json:"method"`
	Amount     string    `gorm:"size:32" json:"amount"`
	Currency   string    `gorm:"size:8" json:"currency"`
	Status     string    `gorm:"size:16;index" json:"status"` // pending / done / review
	Attempts   int       `json:"attempts"`
	NextAt     time.Time `gorm:"index" json:"nextAt"`
	LeaseUntil time.Time `json:"-"`
	LeaseToken string    `gorm:"size:32" json:"-"`
	LastError  string    `gorm:"size:255" json:"lastError"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// BuyerLock serializes creation of the first account for a Telegram buyer.
// Existing accounts also take the same user-row lock as admin/API commands.
type ShopBuyerLock struct {
	Key       string `gorm:"primaryKey;size:128" json:"-"`
	UpdatedAt time.Time
}

// RefundJob freezes the original bot credentials; secrets never enter APIs.
// requesting/confirming are uncertain results, not a fabricated refund.
type RefundJob struct {
	OrderID    string    `gorm:"primaryKey;size:32" json:"orderId"`
	Ref        string    `gorm:"size:128" json:"-"`
	Buyer      int64     `json:"-"`
	BotToken   string    `gorm:"type:text" json:"-"`
	APIBase    string    `gorm:"size:1024" json:"-"`
	Status     string    `gorm:"size:16;index" json:"status"` // pending / requesting / confirming / confirmed / done
	Attempts   int       `json:"attempts"`
	NextAt     time.Time `gorm:"index" json:"nextAt"`
	LeaseUntil time.Time `json:"-"`
	LeaseToken string    `gorm:"size:32" json:"-"`
	LastError  string    `gorm:"size:255" json:"lastError"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// Cluster operations outlive transient LISTEN/NOTIFY connections.
// accepted means the local request was written / restart was scheduled;
// the updater result remains a separate, authoritative success/failure
// report — the instance writes it back into its own delivery (done /
// failed) when it consumes update-result, so other instances can read
// the outcome instead of guessing from the member's version alone.
type ClusterOperation struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	Kind      string    `gorm:"size:16" json:"kind"`
	Target    string    `gorm:"size:128" json:"target"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `gorm:"index" json:"expiresAt"`
	// Orchestration state, used by kind = "syncupdate" only (empty for
	// the fire-and-forget kinds): the leader advances Phase with
	// compare-and-swap updates and leaves the outcome in State/Detail.
	// LeaderMember pins the leader stage's target member when the phase
	// is entered, so a lease change mid-upgrade cannot retarget it.
	State        string    `gorm:"size:16;index" json:"state,omitempty"`
	Phase        string    `gorm:"size:16" json:"phase,omitempty"`
	Detail       string    `gorm:"size:512" json:"detail,omitempty"`
	LeaderMember string    `gorm:"size:32" json:"-"`
	UpdatedAt    time.Time `json:"updatedAt,omitempty"`
}
type ClusterDelivery struct {
	OperationID   string     `gorm:"primaryKey;size:32" json:"operationId"`
	MemberID      string     `gorm:"primaryKey;size:32" json:"memberId"`
	BeforeVersion string     `gorm:"size:128" json:"-"`
	Status        string     `gorm:"size:16;index" json:"status"` // pending / accepted / done / failed
	Attempts      int        `json:"attempts"`
	NextAt        time.Time  `json:"nextAt"`
	LastError     string     `gorm:"size:255" json:"lastError"`
	AcceptedAt    *time.Time `json:"acceptedAt,omitempty"`
	// AfterVersion and FinishedAt are the completion receipt for update
	// deliveries: the local updater's result, written back by the instance
	// itself (checkUpdateResult). They stay empty for other kinds and while
	// an update is still running.
	AfterVersion string     `gorm:"size:128" json:"afterVersion,omitempty"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
}

type OperationalStatus struct {
	Key         string     `gorm:"primaryKey;size:128" json:"key"`
	Detail      string     `gorm:"size:255" json:"detail"`
	Failed      bool       `json:"failed"`
	FirstSeen   time.Time  `json:"firstSeen"`
	LastSuccess *time.Time `json:"lastSuccess,omitempty"`
	LastFailure *time.Time `json:"lastFailure,omitempty"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// RelayBusinessStatus retains the latest standard-target diagnostic attempt.
// It contains no temporary identity, target address, or raw Agent message.
type RelayBusinessStatus struct {
	ChainID          string `gorm:"primaryKey;size:32"`
	InboundID        string `gorm:"size:32;index"`
	NodeID           string `gorm:"size:32;index"`
	RunID            string `gorm:"size:32"`
	Fingerprint      string `gorm:"size:64"`
	State            string `gorm:"size:16"`
	StartedAt        time.Time
	CheckedAt        *time.Time
	BusinessVerified bool
	CleanupVerified  bool
	FailedChecks     JSON[[]string]
}

// UpgradeRollout upgrades nodes a batch at a time: a canary batch first,
// then the rest, each batch held healthy for a soak period before the next.
// A failure stops the rollout (core upgrades of the batch are rolled back).
// The leader drives it under a lease, so it resumes after a restart.
// ProgressHash/ProgressAt/WatchdogAt serve the no-progress watchdog: a
// fingerprint of everything that counts as the rollout moving, when it
// last changed, and when the watchdog last reconciled a stall.
type UpgradeRollout struct {
	ID             string                       `gorm:"primaryKey;size:32" json:"id"`
	Kind           string                       `gorm:"size:8" json:"kind"` // agent / core
	CoreType       string                       `gorm:"size:16" json:"coreType,omitempty"`
	Version        string                       `gorm:"size:64" json:"version"`
	NodeIDs        JSON[[]string]               `json:"nodeIds"`
	Canary         int                          `json:"canary"`
	BatchSize      int                          `json:"batchSize"`
	SoakSeconds    int                          `json:"soakSeconds"`
	ProbeInbounds  bool                         `json:"probeInbounds"`
	State          string                       `gorm:"size:16;index" json:"state"` // running / paused / rolling_back / done / failed / canceled
	Cursor         int                          `json:"cursor"`                     // nodes started so far
	Batch          JSON[[]string]               `json:"batch"`                      // nodes of the batch under watch
	BatchStarted   *time.Time                   `json:"batchStarted,omitempty"`
	HealthySince   *time.Time                   `json:"healthySince,omitempty"`
	Results        JSON[map[string]RolloutNode] `json:"results"`
	LastError      string                       `gorm:"size:512" json:"lastError,omitempty"`
	ProgressHash   string                       `gorm:"size:64" json:"-"`
	ProgressAt     *time.Time                   `json:"-"`
	WatchdogAt     *time.Time                   `json:"-"`
	LeaseUntil     time.Time                    `json:"-"`
	LeaseToken     string                       `gorm:"size:32" json:"-"`
	ControlVersion int64                        `gorm:"not null;default:0" json:"-"`
	CreatedBy      string                       `gorm:"size:64" json:"createdBy"`
	CreatedAt      time.Time                    `json:"createdAt"`
	UpdatedAt      time.Time                    `json:"updatedAt"`
}

// RolloutNode is one node's outcome in a rollout.
type RolloutNode struct {
	State string    `json:"state"` // upgrading / ok / failed / skipped / rolled_back
	Error string    `json:"error,omitempty"`
	Prev  string    `json:"prev,omitempty"` // core version before, for rollback
	At    time.Time `json:"at"`
}
