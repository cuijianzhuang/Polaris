package core

import (
	"github.com/cuijianzhuang/polaris/internal/model"
)

// OVPNEventSource is implemented by adapters that observe
// connection / authentication events worth auditing on the panel
// (only the openvpn adapter: its management feed sees client
// connect / disconnect notifications and its auth hook records
// failed password verifications). The agent drains events into the
// durable traffic queue, so they inherit its persistence and the
// panel's batch-level deduplication — an event is never lost to a
// panel restart or a dropped stream, and never counted twice.
type OVPNEventSource interface {
	// DrainOVPNEvents returns the events buffered since the last
	// drain and clears the buffer. Implementations bound the
	// buffer; overflow drops the oldest events.
	DrainOVPNEvents() []model.OVPNEvent
}
