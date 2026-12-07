"""Optional AI: real APIs and UI against a local provider; no external AI calls."""
import os, re, shutil
from pathlib import Path
from playwright.sync_api import sync_playwright, expect, Error, TimeoutError
from browser_retry import run_engine_with_retry

base=os.environ['POLARIS_AI_TEST_URL']
control=os.environ['POLARIS_AI_TEST_CONTROL']
shots=Path(os.environ.get('POLARIS_AI_ARTIFACTS','/tmp/polaris-ai-browser'))
shots.mkdir(parents=True,exist_ok=True)

# WebKit in CI renders and hydrates far slower than Chromium (software GL);
# the default 5s assertion window missed at unrelated steps across runs
# (dashboard h1, AI heading, model pressed state). Widen the assertion
# window for the whole scenario instead of chasing single steps.
expect.set_options(timeout=20000)

def fits(page):
    assert page.evaluate('document.documentElement.scrollWidth<=innerWidth+2'), 'horizontal overflow'

def run_engine(p, engine, browser):
    # Each invocation (including a retry) gets fresh admin/customer fixtures
    # and reset AI settings from the Go driver, plus new browser contexts.
    for width in [320,390,1440]:
        request=p.request.new_context();fixture=request.post(control+'/fixture').json();request.dispose()
        context=browser.new_context(viewport=dict(width=width,height=960),locale='zh-CN')
        context.add_init_script("localStorage.setItem('polaris.lang','zh');localStorage.setItem('polaris.refresh','0');localStorage.setItem('polaris.theme','light');localStorage.setItem('polaris.glass','off')")
        context.route('https://www.gravatar.com/**',lambda route:route.abort())
        page=context.new_page();errors=[];page.on('pageerror',lambda error:errors.append(str(error)))
        page.goto(base+'/')
        page.locator('#acct').fill(fixture['username']);page.locator('form button[type=submit]').click();page.locator('#p').fill(fixture['password']);page.locator('form button[type=submit]').click()
        expect(page.locator('.page-content h1')).to_be_visible()
        page.goto(base+'/settings#ai')
        expect(page.get_by_role('heading',name='AI 助手',exact=True)).to_be_visible()
        expect(page.locator('.ai-model-option')).to_have_count(2)
        expect(page.locator('#ai-model-id')).to_have_value('test-chat')
        choices=page.locator('.ai-model-option')
        expect(choices.first).to_be_visible()
        selected=page.locator('#ai-model-id').input_value()
        other=page.locator('.ai-model-option[aria-pressed=false]').first
        model_id=other.locator('.mono').inner_text()
        other.click()
        expect(page.locator('#ai-model-id')).to_have_value(model_id)
        expect(page.locator('.ai-model-option[aria-pressed=true] .mono')).to_have_text(model_id)
        page.locator('#ai-model-id').fill('custom-model-id')
        expect(page.locator('.ai-model-option[aria-pressed=true]')).to_have_count(0)
        page.locator('#ai-model-id').fill(selected)
        if width==390:
            more=[dict(id=selected)]+[dict(id='Demo-MODEL-'+str(n),display_name='Model '+str(n)) for n in range(10)]+[dict(id='long-model-'+('identifier-'*20))]
            page.route('**/api/v1/ai/models',lambda route:route.fulfill(json=dict(models=more,note='')))
            page.get_by_role('button',name='刷新模型列表',exact=True).click()
            expect(page.locator('.ai-model-option')).to_have_count(12)
            expect(page.locator('#ai-model-id')).to_have_value(selected)
            search=page.get_by_role('searchbox',name='搜索模型',exact=True)
            search.fill('demo-model-9')
            expect(page.locator('.ai-model-option')).to_have_count(1)
            page.locator('.ai-model-option').click()
            expect(page.locator('#ai-model-id')).to_have_value('Demo-MODEL-9')
            search.fill('missing-model')
            expect(page.get_by_text('没有匹配的模型，可直接填写模型 ID',exact=True)).to_be_visible()
            search.fill('')
            page.locator('#ai-model-id').fill(selected)
            page.locator('.ai-model-picker').screenshot(path=str(shots/(engine+'-model-picker.png')))
            fits(page)
        expect(page.locator('input[type=password]')).to_have_value('')
        fits(page)
        page.get_by_role('button',name=re.compile('^常规')).click()
        expect(page.get_by_role('heading',name='AI 助手',exact=True)).to_have_count(0)
        expect(page.get_by_text('有尚未保存的更改',exact=True)).to_have_count(0)
        page.get_by_role('button',name=re.compile('^AI 助手')).click()
        expect(page.get_by_role('heading',name='AI 运维助手',exact=True)).to_be_visible()
        page.locator('#ai-prompt-summary').fill('汇总当前异常和近期工单。')
        page.get_by_role('button',name='开始分析',exact=True).click()
        expect(page.locator('.ai-answer')).to_contain_text('请先更新订阅')
        expect(page.locator('.ai-answer img')).to_have_count(0)
        page.get_by_text('知识库来源',exact=True).click();expect(page.locator('.ai-answer')).to_contain_text('docs/')
        fits(page)
        if width==390:page.screenshot(path=str(shots/(engine+'-admin.png')))
        page.goto(base+'/inbounds')
        page.get_by_role('button',name='+ 新建入站',exact=True).click()
        page.get_by_text('AI 辅助创建与检查',exact=True).click()
        original_tag=page.locator('#ib-tag').input_value()
        page.locator('#ai-prompt-draft').fill('创建 REALITY 入站，选择当前内核支持的协议。')
        page.get_by_role('button',name='生成入站草稿',exact=True).click()
        expect(page.get_by_role('button',name='应用到入站表单')).to_be_visible()
        expect(page.locator('#ib-tag')).to_have_value(original_tag)
        page.get_by_role('button',name='应用到入站表单').click()
        expect(page.locator('#ib-tag')).to_have_value(re.compile('vless-tcp-ai-'))
        fits(page)
        context.close()
        portal=browser.new_context(viewport=dict(width=width,height=960))
        portal.route('https://www.gravatar.com/**',lambda route:route.abort())
        portal.add_cookies([dict(name='polaris_u',value=fixture['cookie'],url=base+'/u')])
        page=portal.new_page();page.on('pageerror',lambda error:errors.append(str(error)))
        page.goto(base+'/u')
        expect(page.get_by_role('link',name='AI 客服',exact=True).first).to_be_visible()
        page.goto(base+'/u/assistant')
        expect(page.get_by_role('heading',name='AI 客服',exact=True)).to_be_visible()
        page.locator('#ai-prompt').fill('我的订阅如何更新？')
        page.locator('#ai-send').click()
        expect(page.locator('#ai-messages')).to_contain_text('请先更新订阅')
        expect(page.locator('#ai-messages img')).to_have_count(0)
        page.locator('#ai-messages summary').click();expect(page.locator('#ai-messages')).to_contain_text('客户端')
        fits(page)
        if width==390:page.screenshot(path=str(shots/(engine+'-customer.png')))
        page.locator('#ai-human').click();expect(page.locator('#ai-ticket-body')).not_to_have_value('')
        page.locator('#ai-ticket-send').click();page.wait_for_url('**/u/tickets/*')
        expect(page.locator('h1')).to_contain_text('我的订阅如何更新')
        assert not errors,errors
        portal.close()
        print(engine,width,'models, draft protection, operations, inbound draft, customer chat and handoff passed')

with sync_playwright() as p:
    for engine in os.environ.get('POLARIS_TEST_ENGINES','chromium,webkit').split(','):
        options=dict(headless=True)
        if engine=='chromium':options.update(executable_path=os.environ.get('POLARIS_CHROMIUM_BIN')or shutil.which('chromium'),args=['--no-sandbox','--disable-dev-shm-usage'])
        run_engine_with_retry(
            engine, lambda: getattr(p,engine).launch(**options),
            lambda browser: run_engine(p, engine, browser),
            playwright_error=Error, playwright_timeout=TimeoutError,
        )
