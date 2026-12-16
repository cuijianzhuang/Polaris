package model

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
)

// GameTimeFeature advertises that an agent meters game sessions
// (design game-acceleration §3 / D6): hysteria2 auth-callback session
// bookkeeping plus /online connection-count calibration, reported as
// GameSessionDeltas on the traffic queue. Registered only in batch 4,
// together with the metering code itself; the agent's featureSet
// gates it on the hysteria core being compiled in, and the panel is
// fail-closed — a node that has not advertised it never receives
// time-billed game users.
const GameTimeFeature = "game-time-v1"

// GameProtocols is the set of inbound protocols that can carry game
// acceleration traffic (protocol expansion audit, design
// game-acceleration §11). A protocol qualifies when it natively
// carries UDP game traffic, the serving core renders per-user
// credentials for it (so the "<user>#game" shadow identity works
// unchanged), and the sing-box client renders a matching outbound for
// the TUN game config. This is the single definition: the node-role
// validation, spec delivery and the portal's reachable-node scan all
// consult it, so adding a protocol is a one-line change here plus its
// audit row. Shadowsocks qualifies only in its 2022 ciphers (the
// multi-user form both cores render); the role validation enforces
// that extra condition, since the set itself is protocol-granular.
var GameProtocols = []Protocol{ProtoHysteria2, ProtoTUIC, ProtoShadowsocks}

// GameProtocolSupported reports whether p can carry game traffic.
func GameProtocolSupported(p Protocol) bool { return slices.Contains(GameProtocols, p) }

// GameSessionProtocols is the subset of GameProtocols whose serving
// path feeds GameSessionSource (auth-event session metering), and can
// therefore carry time-billed game users. Today only Hysteria2
// qualifies: session bookkeeping feeds on the hysteria core's auth
// callbacks, and no other core implements the source — a TUIC inbound
// (sing-box) has no auth-event feed, so time users stay fail-closed
// there exactly as on a node without game-time-v1 (D6).
var GameSessionProtocols = []Protocol{ProtoHysteria2}

// GameSessionProtocolSupported reports whether p can meter game
// sessions and may therefore serve time-billed users.
func GameSessionProtocolSupported(p Protocol) bool {
	return slices.Contains(GameSessionProtocols, p)
}

// Game acceleration service directory (design docs/design/game-acceleration.md
// D2): the built-in catalogue of games / regions a game node can serve.
// The directory is client-config material only — process names, domain
// suffixes and IP ranges spliced into the generated sing-box TUN rules.
// The server side never identifies traffic by it; it only ever sees the
// "<user>#game" shadow identity. Admins can extend or override entries
// through the game_custom_services setting (same shape, keyed replace).
type GameService struct {
	Key string `json:"key"`
	// Name is the display label (portal / admin UI).
	Name string `json:"name"`
	// ProcessNames are client executable names matched by the TUN
	// process_name rule (Windows names in the built-in catalogue;
	// macOS path semantics differ — a documented v1 limitation).
	ProcessNames []string `json:"processNames"`
	// DomainSuffixes are matched by domain_suffix rules and steered to
	// the through-node resolver in the generated config's DNS rules.
	DomainSuffixes []string `json:"domainSuffixes"`
	// IPCIDRs are matched by ip_cidr rules; empty when the game's
	// servers sit on dynamic cloud ranges with no authoritative list.
	IPCIDRs []string `json:"ipCidrs,omitempty"`
}

// Built-in catalogue (reviewed 2026-12-12, design D2: PUBG only in v1).
//
// PUBG (PC, Steam) runs on AWS GameLift fleets whose addresses are
// dynamic and unpublished as a static CIDR list, so IPCIDRs stay empty
// and the Windows process_name rule is the primary matcher; the domain
// suffixes cover the game's own backend domains. Process names are the
// client executables: TslGame.exe (the game), TslGame_BE.exe (the
// BattlEye launcher), ExecPubg.exe (the Steam bootstrap). Operators
// extend or correct entries per game patch via the custom directory —
// a stale directory degrades to "some traffic goes direct", never to a
// wrong server-side decision.
var GameServices = []GameService{
	{
		Key:  "pubg-krjp",
		Name: "PUBG · KR/JP 服",
		ProcessNames: []string{
			"TslGame.exe", "TslGame_BE.exe", "ExecPubg.exe",
		},
		DomainSuffixes: []string{"pubg.com", "playbattlegrounds.com"},
	},
	{
		Key:  "pubg-as",
		Name: "PUBG · AS 服（新加坡）",
		ProcessNames: []string{
			"TslGame.exe", "TslGame_BE.exe", "ExecPubg.exe",
		},
		DomainSuffixes: []string{"pubg.com", "playbattlegrounds.com"},
	},
}

// GameServiceKeys lists the built-in service keys, in catalogue order.
var GameServiceKeys = func() []string {
	keys := make([]string, 0, len(GameServices))
	for _, svc := range GameServices {
		keys = append(keys, svc.Key)
	}
	return keys
}()

// GameServiceNames labels the built-in service keys for display.
var GameServiceNames = func() map[string]string {
	names := make(map[string]string, len(GameServices))
	for _, svc := range GameServices {
		names[svc.Key] = svc.Name
	}
	return names
}()

// GameServiceByKey returns the built-in catalogue entry for key.
func GameServiceByKey(key string) (GameService, bool) {
	for _, svc := range GameServices {
		if svc.Key == key {
			return svc, true
		}
	}
	return GameService{}, false
}

var gameServiceKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidateGameService checks one directory entry (built-in or custom)
// for the invariants the config renderer relies on. Custom entries are
// validated on save (admin settings, batch 6) and re-checked
// defensively whenever the catalogue is read.
func ValidateGameService(svc GameService) error {
	if !gameServiceKeyRe.MatchString(svc.Key) {
		return fmt.Errorf("游戏键 %q 不合法（小写字母、数字与连字符）", svc.Key)
	}
	if strings.TrimSpace(svc.Name) == "" || len(svc.Name) > 64 {
		return fmt.Errorf("游戏 %s 需要 1–64 字的显示名", svc.Key)
	}
	for _, p := range svc.ProcessNames {
		if p == "" || len(p) > 255 || strings.ContainsAny(p, "\x00\r\n") {
			return fmt.Errorf("游戏 %s 的进程名 %q 不合法", svc.Key, p)
		}
	}
	for _, d := range svc.DomainSuffixes {
		if d != strings.ToLower(d) || len(d) > 253 || strings.ContainsAny(d, " \t\r\n*://") ||
			!strings.Contains(d, ".") || strings.HasPrefix(d, ".") || strings.HasSuffix(d, ".") {
			return fmt.Errorf("游戏 %s 的域名后缀 %q 不合法", svc.Key, d)
		}
	}
	for _, cidr := range svc.IPCIDRs {
		if _, _, err := net.ParseCIDR(cidr); err != nil {
			if ip := net.ParseIP(cidr); ip == nil {
				return fmt.Errorf("游戏 %s 的 IP 段 %q 不合法", svc.Key, cidr)
			}
		}
	}
	return nil
}
