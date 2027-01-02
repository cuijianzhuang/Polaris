// Package tpldiff holds the Server-independent field-level diff and
// merge of inbound-template config groups (protocol / transport /
// security / sniffing): leaf change listing, manual-override
// protection, selective sync and secret masking for display. It
// operates on plain JSON-shaped values only, never on *panel.Server,
// the database or store types, so it can be tested without a panel.
// Template persistence, preview/sync orchestration and HTTP stay in
// package panel.
package tpldiff
