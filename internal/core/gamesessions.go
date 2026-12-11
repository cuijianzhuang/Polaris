package core

import "context"

// GameSessionSource is implemented by adapters that can feed game
// session metering (design game-acceleration D6): the core's
// authentication path sees every connection being established — the
// authoritative session-open signal — and its online view reports
// live connection counts, which the agent uses only to calibrate
// (never to open) sessions authoritatively. Only the hysteria2
// adapter implements it: game acceleration rides hysteria2 inbounds
// only.
type GameSessionSource interface {
	// DrainGameAuthEvents returns, per user id, how many connections
	// authenticated successfully since the last drain, and clears
	// the counters. A connection that lives and dies between two
	// online polls still authenticated once, so short sessions are
	// never missed.
	DrainGameAuthEvents() map[string]int
	// GameOnlineCounts returns the live connection count per user
	// id. An error means no instance answered; the agent then skips
	// calibration for this round and relies on auth events alone.
	GameOnlineCounts(ctx context.Context) (map[string]int, error)
}
