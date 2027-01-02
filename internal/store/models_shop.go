package store

import "time"

// Order is a plan bought in the Telegram bot. Its ID is what the payment
// provider echoes back (invoice payload, out_trade_no). PayRef holds the
// provider's transaction id: unique, so one payment fulfils one order.
type Order struct {
	ID           string     `gorm:"primaryKey;size:32" json:"id"`
	TelegramID   int64      `gorm:"index" json:"telegramId"`
	TGName       string     `gorm:"size:64" json:"tgName"`
	UserID       string     `gorm:"size:32;index" json:"userId"`
	PlanID       string     `gorm:"size:32" json:"planId"`
	PlanName     string     `gorm:"size:64" json:"planName"`
	Kind         string     `gorm:"size:8" json:"kind"` // "" = plan, pack = traffic pack
	PackID       string     `gorm:"size:32" json:"packId"`
	Method       string     `gorm:"size:16;index" json:"method"` // stars / epay / usdt / code / manual
	Amount       string     `gorm:"size:32" json:"amount"`       // decimal text in Currency
	Currency     string     `gorm:"size:8" json:"currency"`      // XTR / CNY / USDT
	Status       string     `gorm:"size:16;index" json:"status"` // pending / processing / paid / expired / cancelled / failed / refund_pending / refunded
	PayRef       *string    `gorm:"size:128;uniqueIndex" json:"payRef"`
	Detail       string     `gorm:"size:255" json:"detail"`
	CreatedAt    time.Time  `gorm:"index" json:"createdAt"`
	ExpiresAt    time.Time  `json:"expiresAt"`
	PaidAt       *time.Time `json:"paidAt"`
	Entitlements string     `gorm:"type:text" json:"-"`     // versioned purchase-time limits; empty on legacy orders
	PayAddress   string     `gorm:"size:128" json:"-"`      // frozen USDT receiving address
	StarsURL     string     `gorm:"type:text" json:"-"`     // cached native checkout link; never expose in admin responses
	StarsBotID   int64      `json:"-"`                      // links belong to the bot that created them
	Chain        string     `gorm:"size:16" json:"chain"`   // USDT network (tron, bsc, polygon, arbitrum; "" = tron)
	WebKey       string     `gorm:"size:64;index" json:"-"` // web shop: hash of the buyer's browser key
	CouponCode   string     `gorm:"size:32;index" json:"couponCode"`
	OrigAmount   string     `gorm:"size:32" json:"originalAmount"` // price before the coupon
	Web          bool       `gorm:"-" json:"web"`                  // bought in the web shop (set by listOrders)
	Deletable    bool       `gorm:"-" json:"deletable"`            // the admin may delete it (set by listOrders)
}

// Ticket is a support request from a user. Status: open (waiting for an
// admin), answered (waiting for the user), closed.
type Ticket struct {
	ID          string     `gorm:"primaryKey;size:32" json:"id"`
	No          int64      `gorm:"uniqueIndex" json:"no"` // short number shown to people
	UserID      string     `gorm:"size:32;index" json:"userId"`
	Subject     string     `gorm:"size:120" json:"subject"`
	Status      string     `gorm:"size:16;index" json:"status"`
	UserUnread  bool       `json:"userUnread"`  // an admin reply the user has not opened
	AdminUnread bool       `json:"adminUnread"` // a user message no admin has opened
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `gorm:"index" json:"updatedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
	Username    string     `gorm:"-" json:"username,omitempty"`
}

// TicketMessage is one message in a ticket.
type TicketMessage struct {
	ID        string    `gorm:"primaryKey;size:32" json:"id"`
	TicketID  string    `gorm:"size:32;index" json:"ticketId"`
	Admin     bool      `json:"admin"`                 // written by an admin
	Author    string    `gorm:"size:64" json:"author"` // admin name, or the username
	Body      string    `gorm:"type:text" json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

// Coupon is a discount code for the shop: a percentage off, or a fixed
// amount off in each currency. Used counts paid orders.
type Coupon struct {
	Code      string     `gorm:"primaryKey;size:32" json:"code"`
	Name      string     `gorm:"size:64" json:"name"`
	Percent   int        `json:"percent"` // 1–100; 0 = fixed amounts below
	OffCNY    float64    `json:"offCny"`
	OffUSDT   float64    `json:"offUsdt"`
	OffStars  int        `json:"offStars"`
	PlanIDs   string     `gorm:"type:text" json:"-"` // JSON list; empty = every plan
	Plans     bool       `json:"plans"`              // usable for plans
	Packs     bool       `json:"packs"`              // usable for traffic packs
	MaxUses   int        `json:"maxUses"`            // 0 = unlimited
	PerUser   int        `json:"perUser"`            // 0 = unlimited
	Used      int        `json:"used"`
	StartsAt  *time.Time `json:"startsAt"`
	ExpiresAt *time.Time `json:"expiresAt"`
	Enabled   bool       `json:"enabled"`
	CreatedBy string     `gorm:"size:64" json:"createdBy"`
	CreatedAt time.Time  `json:"createdAt"`
	PlanList  []string   `gorm:"-" json:"planIds"`
}

// CouponUse records one paid order that used a coupon.
type CouponUse struct {
	ID         string    `gorm:"primaryKey;size:32" json:"id"`
	Code       string    `gorm:"size:32;index" json:"code"`
	OrderID    string    `gorm:"size:32;uniqueIndex" json:"orderId"`
	UserID     string    `gorm:"size:32;index" json:"userId"`
	TelegramID int64     `gorm:"index" json:"telegramId"`
	WebKey     string    `gorm:"size:64;index" json:"-"`
	CreatedAt  time.Time `json:"createdAt"`
}

// RedeemCode is a prepaid code for a plan or a traffic pack, sold
// elsewhere and redeemed in the bot.
type RedeemCode struct {
	Code      string     `gorm:"primaryKey;size:32" json:"code"`
	PlanID    string     `gorm:"size:32;index" json:"planId"`
	PackID    string     `gorm:"size:32" json:"packId"` // set for a traffic pack code (PlanID empty)
	Batch     string     `gorm:"size:64;index" json:"batch"`
	CreatedBy string     `gorm:"size:64" json:"createdBy"`
	ExpiresAt *time.Time `json:"expiresAt"`
	UsedBy    string     `gorm:"size:32" json:"usedBy"` // user id
	UsedAt    *time.Time `gorm:"index" json:"usedAt"`
	CreatedAt time.Time  `json:"createdAt"`
}

// TrafficPack is extra traffic sold on top of a plan (professional
// edition). It adds to the account's quota until the period ends.
type TrafficPack struct {
	ID         string         `gorm:"primaryKey;size:32" json:"id"`
	Name       string         `gorm:"size:64" json:"name"`
	Traffic    int64          `json:"traffic"` // bytes
	PlanIDs    JSON[[]string] `json:"planIds"` // plans that may buy it; empty = any user with a traffic quota
	Sale       bool           `json:"sale"`
	PriceStars int            `json:"priceStars"`
	PriceCNY   float64        `json:"priceCny"`
	PriceUSDT  float64        `json:"priceUsdt"`
	Sort       int            `json:"sort"`
	CreatedAt  time.Time      `json:"createdAt"`
}

// PlanNodeRate is a plan's own traffic multiplier on one node (professional
// edition), replacing the node's rate for the plan's users.
type PlanNodeRate struct {
	PlanID string  `gorm:"primaryKey;size:32"`
	NodeID string  `gorm:"primaryKey;size:32;index"`
	Rate   float64 `gorm:"not null"`
}

// PlanNodeLimit is a plan's per-node traffic cap for its users,
// materialised into UserNodeQuota.Limit when the plan applies. Only
// non-zero rows are stored: no row = the node is uncapped for the plan.
type PlanNodeLimit struct {
	PlanID string `gorm:"primaryKey;size:32"`
	NodeID string `gorm:"primaryKey;size:32;index"`
	Limit  int64  `gorm:"not null"` // bytes per period, counted after the node multiplier
}

// USDTReservation prevents independent panel instances from quoting the same
// amount at the same address while a payment may still arrive. Paid/cancelled
// orders keep their reservation until the matching window has passed.
type USDTReservation struct {
	Chain   string    `gorm:"primaryKey;size:16"`
	Address string    `gorm:"primaryKey;size:128"`
	Amount  string    `gorm:"primaryKey;size:32"`
	OrderID string    `gorm:"size:32;uniqueIndex"`
	Until   time.Time `gorm:"index"`
}
