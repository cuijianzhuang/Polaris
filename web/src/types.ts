export type OutboundIPStrategy = 'auto' | 'ipv4_only' | 'ipv6_only' | 'prefer_ipv4' | 'prefer_ipv6'
export type CoreType = 'xray' | 'singbox' | 'mihomo' | 'hysteria' | 'forwarder' | 'gost' | 'caddy' | 'cloudflared' | 'strongswan' | 'openvpn' | 'wireguard' | 'auto'
export type Protocol = 'vless' | 'vmess' | 'trojan' | 'shadowsocks' | 'hysteria2' | 'tuic' | 'anytls' | 'snell' | 'shadowtls' | 'naive' | 'socks' | 'http' | 'ikev2' | 'l2tp' | 'ipsec' | 'openvpn' | 'wireguard'
export type Transport = 'tcp' | 'ws' | 'grpc' | 'httpupgrade' | 'xhttp' | 'kcp' | 'quic' | 'udp'
export type Security = 'none' | 'tls' | 'reality'

export interface Fallback { inboundId: string; path?: string; alpn?: string; xver?: number }
export interface ProtocolSpec {
  type: Protocol; flow?: string; visionUDP443?: boolean; method?: string; congestionControl?: string
  upMbps?: number; downMbps?: number; obfs?: string; obfsPassword?: string
  handshakeServer?: string; detour?: string; udp?: boolean
  snellAuth?: 'userkey' | 'psk'; snellUserId?: string
  snellVersion?: 5 | 6; snellMode?: string; snellObfs?: string
  fallbacks?: Fallback[]
  decryption?: string; encryption?: string; testSeed?: number[]
  vpnPoolV4?: string; vpnPoolV6?: string; vpnDns?: string[]; vpnPsk?: string; vpnSelfSigned?: boolean; vpnGroup?: string
  ovpnMode?: string; ovpnRedirectGw?: boolean; ovpnRoutes?: string[]; ovpnMaxClients?: number; ovpnStaticIp?: boolean; ovpnClientToClient?: boolean; ovpnTotpRequired?: boolean
  ovpnMultiRemote?: boolean; ovpnBackupRemotes?: string[]; ovpnRemoteRandom?: boolean
  ovpnServerDirectives?: string; ovpnClientExtra?: string
  ovpnBlockHostAccess?: boolean; ovpnInterClient?: string
  ovpnGroupRules?: { from: string; to: string }[]; ovpnDmzUser?: string
  ovpnLocal?: string; ovpnDomain?: string; ovpnRenegSec?: number; ovpnTunMtu?: number; ovpnMssFix?: number; ovpnDco?: boolean
  ovpnLockoutThreshold?: number; ovpnLockoutWindowMin?: number; ovpnLockoutMinutes?: number
  wgServerPublicKey?: string; wgMtu?: number; wgClientToClient?: boolean; wgRoutes?: string[]; wgFullTunnel?: boolean; wgAllowDirect?: boolean
  wgGroupRules?: { groups: { name: string; members: string[] }[]; allow: { a: string; b: string }[] }
}
export interface TransportSpec { type: Transport; path?: string; host?: string; serviceName?: string; mode?: string; headerType?: string; seed?: string; acceptProxyProtocol?: boolean }
export interface SecuritySpec {
  type: Security; serverName?: string; alpn?: string[]; fingerprint?: string; certificateId?: string
  realityDest?: string; realityServerNames?: string[]; realityPrivateKey?: string; realityPublicKey?: string; realityShortIds?: string[]
  realityMaxTimeDiff?: number; realityMinClientVer?: string; realityMaxClientVer?: string; realitySpiderX?: string
  realityMldsa65Seed?: string; realityMldsa65Verify?: string
  ech?: boolean; echConfigList?: string; echServerKeys?: string
  realityLimitUpload?: LimitFallback; realityLimitDownload?: LimitFallback
}
export interface LimitFallback { afterBytes?: number; bytesPerSec?: number; burstBytesPerSec?: number }
export interface SniffSpec { enabled: boolean; destOverride?: string[]; routeOnly?: boolean; metadataOnly?: boolean; ipsExcluded?: string[]; domainsExcluded?: string[] }
export interface RealityScanResult {
  address?: string; serverName?: string; certNames?: string[]; asn?: string; org?: string; country?: string
  target: string; ok: boolean; tls?: string; alpn?: string; keyShare?: string; pq: boolean; mldsa?: boolean; certName?: string; issuer?: string; notAfter?: string
  names?: string[]; chainSize?: number; latencyMs?: number; problem?: string
}

export interface Combo { protocol: Protocol; transport: Transport; security: Security }
export interface CapSet { core: CoreType; version: string; combos: Combo[] | null; flows?: string[]; features?: string[]; hotUsers: boolean; outbounds?: string[]; realIp: boolean; balancers?: string[] }

export interface SystemInfo { cpu: number; mem: number; rxBps: number; txBps: number; uptime: number; load1: number; hostname: string }
export interface Core {
  id: string; nodeId: string; type: CoreType; version: string; status: string; pid: number; isDefault: boolean
  startedAt?: string; error: string; installedVersions: string[]; inbounds: number
  runningVersion?: string; prevVersion?: string; noUserTraffic?: boolean
  destStats?: boolean // this core produces destination-shape aggregates (P2P detection coverage)
  trafficMeter?: { mode: string; intervalSeconds: number; lastSuccess?: string; lastAttempt?: string; consecutiveFailures: number }
}
// An inbound the spec builder is holding back from a node (VPN gates),
// with the machine-readable block code (see dispatchBlockText).
export interface DispatchBlockNote { inboundId: string; core: CoreType; tag: string; block: string }
export interface Node {
  id: string; name: string; address: string; domain: string; region: string; flag: string; lat?: number | null; lng?: number | null; labels: string[]
  dispatchBlocks?: DispatchBlockNote[]
  agentFeatures?: string[]; agentVersion: string; status: string; lastSeen?: string; desiredRev: number; appliedRev: number; lastError: string; relayFor?: string[]
  defaultCore: CoreType; trafficRate: number; system: SystemInfo; revoked: boolean; sortOrder: number
  // User-brought nodes (user-nodes feature): ownerId "" = the admin's node.
  ownerId?: string; ownerName?: string; reviewState?: string; displayName?: string; publicName?: string
  cores: Core[]; inboundCount: number; connected: boolean; progress?: NodeProgress
  ddns: boolean; publicIpv4: string; publicIpv6: string; ipChangedAt?: string; noFirewall?: boolean
  xrayAccessLog?: boolean // per-node opt-in: xray access log feeds P2P shape detection
  level?: number // tier a group needs to reach the node (0 = not tiered)
  line?: string // line label (普通 / BGP / CN2 GIA / IEPL / ...), shown with the node name
  // Server traffic this billing cycle (host NICs) against the provider's allowance.
  netLimit?: number; netMode?: '' | 'sum' | 'up' | 'down' | 'max'; netResetDay?: number; netWarnPct?: number
  netOffset?: number; netRx?: number; netTx?: number; netCycleStart?: string; netWarned?: number
  netHealth?: NetCollectionHealth
}

export interface NetCollectionHealth {
  state: 'never' | 'healthy' | 'stale'; mode: 'boot' | 'epoch' | 'legacy' | 'unknown'
  checkedAt: string; lastSampleAt?: string; sampleAgeSeconds?: number; staleAfterSeconds: number
  baselineAt?: string; baselineReason?: string; lastGapAt?: string; lastGapSeconds: number
  receivedAtMonotonic?: number // client receipt time, retained when navigating between pages
}
// What the node's agent is doing right now (applying a revision, installing
// a core, upgrading itself); a finished one stays for about a minute.
export interface NodeProgress { active: boolean; stage: string; done: number; total: number; rev?: number; startedAt: number; error?: string; at: string }
export interface InboundHealth { ok: boolean; latencyMs: number; error: string; fails: number; since: string; checkedAt: string }
export interface Inbound {
  id: string; nodeId: string; core: CoreType; tag: string; listen: string; port: number
  protocol: ProtocolSpec; transport: TransportSpec; security: SecuritySpec; sniffing: SniffSpec; extra?: any
  enabled: boolean; templateId?: string; overriddenFields: string[]; remark: string
  nodeName: string; userCount: number; groupIds: string[]; endpoints: number; network: string; cdnCapable: boolean
  outboundTag: string; speedLimitMbps: number; outboundIPStrategy?: OutboundIPStrategy; relayOnly?: boolean; relayAccess?: { enabled: boolean; proxyProtocol: number; sourceOverrides?: Record<string, string[]> }
  muxGroupId?: string // SNI mux group this inbound belongs to (shares the group's port)
  health?: InboundHealth
  dispatchBlock?: string // spec builder is holding this inbound back; a block code (see dispatchBlockText)
}
export interface MuxGroup {
  id: string; nodeId: string; name: string; listen: string; port: number
  fallbackKind: '' | 'member' | 'external' | 'local'; fallbackInboundId?: string; fallbackTarget?: string
  enabled: boolean; memberCount: number
}
export interface NodeQuota { userId: string; nodeId: string; nodeName: string; extra: number; extraUsed: number; limit: number; used: number; source: string }
// Game acceleration (design docs/design/game-acceleration.md).
export interface GameServiceEntry { key: string; name: string; processNames: string[]; domainSuffixes: string[]; ipCidrs?: string[] }
export interface GameCatalog { builtin: GameServiceEntry[]; custom: GameServiceEntry[]; removed?: string[] }
export interface NodeGameView {
  nodeId: string; enabled: boolean; lineType: string; inboundId: string; services: string[]; disabled: boolean
  region: string; flag: string; catalog: { key: string; name: string }[]
}
export interface GameUsageDay { userId: string; day: string; nodeId: string; nodeName: string; up: number; down: number }
export interface GameSessionRow {
  id: string; sessionId: string; nodeId: string; nodeName: string; startedAt: string; lastSeenAt: string; endedAt?: string | null
  reportedSec: number; creditedSec: number; billedMin: number; peakConns: number; state: string; closeReason?: string
}
export interface GameUsage { trafficDays: GameUsageDay[]; sessions: GameSessionRow[]; openSessions: number }
export interface OnlineNodeRef { id: string; name: string }
export interface OnlineNode extends OnlineNodeRef { seen: string; relayTargets?: OnlineNodeRef[] }
export interface OnlineDevice { ip: string; nodes: string[]; seen: string; model?: string; os?: string; excluded?: 'trusted' | 'cdn' | 'node'; geo?: string; network?: string; geoState?: string; relayNodes?: OnlineNodeRef[] }
export interface User {
  id: string; username: string; uuid: string; password: string; trafficLimit: number; usedUp: number; usedDown: number
  expireAt?: string | null; expireAfterDays: number; ipLimit: number; status: string; subToken: string; resetPolicy: string; resetDay: number
  onlineAt?: string | null; bannedUntil?: string | null; onlineIps: string[]; onlineDevices: OnlineDevice[]; remark: string; groupIds: string[]; createdAt: string
  onlineIpState?: 'available' | 'partial' | 'unavailable' | 'expired' | 'none'; onlineIpSeenAt?: string; onlineIpCount?: number; onlineNodes?: OnlineNode[]
  nodeIds: string[]; inboundIds: string[]; telegramId: number; email?: string; avatarURL?: string; planId?: string; extraTraffic?: number
  hasLoginPassword?: boolean // sign-in password (user center / member panel) is set; the hash itself is never sent
  vpnUsername?: string // IKEv2 / L2TP credential name; the VPN password itself is never sent
  ovpnModeOverride?: string // per-user OpenVPN auth mode override: '' follows the inbound, 'certonly' / 'certpass'
  hasGithub?: boolean // a GitHub account is bound for sign-in; the id itself is never sent
  githubLogin?: string // the bound GitHub username, for display
  passkeyCount?: number // registered passkeys (any RP); the credentials themselves never leave the server
  ssoCount?: number // bound SSO accounts across providers; subjects never leave the server
  renewDays: number; renewMax: number; renewCount: number; deviceLimit: number; speedUpMbps?: number; speedDownMbps?: number; lastSubAt?: string | null; lastSubUa?: string
  ownNodes?: number; ownPendingNodes?: number // brought-in VPS nodes (user-nodes feature), filled by the admin user list
  // Self-service forwarding quota: from the plan or granted directly.
  fwdMax?: number; fwdPortLo?: number; fwdPortHi?: number; fwdTraffic?: number; fwdRate?: number; fwdSpeedMbps?: number
  fwdUsed?: number; fwdCapped?: boolean
  fwdSource?: string // '' none / 'plan' / 'grant'
  fwdResetDay?: number // 0 = follows the account cycle
  fwdExpireAt?: string | null // null = follows the account expiry
  // Game acceleration entitlement and counters (snake_case: the game
  // entitlement is an embedded struct shared with plans).
  game_billing_mode?: string // '' none / 'time' / 'traffic'
  game_devices?: number
  game_services?: string[]
  game_traffic?: number // bytes per period (traffic mode)
  game_time_limit_sec?: number // seconds per period (time mode)
  game_unlimited?: boolean
  game_used?: number
  game_time_used_sec?: number
  game_capped?: boolean
  game_source?: string // '' none / 'plan' / 'grant'
  game_reset_day?: number // 0 = follows the account cycle
  game_expire_at?: string | null // null = follows the account expiry
  game_exhausted_at?: string | null
  // Remote-desktop entitlement (snake_case, embedded struct shared
  // with plans, as with game).
  rd_enabled?: boolean
  rd_max_sessions?: number // 0 = design default (2)
  rd_source?: string // '' none / 'plan' / 'grant'
  rd_expire_at?: string | null // null = follows the account expiry
}
export interface UserDevice { id: string; hwid: string; os: string; model: string; userAgent: string; ip: string; firstSeen: string; lastSeen: string }
export interface Group {
  id: string; name: string; remark: string; inboundIds: string[]; nodeIds: string[]; level: number; userCount: number; isDefault?: boolean; speedUpMbps?: number; speedDownMbps?: number
  // A plan is a group sold as a package.
  plan?: boolean; trafficLimit?: number; days?: number; resetPolicy?: string; resetDay?: number; deviceLimit?: number; ipLimit?: number; nodeLimit?: number
  // Self-service port forwarding (professional edition).
  fwdMax?: number; fwdPortLo?: number; fwdPortHi?: number; fwdTraffic?: number; fwdRate?: number; fwdSpeedMbps?: number
  // Game acceleration entitlement (snake_case, as on the user).
  game_billing_mode?: string; game_devices?: number; game_services?: string[]
  game_traffic?: number; game_time_limit_sec?: number; game_unlimited?: boolean
  // Remote-desktop entitlement (snake_case, as on the user).
  rd_enabled?: boolean; rd_max_sessions?: number
  price?: string; fallbackId?: string; fallbackName?: string; sort?: number
  sale?: boolean; priceStars?: number; priceCny?: number; priceUsdt?: number
  nodeRates?: Record<string, number>
  nodeLimits?: Record<string, number>
  viewGroups?: string[] // ordered SubViewGroup ids bound to this plan
}
export interface TrafficPack {
  id: string; name: string; traffic: number; planIds: string[]; sale: boolean; priceStars: number; priceCny: number; priceUsdt: number; sort: number
}
export interface Endpoint { id: string; inboundId: string; kind: 'direct' | 'cdn' | 'relay'; address: string; port: number; sni: string; host: string; path: string; cdnProfileId: string; relayChainId: string; remark: string
  target?: { originPort?: number; scheme?: 'http' | 'https'; server: string; port: number; sni: string; host: string; path: string }; warnings?: string[] }
export interface CDNProfile {
	// Tunnel UUID is public routing metadata; connector credentials stay on the node.
	originMode?: 'direct' | 'tunnel' | ''; tunnelId?: string
	tunnelCredentialMode?: '' | 'local' | 'remote'; tunnelManaged?: boolean; tunnelNodeId?: string; hasTunnelCredentials?: boolean
  scheme?: 'http' | 'https'
  id: string; name: string; provider: string; originDomain: string; tlsMode: string; ports: number[]; preferredIps: string[]
  ipSourceUrl: string; pinnedHosts?: string[]; blockedHosts?: string[]; stalePolicy?: 'keep' | 'source'; ipTopN: number; expandPerIp: boolean; autoDns: boolean; caddyFronting: boolean; hasToken: boolean; tokenSource: '' | 'profile' | 'cdn' | 'dns'
  zoneId: string; lastRefreshAt?: string; lastError: string; inbounds: number; serves?: { node: string; tag: string; host: string }[]
  nodeCheck: boolean; staleHours: number; badIps: string[] | null; checkedAt?: string; portChecks?: Record<string, { badIps: string[]; allFailed: boolean; at: string }>; carrierSplit: boolean; regionSplit?: boolean; reports: CDNIPReport[]; shared?: string[]; thirdParty?: string[]; probes: CDNProbe[]
}
export interface CDNProbe { region?: string; port?: number; source: string; tokenId: string; prefix: string; createdAt: string; lastUsedAt?: string | null; lastIp: string }
export interface CDNIPReport { port?: number; scheme?: 'http' | 'https'; source: string; carrier?: string; region?: string; at: string; ips: { ip: string; latencyMs: number; loss: number; speed?: number; colo?: string }[] }
export interface ChainHop { nodeId: string; inboundId?: string; port?: number }
export interface HopProbe { nodeId: string; latencyMs: number; ok: boolean; skipped?: boolean; error?: string }
export interface Chain { id: string; name: string; mode: 'l4' | 'proxy'; hops: ChainHop[]; disabled?: boolean; published?: boolean; configurationIssues?: string[]; serviceUserId: string; probe: HopProbe[]; probedAt?: string; remark: string }
export interface Outbound { id: string; nodeId: string; tag: string; type: string; settings?: any; nodeRefInboundId: string; sourceNodeId?: string; detour: string; chainId: string; remark: string }
export interface RouteMatch { inbound?: string[]; userGroups?: string[]; users?: string[]; domain?: string[]; domainSuffix?: string[]; domainKeyword?: string[]; geosite?: string[]; geoip?: string[]; ipCidr?: string[]; ruleSets?: string[]; port?: string[]; network?: string; protocol?: string[] }
export interface RuleSet {
  id: string; tag: string; name: string; remark: string; sourceUrl: string; domain: string[]; domainSuffix: string[]; domainKeyword: string[]; ipCidr: string[]
  fetchedAt?: string; fetchError: string; count: number; used: string[]
}
export interface DNSServer { tag: string; address: string; domains?: string[]; detour?: string }
export interface DNSSpec {
  servers: DNSServer[]; strategy?: string; hosts?: Record<string, string[]>; domainStrategy?: string
  fakeip?: { inet4Range?: string; inet6Range?: string; domains?: string[] }
}
export interface DNSConfig { scope: string; mode: string; spec: DNSSpec; updatedAt?: string }
export interface RoutingRule { id: string; nodeId: string; match: RouteMatch; outboundTag: string; priority: number; chainId: string; remark: string }
export interface PortPolicy { mode: 'fixed' | 'range'; fixed?: number; min?: number; max?: number }
export interface EndpointTemplate { kind: string; cdnProfileId?: string; relayChainId?: string; address?: string; port?: number }
export interface TemplateItem {
  outboundIPStrategy?: OutboundIPStrategy
  key: string; name?: string; core: CoreType; protocol: ProtocolSpec; transport: TransportSpec; security: SecuritySpec; sniffing: SniffSpec
  port: PortPolicy; tagPattern: string; cert: string; endpoints: EndpointTemplate[]
}
export interface InboundTemplate { id: string; name: string; builtin: boolean; description: string; items: TemplateItem[]; groups: string[]; boundLabels: string[]; inbounds: number; nodes: number }
export interface PlannedInbound { nodeId: string; nodeName: string; itemKey: string; tag: string; core?: CoreType; port?: number; network?: string; cert: string; entries: string; result: 'new' | 'fix' | 'skip'; reason?: string; warnings?: string[] }
export interface NodePlan { nodeId: string; nodeName: string; summary: string; items: PlannedInbound[]; error?: string; applyStatus?: 'pending' | 'applied' | 'offline' | 'error' | 'skipped'; revision?: number }
export interface TemplateRealityCheck { ok: boolean; from: string; checkedAt: string; results: RealityScanResult[] }
export interface TemplatePlan { planId: string; expiresAt: string; state?: string; plans: NodePlan[]; checks?: Record<string, TemplateRealityCheck>; summary: { nodes: number; create: number; adjusted: number; skipped: number } }
export interface Certificate { id: string; domain: string; provider: string; challenge?: string; nodeId?: string; cert: string; expireAt?: string; autoRenew: boolean; lastError: string; usedBy: number }
export interface Revision { id: number; nodeId: string; rev: number; reason: string; status: string; method: string; error: string; createdAt: string }
export interface AuditLog { id: number; admin: string; action: string; target: string; detail: string; ip: string; createdAt: string }
export interface SubTemplate { revision?: number; id: string; format: string; name: string; content: string; isDefault: boolean; updatedAt: string }

export interface DNSProvider { id: string; name: string; kind: 'cloudflare' | 'webhook'; endpoint: string; hasToken: boolean }
export interface DomainBinding {
  id: string; nodeId: string; providerId: string; domain: string; family: 'ipv4' | 'ipv6' | 'dual'; proxied: boolean; ttl: number
  manualIPv4?: string; manualIPv6?: string
  current: string; status: string; lastError: string; syncedAt?: string
}
export interface Operator {
  type: 'filter' | 'rename' | 'sort' | 'dedup'; disabled?: boolean
  protocols?: string[]; regions?: string[]; include?: string; exclude?: string; dropInfo?: boolean
  kinds?: string[]; chainIds?: string[]; maxRate?: number; tags?: string[]
  pattern?: string; replace?: string; template?: string
  sortBy?: string[]; regionOrder?: string[]; desc?: boolean
}
export interface SubTraffic { upload: number; download: number; total: number; expire: number }
export interface SubSource {
  id: string; name: string; kind: 'url' | 'manual'; url?: string; content?: string; hasUrl?: boolean; hasContent?: boolean; urlHost?: string; revision?: number; userAgent: string; group: string; enabled: boolean
  refreshMin: number; nodeCount: number; userInfo: SubTraffic; fetchedAt?: string; lastError: string; sortOrder: number; remark: string
}
export interface SubProcessingRef { groupId: string; revision: number }
export interface SubProcessingGroup { id: string; name: string; remark: string; operators: Operator[]; revision: number; createdAt: string; updatedAt: string }
export interface SubViewGroup {
  id: string; name: string; remark: string
  selector: Operator; processingGroups: SubProcessingRef[]; operators: Operator[]
  kinds: string[]; chainIds: string[]; icon: string; sortOrder: number; pinned: boolean; grouped: boolean
  enabled: boolean; revision: number; createdAt: string; updatedAt: string
}
export interface SubProfile {
  processingGroups?: SubProcessingRef[]
  viewGroups?: string[]
  id: string; name: string; token: string; enabled: boolean; sourceIds: string[]; panelUserId: string; operators: Operator[]
  useGlobalOps: boolean; templates: Record<string, string>; converter: string; backend: string; backendConfig: string
  scheme: string; skipCert: boolean | null; forceUdp: boolean | null
  downloads: number; remark: string; url: string
}
export interface NodeRow { name: string; protocol: string; server: string; port: number; region: string; source: string; network: string; security: string }
export interface TGAdmin { id: string; chatId: number; name: string; role: 'owner' | 'operator'; nodeIds: string[]; notify: boolean; createdAt: string }
export interface RulePreset { key: string; name: string; description: string; outbound: string; priority: number; rules: RouteMatch[] }

export interface NodeTraffic {
  todayUp: number
  todayDown: number
  monthUp: number
  monthDown: number
  rawUp: number
  rawDown: number
}

export interface SourceReference { id: string; nodeId: string; tag: string; inboundIds: string[] }
export interface SourceNode { id: string; sourceId: string; name: string; protocol: string; server: string; port: number; network: string; security: string; missing: boolean; available: boolean; supported: boolean; reason?: string; source: string; references: SourceReference[] }
export interface SourceRefresh { id: string; revision: number; createdAt: string; unchanged: number; changes: { id: string; name: string; kind: string; fields?: string[] }[] }
export interface CDNCheck { ok: boolean; partial?: boolean; status?: number; message: string; steps: string[]; warnings?: string[] }
