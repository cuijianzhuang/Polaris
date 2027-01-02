// Package vpnexport holds the Server-independent generation of VPN
// client configuration files: the per-protocol export format matrix
// and the .mobileconfig / .sswan / .ps1 / .txt builders. It depends
// only on the model protocol types, never on *panel.Server, the
// database or configuration, so the builders can be tested without a
// panel. Entitlement checks, credential recovery, certificate lookup
// and HTTP serving stay in package panel, which assembles a Params
// and hands it to a builder.
package vpnexport
