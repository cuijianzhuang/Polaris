"""Conservative PR test selection. Releases, unknown files and shared code run all.

Two outputs are path-gated even on broad changes, because their cost
is high and their surface is narrow; both still run in full on
releases (any non-PR event) and the browser suites also run nightly:
- protocols: the mihomo/sing-box/Snell suites rebuild third-party
  cores from source. They only bear on core/agent changes and on
  files named for a protocol core.
- heavy_browser: the full-page browser tours (every admin page,
  websites, personal-CDN reliability). They only bear on web and
  portal-template changes; backend-only PRs skip them per-PR.
"""
import json, os, re, subprocess
from pathlib import Path

SUITES = {
 'settings':'probe-refresh-ui-smoke.py appearance-ui-smoke.py license-method-ui-smoke.py ui-details-ui-smoke.py settings-workflow-smoke.py restore-drill-ui-smoke.py admin-roles-ui-smoke.py',
 'settings-state':'settings-state-ui-smoke.py mobile-layout-ui-smoke.py drafts-refresh-ui-smoke.py',
 'cdn-addresses':'cdn-address-tools-ui-smoke.py cdn-schedule-ui-smoke.py cdn-domains-ui-smoke.py cdn-check-ports-ui-smoke.py',
 'cdn-tunnels':'cdn-tunnel-ui-smoke.py cdn-tunnel-agent-ui-smoke.py cdn-tunnel-remote-ui-smoke.py cdn-scheme-ui-smoke.py',
 'nodes-users':'rollout-result-ui-smoke.py nodes-browser-ui-smoke.py user-online-ui-smoke.py user-state-ui-smoke.py relay-endpoint-ui-smoke.py proxy-chain-ui-smoke.py account-navigation-ui-smoke.py traffic-meter-ui-smoke.py',
}

PROTO_PREFIXES=('internal/core/','internal/agent/')
PROTO_WORDS=('snell','singbox','mihomo','xray')
def _proto_hit(paths):
    return any(p.startswith(PROTO_PREFIXES) or any(w in p.lower() for w in PROTO_WORDS) for p in paths)
def _heavy_hit(paths):
    return any(p.startswith(('web/','internal/sub/')) for p in paths)

def select(paths, event='pull_request'):
    flags=dict.fromkeys(['go','postgres','redis','pro','protocols','web','portal','full'],False)
    suites=set()
    heavy=False
    def full():
        return {**dict.fromkeys(flags,True),'matrix':{'include':[{'suite':s,'scripts':scripts} for s,scripts in SUITES.items()]},'browser':True,'heavy_browser':True}
    if event!='pull_request' or not paths:return full()
    for path in paths:
        if path.startswith('docs/') or path.endswith('.md') or path in {'.gitignore','LICENSE'}:continue
        if path.startswith('web/scripts/') and path.endswith('.py'):
            matches={suite for suite,scripts in SUITES.items() if Path(path).name in scripts.split()}
            if not matches:return full()
            suites.update(matches);flags['web']=True;continue
        if path.startswith('web/src/pages/') and path.endswith(('.tsx','.css')):
            heavy=True
            name=Path(path).name
            # The real-backend browser job (passkeys) opens every admin page;
            # since the Vite-mock suites left CI it is the page change guard.
            flags['web']=True;flags['portal']=True
            if name in {'Nodes.tsx','Cores.tsx','Users.tsx','Stats.tsx','Costs.tsx'}:suites.update(['nodes-users','settings-state']);continue
            if name in {'Chains.tsx','Inbounds.tsx','Forwards.tsx'}:suites.update(['cdn-addresses','cdn-tunnels','nodes-users']);continue
            if name in {'Settings.tsx','Telegram.tsx','SubTemplates.tsx'} or '/settings/' in path:
                suites.update(['settings','settings-state']);flags['portal']=True;continue
        # Generated protocol files, Go, dependencies, shared UI, workflows and
        # unmapped paths are deliberately broad. Renames/deletions count too.
        # Only the two narrow-surface outputs above stay path-gated.
        result=full()
        result['protocols']=_proto_hit(paths)
        result['heavy_browser']=_heavy_hit(paths)
        return result
    return {**flags,'matrix':{'include':[{'suite':s,'scripts':SUITES[s]} for s in SUITES if s in suites]},'browser':bool(suites),'heavy_browser':heavy}

def main():
    event=os.environ.get('CI_SCOPE_EVENT','workflow_call')
    base=os.environ.get('CI_SCOPE_BASE','')
    paths=[]
    if event=='pull_request':
        try:
            if not re.fullmatch(r'[0-9a-f]{40}',base):raise ValueError('missing base')
            paths=subprocess.check_output(['git','diff','--name-only','-z',base,'HEAD']).decode().rstrip('\0').split('\0')
        except (ValueError,subprocess.CalledProcessError,UnicodeError):event='full-fallback'
    result=select(paths,event)
    with open(os.environ['GITHUB_OUTPUT'],'a') as output:
        for key,value in result.items():output.write(key+'='+json.dumps(value,separators=(',',':'))+'\n')
    print('Selected checks:',json.dumps(result,ensure_ascii=False))
if __name__=='__main__':main()
