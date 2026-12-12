import type { GameServiceEntry } from './types'

// Built-in starter templates for the custom game directory (settings →
// game acceleration): picking one when adding a game pre-fills the
// entry so the admin only adjusts. Process names come first — they
// are the reliable signal under TUN; domain suffixes are listed only
// where they are stable and well known, and IP ranges stay empty
// (game servers sit on dynamic cloud addresses). Every entry obeys
// the same rules the server validates on save (model.ValidateGameService).
export const GAME_TEMPLATES: GameServiceEntry[] = [
  { key: 'valorant', name: '无畏契约', processNames: ['VALORANT-Win64-Shipping.exe', 'VALORANT.exe'], domainSuffixes: ['riotgames.com'], ipCidrs: [] }, // i18n-ignore
  { key: 'lol', name: '英雄联盟', processNames: ['League of Legends.exe', 'LeagueClient.exe', 'RiotClientServices.exe'], domainSuffixes: ['riotgames.com'], ipCidrs: [] }, // i18n-ignore
  { key: 'genshin', name: '原神', processNames: ['GenshinImpact.exe', 'YuanShen.exe'], domainSuffixes: ['mihoyo.com', 'hoyoverse.com'], ipCidrs: [] }, // i18n-ignore
  { key: 'star-rail', name: '崩坏：星穹铁道', processNames: ['StarRail.exe'], domainSuffixes: ['mihoyo.com', 'hoyoverse.com'], ipCidrs: [] }, // i18n-ignore
  { key: 'zzz', name: '绝区零', processNames: ['ZenlessZoneZero.exe'], domainSuffixes: ['mihoyo.com', 'hoyoverse.com'], ipCidrs: [] }, // i18n-ignore
  { key: 'apex', name: 'Apex 英雄', processNames: ['r5apex.exe', 'r5apex_dx12.exe'], domainSuffixes: [], ipCidrs: [] }, // i18n-ignore
  { key: 'cs2', name: 'CS2', processNames: ['cs2.exe'], domainSuffixes: [], ipCidrs: [] },
  { key: 'fortnite', name: 'Fortnite', processNames: ['FortniteClient-Win64-Shipping.exe', 'FortniteLauncher.exe'], domainSuffixes: ['epicgames.com', 'fortnite.com'], ipCidrs: [] },
  { key: 'overwatch2', name: '守望先锋 2', processNames: ['Overwatch.exe'], domainSuffixes: ['blizzard.com', 'battle.net'], ipCidrs: [] }, // i18n-ignore
  { key: 'cod', name: '使命召唤', processNames: ['cod.exe'], domainSuffixes: ['callofduty.com', 'activision.com'], ipCidrs: [] }, // i18n-ignore
  { key: 'dota2', name: 'Dota 2', processNames: ['dota2.exe'], domainSuffixes: [], ipCidrs: [] },
  { key: 'delta-force', name: '三角洲行动', processNames: ['DeltaForceClient-Win64-Shipping.exe'], domainSuffixes: [], ipCidrs: [] }, // i18n-ignore
  { key: 'naraka', name: '永劫无间', processNames: ['NarakaBladepoint.exe'], domainSuffixes: [], ipCidrs: [] }, // i18n-ignore
  { key: 'roblox', name: 'Roblox', processNames: ['RobloxPlayerBeta.exe'], domainSuffixes: ['roblox.com'], ipCidrs: [] },
]
