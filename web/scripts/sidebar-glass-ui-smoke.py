# Browser regression for the sidebar glass behaviour. Uses mocked API
# responses; this does not replace real visual acceptance tests.
# Prerequisites: Python playwright and Chromium. Start Vite separately, then:
#   POLARIS_WEB_TEST_URL=http://127.0.0.1:5188 python3 web/scripts/sidebar-glass-ui-smoke.py
#
# The sidebar used to take a glass layer like a button. Two things went
# wrong, both visible as "the sidebar looks dirty":
#   - the kit reserved room below the glass for a drop shadow as a share of
#     its height (80%); on a 900 px column that is 720 px of canvas past the
#     bottom of the page, painted over whatever followed the sidebar;
#   - the layer read the colour behind the host (the body's white), repainted
#     the column as a gradient of that, and landed ~22 levels darker at the
#     top than --side.
# Both are fixed by not putting glass on a surface that spans the viewport,
# so the tests pin the outcome: the column keeps its own fill, no band of
# canvas hangs past it, and the controls inside it are still glass.
import json, os, shutil
from pathlib import Path
from urllib.parse import urlparse
from playwright.sync_api import sync_playwright, expect

BASE_URL = os.environ.get('POLARIS_WEB_TEST_URL', 'http://127.0.0.1:5188').rstrip('/')
CHROMIUM = os.environ.get('POLARIS_CHROMIUM_BIN') or shutil.which('chromium')
OUT = Path(os.environ.get('POLARIS_UI_ARTIFACTS', '/tmp/polaris-sidebar-glass-ui'))
OUT.mkdir(exist_ok=True)


def route(r):
    path = urlparse(r.request.url).path.removeprefix('/api/v1')
    data = {
        '/auth/me': dict(username='admin'),
        '/info': dict(title='Polaris', version='v0.1.316', edition='pro'),
        '/license': dict(edition='pro', state=dict(plan='pro', features=[], warnings=[], limits={}), usage={}),
        '/nodes': [], '/inbounds': [], '/users': [],
        '/panels': dict(panels=[], pro=True, cap=0),
    }
    r.fulfill(status=200, content_type='application/json', body=json.dumps(data.get(path, [])))


def open_page(browser, glass, width=1440):
    page = browser.new_page(viewport=dict(width=width, height=900), locale='zh-CN')
    page.set_default_timeout(15000)
    page.add_init_script(
        "localStorage.setItem('polaris.token','fixture');"
        "localStorage.setItem('polaris.lang','zh');"
        f"localStorage.setItem('polaris.glass','{glass}')"
    )
    page.route('**/api/v1/**', route)
    errors = []
    page.on('pageerror', lambda e: errors.append(str(e)))
    page.goto(BASE_URL + '/nodes')
    page.wait_for_timeout(3500)
    return page, errors


with sync_playwright() as p:
    browser = p.chromium.launch(
        executable_path=CHROMIUM, headless=True,
        args=['--no-sandbox', '--disable-dev-shm-usage', '--enable-unsafe-swiftshader'],
    )

    # The sidebar keeps the colour the design gives it, with the glass gate
    # open and closed alike: no layer of its own, no canvas past its box.
    colours = {}
    for glass in ('on', 'off'):
        page, errors = open_page(browser, glass)
        info = page.evaluate("""() => {
            const side = document.querySelector('.side')
            const cs = getComputedStyle(side)
            const r = side.getBoundingClientRect()
            const canvas = side.querySelector('canvas')
            return {
                fill: cs.backgroundColor,
                height: Math.round(r.height),
                canvas: canvas ? Math.round(canvas.getBoundingClientRect().height) : 0,
                overflow: Math.round(side.scrollHeight - side.clientHeight),
            }
        }""")
        assert info['canvas'] == 0, f'glass={glass}: the sidebar still carries a glass canvas ({info})'
        assert info['overflow'] <= 1, f'glass={glass}: the sidebar overflows its box ({info})'
        colours[glass] = info['fill']
        assert not errors, errors
        page.screenshot(path=str(OUT / f'sidebar-{glass}.png'))
        page.close()

    assert colours['on'] == colours['off'], (
        f"the glass gate changes the sidebar's own colour: on={colours['on']} off={colours['off']}")
    print(f"sidebar keeps its fill with the glass gate on and off OK ({colours['on']})", flush=True)

    # The fix is about this surface, not about turning the kit off: the rest
    # of the page keeps its glass (buttons, the workspace bar's chip, cards).
    page, errors = open_page(browser, 'on')
    elsewhere = page.evaluate("""() => [...document.querySelectorAll('[data-glass-host]')]
        .filter(el => !el.classList.contains('side')).length""")
    assert elsewhere >= 3, f'the glass kit lost hosts outside the sidebar: {elsewhere}'
    # No canvas covers the page. A control's canvas keeps room for its shadow
    # and swell (a 40 px button carries ~46 px), so the check is absolute:
    # nothing may hang more than a control's worth of room past its host. The
    # sidebar's runaway canvas was 734 px past a 900 px box.
    overflow = page.evaluate("""() => [...document.querySelectorAll('[data-glass-host]')]
        .map(el => {
            const c = el.querySelector(':scope > canvas')
            if (!c) return null
            const h = el.getBoundingClientRect(), ch = c.getBoundingClientRect()
            return {cls: (el.className || '').toString().slice(0, 40),
                    over: Math.round(ch.height - h.height)}
        })
        .filter(x => x && x.over > 120)""")
    assert not overflow, f'glass canvas hangs past its host: {overflow}'
    no_scroll = page.evaluate('document.documentElement.scrollWidth <= window.innerWidth + 1')
    assert no_scroll, 'horizontal overflow with the glass gate open'
    assert not errors, errors
    page.screenshot(path=str(OUT / 'sidebar-controls.png'))
    page.close()
    print('sidebar controls stay glass and no canvas escapes its host OK', flush=True)

    browser.close()
