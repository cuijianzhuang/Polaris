package sub

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cuijianzhuang/polaris/internal/flags"
	"github.com/cuijianzhuang/polaris/internal/uitheme"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed assets/portal.html
var portalShellHTML string

//go:embed assets/portal-layout.html
var portalLayoutHTML string

//go:embed assets/portal.css
var portalShellCSS string

//go:embed assets/portal-services.css
var portalServicesCSS string

//go:embed assets/portal-apple.css
var portalAppleCSS string

//go:embed assets/portal.js
var portalShellJS string

//go:embed assets/portal-theme.js
var portalThemeJS string

//go:embed assets/portal-account.js
var portalAccountJS string

//go:embed assets/portal-binding.js
var portalBindingJS string

//go:embed assets/portal-cdn.html
var portalCDNHTML string

//go:embed assets/portal-cdn.js
var portalCDNScript string

var pageTpl = template.Must(template.New("page").Funcs(template.FuncMap{
	"bytes":     HumanBytes,
	"flagText":  flags.Text,
	"avatarURL": AvatarURL,
	"t":         PortalText,
	// The palette is shared with the panel and always injected: the plain
	// subscription page maps its --bg/--card/... onto these tokens, so it must
	// look the same whether the user centre is enabled or not.
	"uiTokens": func() template.CSS { return template.CSS(uitheme.CSS) },
	"portalStyle": func() template.CSS {
		return template.CSS(portalShellCSS + "\n" + portalServicesCSS + "\n" + portalAppleCSS)
	},
	"portalShellScript":   func() template.JS { return template.JS(portalShellJS) },
	"portalThemeScript":   func() template.JS { return template.JS(portalThemeJS) },
	"portalAccountScript": func() template.JS { return template.JS(portalAccountJS) },
	"portalBindingScript": func() template.JS { return template.JS(portalBindingJS) },
	"portalCDNScript":     func() template.JS { return template.JS(portalCDNScript) }, // static bundled code only
	// String table for the portal's own scripts: static chrome is rendered by
	// the template, but labels built at runtime (view titles, node states,
	// check results) live in JavaScript and used to be Chinese only.
	"portalI18nScript": func(lang string) template.JS { return template.JS(portalJSStrings(lang)) },
}).Parse(`<!doctype html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=1,user-scalable=no"><link rel="icon" type="image/png" href="/favicon.ico?v=600cad3535ba"><link rel="apple-touch-icon" href="/apple-touch-icon.png?v=600cad3535ba">
<meta name="robots" content="noindex"><meta name="referrer" content="no-referrer"><script>{{portalI18nScript .Lang}}</script><script>{{portalThemeScript}}</script>
<title>{{.Title}} · 订阅</title>
<style>
:root{color-scheme:light;--bg:var(--ui-light-bg);--card:var(--ui-light-card);--ink:var(--ui-light-ink);--mute:var(--ui-light-mute);--line:var(--ui-light-line);--pri:var(--ui-light-primary);--up:#7DD3E3;--ok:var(--ui-light-ok);--warn:var(--ui-light-warn);--bad:var(--ui-light-bad);--note:var(--ui-light-note)}
@media (prefers-color-scheme:dark){:root:not([data-mode]){color-scheme:dark;--bg:var(--ui-dark-bg);--card:var(--ui-dark-card);--ink:var(--ui-dark-ink);--mute:var(--ui-dark-mute);--line:var(--ui-dark-line);--pri:var(--ui-dark-primary);--up:#155E6E;--ok:var(--ui-dark-ok);--warn:var(--ui-dark-warn);--bad:var(--ui-dark-bad);--note:var(--ui-dark-note)}}
:root[data-mode="dark"]{color-scheme:dark;--bg:var(--ui-dark-bg);--card:var(--ui-dark-card);--ink:var(--ui-dark-ink);--mute:var(--ui-dark-mute);--line:var(--ui-dark-line);--pri:var(--ui-dark-primary);--up:#155E6E;--ok:var(--ui-dark-ok);--warn:var(--ui-dark-warn);--bad:var(--ui-dark-bad);--note:var(--ui-dark-note)}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--ink);font:14px/1.6 "IBM Plex Sans","Noto Sans SC",system-ui,sans-serif}
main{max-width:600px;margin:0 auto;padding:28px 16px 48px;display:flex;flex-direction:column;gap:14px}
.card{background:var(--card);border:1px solid var(--line);border-radius:12px;padding:18px}
h1{font-size:22px;margin:0}h2{font-size:15px;margin:0 0 10px}
.mute{color:var(--mute);font-size:13px}
.row{display:flex;align-items:center;gap:8px;flex-wrap:wrap}.sp{flex:1}
.st{font-size:12px;padding:2px 8px;border-radius:6px;border:1px solid currentColor}
.st.active{color:var(--ok)}.st.limited,.st.expired,.st.disabled{color:var(--bad)}
.theme-switch{display:inline-flex;align-items:center;gap:4px;padding:4px;border:1px solid var(--line);border-radius:999px;background:var(--bg)}
.theme-switch button{display:inline-flex;align-items:center;justify-content:center;width:32px;height:32px;padding:0;border:0;border-radius:50%;background:transparent;color:var(--mute);cursor:pointer;transition:color .16s ease,background-color .16s ease,box-shadow .16s ease}
.theme-switch button:hover{color:var(--ink)}
.theme-switch button:focus-visible{outline:2px solid var(--pri);outline-offset:2px}
.theme-switch button[aria-pressed="true"]{background:var(--card);color:var(--ink);box-shadow:0 1px 4px color-mix(in srgb,var(--ink) 16%,transparent)}
:root[data-mode="dark"] .theme-switch button[aria-pressed="true"]{background:#636366;color:#fff;box-shadow:0 1px 4px rgba(0,0,0,.35)}
.theme-switch svg{width:16px;height:16px}
.sr-only{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0,0,0,0);white-space:nowrap;border:0}
.bar{height:8px;border-radius:4px;background:var(--line);overflow:hidden;margin-top:8px}.bar>div{height:100%;background:var(--pri)}
.kv{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:8px;margin-top:12px}
.kv div{background:var(--bg);border-radius:8px;padding:8px 10px}.kv b{display:block;font-size:15px}
.usage{margin-top:14px;display:flex;align-items:baseline;gap:2px;flex-wrap:wrap}.usage b{font-size:28px;font-weight:600;letter-spacing:-.01em}.usage .pct{margin-left:auto;font-weight:600;font-size:15px;color:var(--pri)}
.pct.warn{color:var(--warn)}.pct.bad{color:var(--bad)}.bar>div.warn{background:var(--warn)}.bar>div.bad{background:var(--bad)}
.plan{margin-top:12px;border-top:1px solid var(--line);padding-top:10px;display:flex;flex-direction:column;gap:6px}
.plan div{display:flex;justify-content:space-between;gap:12px;font-size:13px}.plan span{color:var(--mute)}.plan b{font-weight:500;text-align:right}.plan b.warn{color:var(--warn)}.plan b.bad{color:var(--bad)}
.note{background:var(--note);border:1px solid var(--line);border-radius:10px;padding:12px 14px;white-space:pre-wrap}
.grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px}
a.btn,button.btn{display:flex;align-items:center;justify-content:center;min-height:44px;border-radius:8px;border:1px solid var(--line);background:var(--card);color:var(--ink);text-decoration:none;font:inherit;font-weight:500;cursor:pointer;padding:0 10px;text-align:center}
a.btn.pri{background:var(--pri);border-color:var(--pri);color:#fff}
button.sm{min-height:32px;font-size:12px;padding:0 10px}
code{font-family:"IBM Plex Mono",ui-monospace,monospace;font-size:12px;word-break:break-all}
img.qr{display:block;margin:0 auto;width:200px;height:200px;background:#fff;border-radius:8px;padding:6px}
svg{display:block;width:100%;height:auto}
.legend{display:flex;gap:14px;font-size:12px;color:var(--mute);margin-top:6px}.legend i{display:inline-block;width:10px;height:10px;border-radius:2px;margin-right:4px;vertical-align:-1px}
.node{border-top:1px solid var(--line);padding:10px 0}.node:first-of-type{border-top:0}
.node-media{display:flex;gap:6px;flex-wrap:wrap;margin-top:8px}.node-media-text{white-space:pre-line;font-size:12px;color:var(--mute);margin:6px 0 0}
.p-media{font-size:10px;font-weight:600;letter-spacing:.02em;padding:2px 6px;border-radius:5px;color:var(--mute);background:var(--bg);white-space:nowrap}.p-media.full{color:var(--ok);background:var(--note)}.p-media.partial,.p-media.error{color:var(--warn);background:color-mix(in srgb,var(--warn) 10%,var(--card))}.p-media.blocked{color:var(--bad);background:color-mix(in srgb,var(--bad) 10%,var(--card))}
details summary{cursor:pointer;list-style:none}details summary::-webkit-details-marker{display:none}
.node-list-toggle{display:flex;align-items:center;gap:10px;min-height:44px}.node-list-toggle h2{margin:0;flex:1}.node-list-toggle:focus-visible{outline:2px solid var(--pri);outline-offset:4px;border-radius:4px}
.node-list-toggle::after{content:"";width:8px;height:8px;border-right:2px solid var(--mute);border-bottom:2px solid var(--mute);transform:rotate(45deg);margin:0 3px 4px}
.node-list[open]>.node-list-toggle::after{transform:rotate(225deg);margin-bottom:-4px}
.node-list .when-open,.node-list[open]>.node-list-toggle .when-closed{display:none}.node-list[open]>.node-list-toggle .when-open{display:inline}
.nw{flex-wrap:nowrap}.nm{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.tag{white-space:nowrap;font-size:11px;padding:1px 6px;border-radius:5px;background:var(--bg);color:var(--mute)}
.who{display:flex;align-items:center;gap:8px;flex-wrap:wrap;font-size:13px;color:var(--mute)}
.carrier{display:inline-flex;align-items:center;gap:4px}.carrier select{font:inherit;padding:3px 6px;border-radius:8px;border:1px solid var(--line,#ccc);background:transparent;color:inherit}
#cdn-preferences [hidden]{display:none!important}#cdn-preferences button:disabled{opacity:.5;cursor:default}#cdn-save{background:var(--pri);border-color:var(--pri);color:#fff}.cdn-intro{margin-top:12px}.cdn-controls{display:grid;grid-template-columns:minmax(0,1fr) minmax(110px,.45fr);gap:12px;margin:16px 0}.cdn-input{display:block;width:100%;min-width:0;padding:10px;margin:6px 0;background:var(--card);color:var(--ink);border:1px solid var(--line);border-radius:8px;font:inherit}.cdn-input:focus{outline:2px solid var(--pri);outline-offset:1px}.cdn-input:disabled{opacity:.6}select.cdn-input{-webkit-appearance:none;appearance:none;max-width:100%;overflow:hidden;text-overflow:ellipsis;padding-right:34px;background-image:url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='12' height='12' viewBox='0 0 24 24' fill='none' stroke='%2364748B' stroke-width='2' stroke-linecap='round' stroke-linejoin='round'%3E%3Cpath d='m6 9 6 6 6-6'/%3E%3C/svg%3E");background-repeat:no-repeat;background-position:right 12px center;background-size:12px}.cdn-controls label{min-width:0}.cdn-section{border-top:1px solid var(--line);padding-top:16px;margin-top:18px}.cdn-section h2{margin:0}.cdn-section .row{gap:8px}.cdn-add-row{display:flex;gap:8px;align-items:center}.cdn-add-row input{flex:1}.cdn-add-row button{flex-shrink:0}.cdn-bulk{margin:12px 0}.cdn-bulk summary{cursor:pointer;margin-bottom:8px}.cdn-summary{display:flex;gap:6px;flex-wrap:wrap;margin-top:12px}.cdn-item{border:1px solid var(--line);border-radius:8px;padding:12px;margin:10px 0;min-width:0}.cdn-item-address{display:block;font-family:ui-monospace,monospace;font-size:13px;overflow-wrap:anywhere}.cdn-item .row{margin-top:8px}.cdn-item p{margin:6px 0;overflow-wrap:anywhere}.cdn-item .st{font-size:11px}.cdn-item .bad{color:var(--bad)}.cdn-item .ok{color:var(--ok)}#cdn-command{font-family:ui-monospace,monospace;font-size:12px}#cdn-preferences-error{margin-top:14px;color:var(--bad)}@media(max-width:420px){.cdn-controls{grid-template-columns:minmax(0,1fr)}.cdn-add-row{flex-wrap:wrap}.cdn-add-row input{flex-basis:100%}}
/* Subscription links stay readable and easy to use on phones. */
main:not(.p-main){max-width:760px;padding:clamp(20px,5vw,42px) 16px calc(36px + env(safe-area-inset-bottom,0px));gap:16px}
main:not(.p-main) .card{padding:clamp(18px,3vw,26px);border-radius:var(--ui-radius-card,16px);border-color:color-mix(in srgb,var(--line) 86%,transparent);box-shadow:0 10px 32px color-mix(in srgb,var(--ink) 5%,transparent)}
main:not(.p-main) h1{font-size:clamp(22px,4vw,28px);letter-spacing:-.035em}
main:not(.p-main) .usage{margin-top:20px;gap:4px}
main:not(.p-main) .usage b{font-size:clamp(26px,6vw,34px);letter-spacing:-.035em}
main:not(.p-main) .kv{gap:10px;margin-top:18px}
main:not(.p-main) .kv div{padding:12px;border:1px solid var(--line);border-radius:10px}
main:not(.p-main) .kv b{margin-top:4px;font-size:16px;overflow-wrap:anywhere}
main:not(.p-main) .plan{gap:0;margin-top:16px;padding-top:14px}
main:not(.p-main) .plan div{align-items:flex-start;padding:10px 0;border-bottom:1px solid var(--line)}
main:not(.p-main) .plan div:last-child{border-bottom:0}
main:not(.p-main) :is(a.btn,button.btn){min-height:48px;border-radius:var(--ui-radius-control,10px);transition:transform .16s ease,border-color .16s ease,background-color .16s ease}
main:not(.p-main) :is(a.btn,button.btn):not(:disabled):hover{transform:translateY(-1px);border-color:var(--pri)}
main:not(.p-main) code{display:block;min-width:0;padding:10px 12px;border:1px solid var(--line);border-radius:9px;background:var(--bg);line-height:1.6}
main:not(.p-main) .qr{border:1px solid var(--line);box-shadow:0 5px 18px #0000000a}
@media(max-width:560px){main:not(.p-main){padding:18px 13px calc(28px + env(safe-area-inset-bottom,0px));gap:12px}main:not(.p-main) .card{padding:17px;border-radius:14px}main:not(.p-main) .kv{grid-template-columns:repeat(2,minmax(0,1fr));gap:8px}main:not(.p-main) .kv div:first-child{grid-column:1/-1}main:not(.p-main) .plan div{gap:10px}main:not(.p-main) .plan span{flex:0 0 34%}main:not(.p-main) .plan b{flex:1;min-width:0}main:not(.p-main) .row:has(>code){align-items:stretch}main:not(.p-main) .row:has(>code) code{flex-basis:100%}main:not(.p-main) .who{gap:8px}main:not(.p-main) .cdn-controls{grid-template-columns:minmax(0,1fr)}}
</style><style>{{uiTokens}}</style>{{if .Portal}}<style>{{portalStyle}}</style>{{end}}</head><body>{{if .Portal}}{{template "portal" .}}{{else}}<main>
{{if .Portal}}<div class="who"><span>👤 已通过 {{.LoginVia}} 登录{{if .Email}} · {{.Email}}{{end}}</span><span class="sp"></span>{{if .MailBind}}<button class="btn sm" type="button" data-portal="email">{{if .Email}}更换邮箱{{else}}绑定邮箱{{end}}</button>{{end}}{{if .Rename}}<button class="btn sm" type="button" data-portal="rename">修改用户名</button>{{end}}{{if .RegionPick}}<label class="carrier">地区 <select data-portal-region><option value="">自动</option>{{range .CDNRegions}}<option value="{{.Code}}"{{if eq $.Region .Code}} selected{{end}}>{{.Name}}</option>{{end}}</select></label>{{end}}{{if .CarrierPick}}<label class="carrier" title="CDN 优选 IP 按所选运营商的测速结果下发">运营商 <select data-portal-carrier><option value=""{{if eq .Carrier ""}} selected{{end}}>自动</option><option value="ct"{{if eq .Carrier "ct"}} selected{{end}}>电信</option><option value="cu"{{if eq .Carrier "cu"}} selected{{end}}>联通</option><option value="cm"{{if eq .Carrier "cm"}} selected{{end}}>移动</option></select></label>{{end}}<button class="btn sm" type="button" data-portal="reset">重置订阅链接</button><button class="btn sm" type="button" data-portal="logout">退出</button></div>{{end}}
{{template "portal-cdn" .}}
{{if .Announce}}<section class="note" role="note">📢 {{.Announce}}</section>{{end}}
<section class="card">
<div class="row"><h1>{{.Title}}</h1><span class="sp"></span><div class="theme-switch" role="group" aria-label="{{t .Lang "appearance"}}" data-theme-switch><button type="button" data-theme-mode="light" aria-pressed="false" title="{{t .Lang "lightMode"}}"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/></svg><span class="sr-only">{{t .Lang "lightMode"}}</span></button><button type="button" data-theme-mode="dark" aria-pressed="false" title="{{t .Lang "darkMode"}}"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/></svg><span class="sr-only">{{t .Lang "darkMode"}}</span></button><button type="button" data-theme-mode="system" aria-pressed="true" title="{{t .Lang "systemMode"}}"><svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="20" height="14" x="2" y="3" rx="2"/><line x1="8" x2="16" y1="21" y2="21"/><line x1="12" x2="12" y1="17" y2="21"/></svg><span class="sr-only">{{t .Lang "systemMode"}}</span></button></div>{{if .Status}}<span class="st {{.Status}}">{{.StatusLabel}}</span>{{end}}</div>
{{if .Username}}<div class="mute">{{.Username}}</div>{{end}}
<div class="usage"><b>{{bytes .Used}}</b><span class="mute"> / {{if .Total}}{{bytes .Total}}{{else}}不限流量{{end}}</span>{{if .Total}}<span class="pct {{.Level}}">{{.Percent}}%</span>{{end}}</div>
{{if .Total}}<div class="bar" role="progressbar" aria-valuenow="{{.Percent}}" aria-valuemin="0" aria-valuemax="100"><div class="{{.Level}}" style="width:{{.Percent}}%"></div></div>{{end}}
<div class="kv">
<div><span class="mute">剩余流量</span><b>{{if .Total}}{{bytes .Left}}{{else}}不限{{end}}</b></div>
<div><span class="mute">上传</span><b>{{bytes .Upload}}</b></div>
<div><span class="mute">下载</span><b>{{bytes .Download}}</b></div>
</div>
<div class="plan">
<div><span>📦 套餐</span><b>{{if .PlanName}}{{.PlanName}} · {{end}}{{if .Total}}{{bytes .Total}}{{else}}不限流量{{end}}</b></div>
<div><span>⏳ 到期</span><b class="{{.ExpireLevel}}">{{.ExpiryText}}</b></div>
{{if .Expire}}<div><span>🕒 到期时间</span><b>{{.Expire}}</b></div>{{end}}
{{if .PlanNext}}<div><span>⤵️ 到期后</span><b>转为 {{.PlanNext}}</b></div>{{end}}
{{if .ResetNote}}<div><span>♻️ 流量重置</span><b>{{.ResetNote}}</b></div>{{end}}
{{if .SpeedNote}}<div><span>🚀 限速</span><b>{{.SpeedNote}}</b></div>{{end}}
{{range .NodeQuotas}}<div><span>📍 {{.Node}}</span><b{{if .Bad}} class="bad"{{end}}>{{.Text}}</b></div>{{end}}
</div>
</section>
{{if .Chart}}<section class="card"><h2>近 {{.ChartDays}} 天流量</h2>{{.Chart}}
<div class="legend"><span><i style="background:var(--pri)"></i>下载</span><span><i style="background:var(--up)"></i>上传</span><span class="sp"></span><span>峰值 {{bytes .ChartMax}}</span></div></section>{{end}}
<section class="card"><img class="qr" src="{{.QR}}" alt="订阅二维码"><p class="mute" style="text-align:center;margin:8px 0">用客户端扫码导入，或复制链接</p>
<div class="row"><code style="flex:1">{{.URL}}</code><button class="btn sm" type="button" data-copy="{{.URL}}">复制</button></div></section>
<section class="card"><h2>一键导入</h2><div class="grid">
{{range .Clients}}<a class="btn{{if .Pri}} pri{{end}}" href="{{.Href}}">{{.Name}}</a>{{end}}
</div><p class="mute" style="margin:10px 0 0">按钮无反应时，复制上方链接到客户端手动添加订阅。</p></section>
{{if .Links}}<details class="card node-list"><summary class="node-list-toggle"><h2>节点（{{len .Links}}）</h2><span class="mute when-closed">展开</span><span class="mute when-open">收起</span></summary>
{{range .Links}}<div class="node"><details><summary class="row nw"><span class="nm" title="{{.Name}}">{{flagText .Name}}</span><span class="tag">{{.Protocol}}</span><button class="btn sm" type="button" data-copy="{{.Link}}">复制</button></summary>
{{if .Media}}<div class="node-media">{{range .Media}}<span class="p-media {{.Status}}">{{.Short}}{{if .Region}} {{.Region}}{{end}}</span>{{end}}</div><p class="node-media-text">{{.MediaText}}</p>{{end}}{{if .QR}}<img class="qr" style="margin-top:10px" src="{{.QR}}" alt="{{.Name}} 二维码">{{end}}</details></div>{{end}}
</details>{{end}}
{{if and .Portal .Extras}}<section class="card"><h2>更多服务</h2><div class="grid">
{{range .Extras}}<a class="btn" href="{{.URL}}"{{if .External}} target="_blank" rel="noopener"{{end}}>{{.Title}}</a>{{end}}
</div></section>{{end}}
{{if or .SupportURL .BotURL .AccountBindURL}}<section class="card"><div class="grid">
{{if .AccountBindURL}}<a class="btn" href="{{.AccountBindURL}}">关联已有账号</a>{{end}}
{{if .BotURL}}<a class="btn" href="{{.BotURL}}">Telegram 机器人绑定</a>{{end}}
{{if .SupportURL}}<a class="btn" href="{{.SupportURL}}">联系客服</a>{{end}}
</div></section>{{end}}
</main>{{end}}
<script>
function legacyCopy(t){var a=document.createElement('textarea');a.value=t;a.setAttribute('readonly','');a.style.position='fixed';a.style.top='-1000px';a.style.opacity='0';document.body.appendChild(a);a.select();a.setSelectionRange(0,t.length);var ok=false;try{ok=document.execCommand('copy')}catch(x){}document.body.removeChild(a);return ok}
function copyText(t){if(navigator.clipboard&&window.isSecureContext){return navigator.clipboard.writeText(t).catch(function(){if(!legacyCopy(t))throw 0})}return legacyCopy(t)?Promise.resolve():Promise.reject()}
document.addEventListener('click',function(e){var b=e.target.closest('[data-copy]');if(!b)return;e.preventDefault();var t=b.getAttribute('data-copy'),l=b.textContent;
copyText(t).then(function(){b.textContent='已复制';setTimeout(function(){b.textContent=l},1500)},function(){prompt('复制以下内容',t)})});
{{if .Portal}}function pj(p,o){return fetch('/u/'+p,{method:'POST',headers:{'X-Polaris-Portal':'1','Content-Type':'application/json'},body:JSON.stringify(o),credentials:'same-origin'}).then(function(r){return r.json().catch(function(){return {}}).then(function(j){if(!r.ok)throw new Error(j.error||'操作失败');return j})})}
{{portalCDNScript}}
function portalMail(b){if(window.portalEmailBinding)window.portalEmailBinding(b)}
document.addEventListener('change',function(e){var s=e.target.closest('[data-portal-region]');if(!s)return;s.disabled=true;pj('region',{region:s.value}).then(function(){location.reload()}).catch(function(e){s.disabled=false;alert(e.message)})});
document.addEventListener('change',function(e){var s=e.target.closest('[data-portal-carrier]');if(!s)return;s.disabled=true;
fetch('/u/carrier',{method:'POST',headers:{'X-Polaris-Portal':'1','Content-Type':'application/json'},body:JSON.stringify({carrier:s.value}),credentials:'same-origin'}).then(function(r){return r.json().catch(function(){return {}}).then(function(j){if(!r.ok)throw new Error(j.error||'');location.reload()})}).catch(function(e){s.disabled=false;alert(e.message||'操作失败，请刷新后重试')})});
document.addEventListener('click',function(e){var b=e.target.closest('[data-portal]');if(!b)return;var a=b.getAttribute('data-portal');
if(a==='email'){portalMail(b);return}
if(a==='reset'&&!confirm('重置后旧订阅链接和已导入的节点立即失效，所有客户端都需要重新导入。确定重置？'))return;
var body=null;if(a==='rename'){var n=prompt('新用户名（3–32 位字母、数字或 _ . -，7 天内只能改一次；订阅链接不受影响）',{{.Username}});if(n===null||!n.trim())return;body=JSON.stringify({username:n.trim()})}
b.disabled=true;
fetch('/u/'+a,{method:'POST',headers:{'X-Polaris-Portal':'1','Content-Type':'application/json'},body:body,credentials:'same-origin'}).then(function(r){return r.json().catch(function(){return {}}).then(function(j){if(!r.ok)throw new Error(j.error||'');if(a==='logout')location.replace('/u/login');else location.reload()})}).catch(function(e){b.disabled=false;alert(e.message||'操作失败，请刷新后重试')})});{{end}}
{{if .Portal}}{{portalShellScript}}{{end}}
</script></body></html>`))

func init() {
	template.Must(pageTpl.Parse(portalLayoutHTML))
	template.Must(pageTpl.Parse(portalCDNHTML))
	template.Must(pageTpl.Parse(portalShellHTML))
}

type pageClient struct {
	Name string
	Href template.URL
	Pri  bool
}

type pageLink struct {
	PageLink
	QR template.URL
}

var statusLabel = map[string]string{"active": "正常", "limited": "流量已用尽", "expired": "已到期", "disabled": "已停用"}

// RenderPage renders the browser info page with usage, QR codes and import buttons.
func RenderPage(info Info) ([]byte, error) {
	png, err := qrcode.Encode(info.URL, qrcode.Medium, 400)
	if err != nil {
		return nil, err
	}
	used := info.Upload + info.Download
	pct := 0
	left := int64(0)
	if info.Total > 0 {
		pct = int(used * 100 / info.Total)
		if pct > 100 {
			pct = 100
		}
		if left = info.Total - used; left < 0 {
			left = 0
		}
	}
	exp, expLevel := "", ""
	if info.Expire != nil {
		exp = info.Expire.Local().Format("2006-01-02 15:04")
		switch d := time.Until(*info.Expire); {
		case d <= 0:
			expLevel = "bad"
		case d < 7*24*time.Hour:
			expLevel = "warn"
		}
	}
	level := ""
	switch {
	case pct >= 95:
		level = "bad"
	case pct >= 80:
		level = "warn"
	}
	links := make([]pageLink, 0, len(info.Links))
	for i, l := range info.Links {
		pl := pageLink{PageLink: l}
		if i < 80 { // keep the page light for huge lists
			if q, err := qrcode.Encode(l.Link, qrcode.Low, 320); err == nil {
				pl.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(q))
			}
		}
		links = append(links, pl)
	}
	chart, max := dailyChart(info.Daily)
	// Unprovisioned email accounts have an immediate expiry and zero quota;
	// zero must not read as an unlimited, permanently valid subscription.
	awaitingPlan := info.Portal && info.Status == "expired" && used == 0 && info.Total == 0 && info.ExpireAfterDays <= 0 && info.PlanName == ""
	label, expiryText := statusLabel[info.Status], ExpiryLeft(info)
	if awaitingPlan {
		label, expiryText = "待开通", "尚未开通"
		exp = ""
	}
	lang := PortalLocale(info.Lang)
	data := map[string]any{
		"PortalActive": "overview", "PortalPageTitle": PortalText(lang, "overview"), "Lang": lang,
		"Title": info.Title, "Username": info.Username, "Used": used, "Upload": info.Upload, "Download": info.Download,
		"Total": info.Total, "Left": left, "Percent": pct, "Expire": exp, "ExpiryText": expiryText, "ExpireLevel": expLevel, "Level": level, "URL": info.URL,
		"Status": info.Status, "StatusLabel": label, "AwaitingPlan": awaitingPlan, "Announce": info.Announce, "ResetNote": info.ResetNote, "PlanName": info.PlanName, "PlanNext": info.PlanNext, "SpeedNote": info.SpeedNote,
		"SupportURL": safeURL(info.SupportURL), "BotURL": safeURL(info.BotURL), "AccountBindURL": safeURL(info.AccountBindURL), "TelegramBound": info.TelegramBound, "TelegramBind": info.TelegramBind, "Portal": info.Portal, "Rename": info.Portal && info.Rename, "CarrierPick": info.Portal && info.CarrierPick, "Carrier": info.Carrier, "RegionPick": info.Portal && info.RegionPick, "Region": info.Region, "CDNManage": info.Portal && info.CDNManage, "CDNChoices": info.CDNChoices, "CDNRegions": info.CDNRegions, "CDNNetwork": info.CDNNetwork,
		"PortalShopURL": pageURL(info.PortalShopURL), "PortalTicketsURL": pageURL(info.PortalTicketsURL), "PortalAIURL": pageURL(info.PortalAIURL), "PortalMyNodesURL": pageURL(info.PortalMyNodesURL), "PortalForwardsURL": pageURL(info.PortalForwardsURL), "PortalSharesURL": pageURL(info.PortalSharesURL), "PortalGameURL": pageURL(info.PortalGameURL), "PortalVPNURL": pageURL(info.PortalVPNURL), "PortalClientURL": pageURL(info.PortalClientURL), "PortalOrders": info.PortalOrders, "PortalOrdersMore": info.PortalOrdersMore,
		"LoginVia": orDefault(info.LoginVia, "Telegram"), "MailBind": info.Portal && info.MailBind, "Email": info.Email, "PasswordSet": info.Portal && info.PasswordSet, "GitHubBound": info.Portal && info.GitHubBound, "GitHubLogin": info.GitHubLogin, "GitHubBind": info.Portal && info.GitHubBind, "PasskeyCount": info.PasskeyCount, "PasskeyBind": info.Portal && info.PasskeyBind, "SSOBindings": info.SSOBindings, "SSOUserLogin": info.Portal && info.SSOUserLogin, "NodeQuotas": info.NodeQuotas, "Extras": extraLinks(info.Extras),
		"QR":      template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)),
		"Clients": clientLinks(info), "Links": links, "Chart": chart, "ChartMax": max, "ChartDays": len(info.Daily),
	}
	var buf bytes.Buffer
	if err := pageTpl.Execute(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// safeURL only lets http(s) and tg links through.
type extraLink struct {
	Title    string
	URL      template.URL
	External bool // opens in a new tab
}

func extraLinks(in []ExtraLink) []extraLink {
	var out []extraLink
	for _, l := range in {
		u := pageURL(l.URL)
		if u != "" && l.Title != "" {
			out = append(out, extraLink{l.Title, u, !strings.HasPrefix(string(u), "/")})
		}
	}
	return out
}

func pageURL(raw string) template.URL {
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") && !strings.ContainsAny(raw, "\\ \r\n\t") {
		return template.URL(raw)
	}
	return safeURL(raw)
}

func safeURL(s string) template.URL {
	if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "tg://") {
		return template.URL(s)
	}
	return ""
}

func withFormat(u, f string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + "format=" + f
}

// clientLinks builds one-tap import deep links for common clients.
func clientLinks(info Info) []pageClient {
	q := url.QueryEscape
	name := q(info.Title)
	clash := withFormat(info.URL, "clash")
	sb := withFormat(info.URL, "singbox")
	links := info.URL
	return []pageClient{
		{"Clash Verge / mihomo", template.URL("clash://install-config?url=" + q(clash) + "&name=" + name), true},
		{"sing-box (SFA / SFI)", template.URL("sing-box://import-remote-profile?url=" + q(sb) + "#" + url.PathEscape(info.Title)), false},
		{"Shadowrocket", template.URL("shadowrocket://add/sub://" + base64.RawURLEncoding.EncodeToString([]byte(links)) + "?remark=" + name), false},
		{"Stash", template.URL("stash://install-config?url=" + q(clash) + "&name=" + name), false},
		{"Hiddify", template.URL("hiddify://import/" + links + "#" + url.PathEscape(info.Title)), false},
		{"Happ", template.URL("happ://add/" + links), false},
		{"v2rayNG", template.URL("v2rayng://install-config?url=" + q(links)), false},
		{"Streisand", template.URL("streisand://import/" + links + "#" + url.PathEscape(info.Title)), false},
		{"Surge", template.URL("surge:///install-config?url=" + q(withFormat(info.URL, "surge"))), false},
		{"Loon", template.URL("loon://import?sub=" + q(withFormat(info.URL, "loon"))), false},
		{"Quantumult X", template.URL("quantumult-x:///add-resource?remote-resource=" + q(`{"server_remote":["`+withFormat(info.URL, "quanx")+`, tag=`+info.Title+`"]}`)), false},
		{"Karing", template.URL("karing://install-config?url=" + q(links) + "&name=" + name), false},
	}
}

// dailyChart draws stacked up/down bars as inline SVG (no JS, works in any theme).
func dailyChart(days []DayUsage) (template.HTML, int64) {
	if len(days) == 0 {
		return "", 0
	}
	var max int64
	var sum int64
	for _, d := range days {
		if t := d.Up + d.Down; t > max {
			max = t
		}
		sum += d.Up + d.Down
	}
	if sum == 0 {
		return "", 0
	}
	const w, h, pad = 560.0, 140.0, 18.0
	bw := w / float64(len(days))
	var b strings.Builder
	fmt.Fprintf(&b, `<svg viewBox="0 0 %.0f %.0f" role="img" aria-label="每日流量柱状图">`, w, h+pad)
	for i, d := range days {
		x := float64(i)*bw + bw*0.15
		total := float64(d.Up + d.Down)
		th := total / float64(max) * h
		uh := float64(d.Up) / float64(max) * h
		fmt.Fprintf(&b, `<g><title>%s 下载 %s · 上传 %s</title>`, d.Day.Format("01-02"), HumanBytes(d.Down), HumanBytes(d.Up))
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="2" style="fill:var(--pri)"/>`, x, h-th, bw*0.7, th-uh)
		fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="2" style="fill:var(--up)"/></g>`, x, h-uh, bw*0.7, uh)
		if i == 0 || i == len(days)-1 || (len(days) > 10 && i == len(days)/2) {
			anchor := "middle"
			if i == 0 {
				anchor = "start"
			} else if i == len(days)-1 {
				anchor = "end"
			}
			tx := x + bw*0.35
			if anchor == "start" {
				tx = x
			} else if anchor == "end" {
				tx = x + bw*0.7
			}
			fmt.Fprintf(&b, `<text x="%.1f" y="%.0f" font-size="11" style="fill:var(--mute)" text-anchor="%s">%s</text>`, tx, h+pad-3, anchor, d.Day.Format("01-02"))
		}
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String()), max
}

// HumanBytes formats a byte count.
//
// Units read like the panel ("1.5 GB", "70 GB", "512 MB"): 1024-based, at
// most three significant digits, trailing zeros dropped.
func HumanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", max(n, 0))
	}
	v, exp := float64(n), -1
	for v >= 1024 && exp < 5 {
		v /= 1024
		exp++
	}
	prec := 2
	switch {
	case v >= 100:
		prec = 0
	case v >= 10:
		prec = 1
	}
	s := strconv.FormatFloat(v, 'f', prec, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s + " " + string("KMGTPE"[exp]) + "B"
}
