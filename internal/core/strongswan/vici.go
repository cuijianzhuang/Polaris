package strongswan

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

// A minimal VICI client (charon's management protocol), just enough
// for metering: list-sas to read per-SA identities and byte counters,
// terminate to drop a user's sessions. Hand-rolled on the standard
// library to keep the agent dependency-free; the wire format is
// length-prefixed packets carrying tag-length-value message trees.

var viciSocketPath = "/var/run/charon.vici"

const (
	viciCmdRequest      = 0
	viciCmdResponse     = 1
	viciEventRegister   = 3
	viciEventUnregister = 4
	viciEventConfirm    = 5
	viciEvent           = 7
)

const (
	viciSectionStart = 1
	viciSectionEnd   = 2
	viciKeyValue     = 3
	viciListStart    = 4
	viciListItem     = 5
	viciListEnd      = 6
)

// viciMsg is a decoded VICI message tree: sections nest, lists hold
// plain strings, everything else is a key/value string.
type viciMsg struct {
	kv       map[string]string
	sections map[string]*viciMsg
	lists    map[string][]string
}

func (m *viciMsg) get(key string) string {
	if m == nil {
		return ""
	}
	return m.kv[key]
}

func (m *viciMsg) section(name string) *viciMsg {
	if m == nil {
		return nil
	}
	return m.sections[name]
}

// viciBuild encodes message elements.
type viciBuild struct{ buf []byte }

func (b *viciBuild) kv(key, val string) {
	b.buf = append(b.buf, viciKeyValue, byte(len(key)))
	b.buf = append(b.buf, key...)
	var lb [2]byte
	binary.BigEndian.PutUint16(lb[:], uint16(len(val)))
	b.buf = append(b.buf, lb[:]...)
	b.buf = append(b.buf, val...)
}

func (b *viciBuild) sectionStart(name string) {
	b.buf = append(b.buf, viciSectionStart, byte(len(name)))
	b.buf = append(b.buf, name...)
}

func (b *viciBuild) sectionEnd() { b.buf = append(b.buf, viciSectionEnd) }

func (b *viciBuild) list(name string, items []string) {
	b.buf = append(b.buf, viciListStart, byte(len(name)))
	b.buf = append(b.buf, name...)
	for _, it := range items {
		b.buf = append(b.buf, viciListItem)
		var lb [2]byte
		binary.BigEndian.PutUint16(lb[:], uint16(len(it)))
		b.buf = append(b.buf, lb[:]...)
		b.buf = append(b.buf, it...)
	}
	b.buf = append(b.buf, viciListEnd)
}

type viciParser struct {
	buf []byte
	pos int
}

func (p *viciParser) readName() (string, error) {
	if p.pos >= len(p.buf) {
		return "", io.ErrUnexpectedEOF
	}
	n := int(p.buf[p.pos])
	p.pos++
	if p.pos+n > len(p.buf) {
		return "", io.ErrUnexpectedEOF
	}
	s := string(p.buf[p.pos : p.pos+n])
	p.pos += n
	return s, nil
}

func (p *viciParser) readVal() (string, error) {
	if p.pos+2 > len(p.buf) {
		return "", io.ErrUnexpectedEOF
	}
	n := int(binary.BigEndian.Uint16(p.buf[p.pos:]))
	p.pos += 2
	if p.pos+n > len(p.buf) {
		return "", io.ErrUnexpectedEOF
	}
	s := string(p.buf[p.pos : p.pos+n])
	p.pos += n
	return s, nil
}

// parseSection reads elements until SECTION_END or the buffer ends.
func (p *viciParser) parseSection() (*viciMsg, error) {
	m := &viciMsg{kv: map[string]string{}, sections: map[string]*viciMsg{}, lists: map[string][]string{}}
	for p.pos < len(p.buf) {
		t := p.buf[p.pos]
		p.pos++
		switch t {
		case viciSectionStart:
			name, err := p.readName()
			if err != nil {
				return nil, err
			}
			sub, err := p.parseSection()
			if err != nil {
				return nil, err
			}
			m.sections[name] = sub
		case viciSectionEnd:
			return m, nil
		case viciKeyValue:
			key, err := p.readName()
			if err != nil {
				return nil, err
			}
			val, err := p.readVal()
			if err != nil {
				return nil, err
			}
			m.kv[key] = val
		case viciListStart:
			name, err := p.readName()
			if err != nil {
				return nil, err
			}
			var items []string
			for p.pos < len(p.buf) && p.buf[p.pos] == viciListItem {
				p.pos++
				v, err := p.readVal()
				if err != nil {
					return nil, err
				}
				items = append(items, v)
			}
			if p.pos >= len(p.buf) || p.buf[p.pos] != viciListEnd {
				return nil, fmt.Errorf("vici: unterminated list %q", name)
			}
			p.pos++
			m.lists[name] = items
		default:
			return nil, fmt.Errorf("vici: unknown element type %d", t)
		}
	}
	return m, nil
}

func parseVICIMsg(b []byte) (*viciMsg, error) {
	p := &viciParser{buf: b}
	return p.parseSection()
}

type viciClient struct {
	conn net.Conn
}

func dialVICI(ctx context.Context) (*viciClient, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "unix", viciSocketPath)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}
	return &viciClient{conn: conn}, nil
}

func (c *viciClient) close() { _ = c.conn.Close() }

func (c *viciClient) writePacket(ptype byte, name string, msg []byte) error {
	var pkt []byte
	pkt = append(pkt, ptype)
	if name != "" {
		var lb [2]byte
		binary.BigEndian.PutUint16(lb[:], uint16(len(name)))
		pkt = append(pkt, lb[:]...)
		pkt = append(pkt, name...)
	}
	pkt = append(pkt, msg...)
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], uint32(len(pkt)))
	if _, err := c.conn.Write(lb[:]); err != nil {
		return err
	}
	_, err := c.conn.Write(pkt)
	return err
}

func (c *viciClient) readPacket() (byte, string, []byte, error) {
	var lb [4]byte
	if _, err := io.ReadFull(c.conn, lb[:]); err != nil {
		return 0, "", nil, err
	}
	n := binary.BigEndian.Uint32(lb[:])
	if n == 0 || n > 1<<24 {
		return 0, "", nil, fmt.Errorf("vici: implausible packet size %d", n)
	}
	pkt := make([]byte, n)
	if _, err := io.ReadFull(c.conn, pkt); err != nil {
		return 0, "", nil, err
	}
	ptype := pkt[0]
	rest := pkt[1:]
	switch ptype {
	case viciCmdRequest, viciEventRegister, viciEventUnregister, viciEvent:
		if len(rest) < 2 {
			return 0, "", nil, fmt.Errorf("vici: short named packet")
		}
		nl := int(binary.BigEndian.Uint16(rest))
		if len(rest) < 2+nl {
			return 0, "", nil, fmt.Errorf("vici: short packet name")
		}
		return ptype, string(rest[2 : 2+nl]), rest[2+nl:], nil
	}
	return ptype, "", rest, nil
}

// ikeSA is one IKE security association from list-sas.
type ikeSA struct {
	Conn       string
	UniqueID   string
	State      string
	EAPID      string
	XAuthID    string
	RemoteHost string
	VIPs       []string
	Children   []childSA
}

type childSA struct {
	Name     string
	ReqID    string
	State    string
	Mode     string
	BytesIn  uint64
	BytesOut uint64
}

// listSAs streams the list-sa events of one list-sas command.
func (c *viciClient) listSAs(ctx context.Context) ([]ikeSA, error) {
	if err := c.writePacket(viciEventRegister, "list-sa", nil); err != nil {
		return nil, err
	}
	ptype, _, _, err := c.readPacket()
	if err != nil {
		return nil, err
	}
	if ptype != viciEventConfirm {
		return nil, fmt.Errorf("vici: list-sa registration refused (packet %d)", ptype)
	}
	defer func() { _ = c.writePacket(viciEventUnregister, "list-sa", nil) }()
	if err := c.writePacket(viciCmdRequest, "list-sas", nil); err != nil {
		return nil, err
	}
	var out []ikeSA
	for {
		ptype, name, payload, err := c.readPacket()
		if err != nil {
			return nil, err
		}
		switch ptype {
		case viciEvent:
			if name != "list-sa" {
				continue
			}
			msg, err := parseVICIMsg(payload)
			if err != nil {
				return nil, err
			}
			out = append(out, decodeSAs(msg)...)
		case viciCmdResponse:
			msg, err := parseVICIMsg(payload)
			if err != nil {
				return nil, err
			}
			if msg.get("success") != "yes" {
				return nil, fmt.Errorf("vici: list-sas failed: %s", msg.get("errmsg"))
			}
			return out, nil
		default:
			return nil, fmt.Errorf("vici: unexpected packet %d during list-sas", ptype)
		}
	}
}

// decodeSAs extracts the IKE SAs from one list-sa event message. The
// event wraps each SA in a section named after its connection; a bare
// field set (no wrapper) is accepted too.
func decodeSAs(msg *viciMsg) []ikeSA {
	var out []ikeSA
	if len(msg.sections) == 0 {
		if sa, ok := decodeOneSA("", msg); ok {
			out = append(out, sa)
		}
		return out
	}
	for name, sec := range msg.sections {
		if sa, ok := decodeOneSA(name, sec); ok {
			out = append(out, sa)
		}
	}
	return out
}

func decodeOneSA(conn string, m *viciMsg) (ikeSA, bool) {
	if m.get("uniqueid") == "" {
		return ikeSA{}, false
	}
	sa := ikeSA{
		Conn:       conn,
		UniqueID:   m.get("uniqueid"),
		State:      m.get("state"),
		EAPID:      m.get("remote-eap-id"),
		XAuthID:    m.get("remote-xauth-id"),
		RemoteHost: m.get("remote-host"),
		VIPs:       m.lists["remote-vips"],
	}
	if kids := m.section("child-sas"); kids != nil {
		for name, cm := range kids.sections {
			bi, _ := strconv.ParseUint(cm.get("bytes-in"), 10, 64)
			bo, _ := strconv.ParseUint(cm.get("bytes-out"), 10, 64)
			sa.Children = append(sa.Children, childSA{
				Name: name, ReqID: cm.get("reqid"), State: cm.get("state"),
				Mode: cm.get("mode"), BytesIn: bi, BytesOut: bo,
			})
		}
	}
	return sa, true
}

// terminate drops one IKE SA by its unique id.
func (c *viciClient) terminate(ikeID string) error {
	var b viciBuild
	b.kv("ike-id", ikeID)
	if err := c.writePacket(viciCmdRequest, "terminate", b.buf); err != nil {
		return err
	}
	ptype, _, payload, err := c.readPacket()
	if err != nil {
		return err
	}
	if ptype != viciCmdResponse {
		return fmt.Errorf("vici: unexpected packet %d during terminate", ptype)
	}
	msg, err := parseVICIMsg(payload)
	if err != nil {
		return err
	}
	if msg.get("success") != "yes" {
		return fmt.Errorf("vici: terminate %s failed: %s", ikeID, msg.get("errmsg"))
	}
	return nil
}
