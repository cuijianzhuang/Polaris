# Browser regression for the game-acceleration admin UI (batch 6). Uses
# mocked API responses; the metering itself is covered by Go tests.
# Prerequisites: Python playwright and Chromium. Start Vite separately, then:
#   POLARIS_WEB_TEST_URL=http://127.0.0.1:5187 python3 web/scripts/game-ui-smoke.py
import ast, copy, json
from pathlib import Path
source=Path(__file__).with_name('operations-ui-smoke.py').read_text()
tree=ast.parse(source)
exec(compile(ast.Module(body=[n for n in tree.body if not isinstance(n,ast.With)],type_ignores=[]),str(Path(__file__).with_name('operations-ui-smoke.py')),'exec'))

GB=1024**3
node['agentFeatures']=['game-time-v1']
hy2=dict(copy.deepcopy(ib),id='i2',tag='hy2-game',protocol=dict(type='hysteria2'))
pubg=dict(key='pubg',name='PUBG · 亚洲服',processes=['TslGame.exe'],domains=['pubg.com'],cidrs=[])
catalog=dict(builtin=[pubg],custom=[])
user=dict(id='u1',uuid='12345678-1234-1234-1234-123456789012',avatarURL='',username='Gamer',email='g@example.com',used=0,quota=0,devices=0,deviceLimit=0,expireAt='',disabled=False,level=0,groups=[],groupIds=[],nodeIds=[],planId='',game_billing_mode='traffic',game_traffic=100*GB,game_used=5*GB,game_source='grant',game_reset_day=1,game_devices=0,game_services=[],game_unlimited=False,game_capped=False,game_time_limit_sec=0,game_time_used_sec=0)
usage=dict(trafficDays=[dict(day='2026-12-11',nodeId='n1',nodeName='Hong Kong',up=1*GB,down=2*GB)],sessions=[dict(id=9,nodeId='n1',nodeName='Hong Kong',startedAt='2026-12-12T02:00:00Z',endedAt='2026-12-12T02:30:00Z',reportedSec=1800,creditedSec=1800,billedMin=30,peakConns=3,state='closed',closeReason='disconnect')],openSessions=1)

class GameFixture(Fixture):
 def __init__(self):
  super().__init__(); self.gameview=dict(nodeId='n1',enabled=False,inboundId='',lineType='',services=[],disabled=False,catalog=[pubg])
 def route(self,route):
  req=route.request; path=urlparse(req.url).path.removeprefix('/api/v1')
  if path=='/nodes/n1/game':
   if req.method=='PUT':
    body=req.post_data_json; self.writes.append((req.method,path,body,req.headers)); self.gameview.update(body)
   route.fulfill(status=200,content_type='application/json',body=json.dumps(self.gameview)); return
  if path=='/game/catalog': route.fulfill(status=200,content_type='application/json',body=json.dumps(catalog)); return
  if path in ['/nodes/unlocks','/nodes/media-checks']: route.fulfill(status=200,content_type='application/json',body=json.dumps(dict(nodes={}))); return
  if path=='/nodes/n1/unlock': route.fulfill(status=200,content_type='application/json',body=json.dumps(dict(enabled=False,serviceEnabled=False,backend=False,consumerOf='',dnsPort=1053,egressHttpsPort=0,egressHttpPort=0,consumerRoutes={},consumerModes={},services=[],backends=[],templates={},listVersion=1,domainCount=0,agentSupported=False))); return
  if path=='/inbounds': route.fulfill(status=200,content_type='application/json',body=json.dumps([ib,hy2])); return
  if path=='/users': route.fulfill(status=200,content_type='application/json',body=json.dumps(dict(items=[user],total=1))); return
  if path=='/users/u1/game-usage': route.fulfill(status=200,content_type='application/json',body=json.dumps(usage)); return
  if path in ['/users/u1/reset-game-usage','/users/u1/reset-game-token']:
   self.writes.append((req.method,path,None,req.headers)); route.fulfill(status=200,content_type='application/json',body='{}'); return
  return super().route(route)

def gpage(browser,path,width=1440):
 f=GameFixture(); page=browser.new_page(viewport=dict(width=width,height=1000),locale='zh-CN',timezone_id='Asia/Shanghai')
 page.set_default_timeout(10000)
 page.add_init_script("localStorage.setItem('polaris.token','fixture');localStorage.setItem('polaris.lang','zh');localStorage.setItem('polaris.refresh','0')")
 page.route('**/api/v1/**',f.route)
 errors=[]; page.on('pageerror',lambda e:errors.append(str(e)))
 page.goto(BASE_URL+path)
 return page,f,errors

with sync_playwright() as p:
 browser=p.chromium.launch(executable_path=CHROMIUM,headless=True,args=['--no-sandbox','--disable-dev-shm-usage'])
 for width in [390,1440]:
  # Node game card: enable, pick the Hy2 inbound, capability badge, save.
  page,f,errors=gpage(browser,'/nodes',width)
  expect(page.get_by_role('switch',name='设为游戏节点',exact=True)).to_be_visible()
  expect(page.get_by_text('支持计时计费',exact=True)).to_be_visible()
  page.get_by_role('switch',name='设为游戏节点',exact=True).click()
  page.get_by_label('游戏入站',exact=True).select_option('i2')
  card=page.locator('section.card').filter(has=page.get_by_role('heading',name='游戏加速',exact=True))
  card.get_by_role('button',name='保存',exact=True).click()
  expect(page.get_by_text('已保存，配置将下发到节点',exact=True)).to_be_visible()
  saved=f.last('/nodes/n1/game')[2]; assert saved==dict(enabled=True,lineType='',inboundId='i2',services=[],disabled=False),saved
  no_overflow(page); page.screenshot(path=str(OUT/f'game-node-{width}.png')); assert not errors,errors; page.close()
  print(width,'node game card enable, inbound pick, game-time-v1 badge and save OK',flush=True)

  # Plan editor: game field group shows only the traffic quota in traffic mode.
  page,f,errors=gpage(browser,'/plans',width)
  page.get_by_role('button',name='+ 新建套餐',exact=True).click()
  dialog=page.get_by_role('dialog'); expect(dialog).to_be_visible()
  dialog.locator('.field').filter(has=page.get_by_text('名称',exact=True)).first.locator('input').fill('Game Plan')
  dialog.get_by_role('button',name='按流量').click()
  expect(dialog.get_by_label('每周期游戏流量 (GB)',exact=True)).to_be_visible()
  expect(dialog.get_by_label('每周期游戏时长（小时）',exact=True)).to_have_count(0)
  dialog.get_by_label('每周期游戏流量 (GB)',exact=True).fill('50')
  dialog.get_by_role('button',name='保存',exact=True).click()
  expect(page.get_by_role('dialog')).to_have_count(0)
  body=f.last('/plans')[2]; assert body['game_billing_mode']=='traffic' and body['game_traffic']==50*GB,body
  no_overflow(page); assert not errors,errors; page.close()
  print(width,'plan game fields mode switch and save body OK',flush=True)

  # User drawer: grant section, dual-meter usage detail, reset usage.
  page,f,errors=gpage(browser,'/users',width)
  expect(page.get_by_text('直授游戏')).to_be_visible()
  page.get_by_role('button',name='编辑',exact=True).click()
  expect(page.get_by_text('本周期已用游戏流量')).to_be_visible()
  page.get_by_text('游戏用量明细（近 30 天流量 · 最近会话）').click()
  expect(page.get_by_text('2026-12-11',exact=True)).to_be_visible()
  expect(page.get_by_text('2.00 GB')).to_be_visible()
  page.get_by_role('button',name='清零用量',exact=True).click()
  page.locator('.modal').get_by_role('button',name='清零用量',exact=True).click()
  expect(page.get_by_text('游戏用量已清零',exact=True)).to_be_visible()
  assert any(w[1]=='/users/u1/reset-game-usage' for w in f.writes),f.writes
  no_overflow(page); page.screenshot(path=str(OUT/f'game-user-{width}.png')); assert not errors,errors; page.close()
  print(width,'user game grant, usage detail and reset OK',flush=True)

  # Settings: master switch + custom catalogue entry round-trip.
  page,f,errors=gpage(browser,'/settings#game',width)
  expect(page.get_by_role('heading',name='游戏加速',exact=True)).to_be_visible()
  page.get_by_role('switch',name='游戏加速总开关',exact=True).click()
  page.get_by_label('游戏键',exact=True).fill('mygame')
  page.get_by_label('显示名',exact=True).fill('My Game')
  page.get_by_role('button',name='添加游戏',exact=True).click()
  page.locator('.settings-savebar').get_by_role('button',name='保存',exact=True).click()
  expect(page.get_by_text('设置已保存',exact=True)).to_be_visible()
  body=f.last('/settings')[2]; assert body['game_accel_enabled']=='true',body
  entries=json.loads(body['game_custom_services']); assert entries[0]['key']=='mygame' and entries[0]['name']=='My Game',entries
  no_overflow(page); assert not errors,errors; page.close()
  print(width,'settings master switch and custom catalogue save OK',flush=True)
 browser.close()
print('game UI smoke OK',flush=True)
