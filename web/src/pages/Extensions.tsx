import { useSearchParams } from 'react-router-dom'
import { PageHeader } from '../components/ui'
import PluginManager from '../components/PluginManager'
import PluginMarket from '../components/PluginMarket'
import { APITokens } from '../components/SecurityCards'
import Webhooks from '../components/Webhooks'
import { t } from '../i18n'
import './Extensions.css'

const tabs = () => [
  { id: 'plugins', label: t('插件') },
  { id: 'market', label: t('插件市场') },
  { id: 'tokens', label: t('API 令牌') },
  { id: 'webhooks', label: 'Webhook' },
]

// Extensions: everything that connects the panel to outside tools.
export default function Extensions() {
  const [q, setQ] = useSearchParams()
  const all = tabs()
  const tab = all.some((x) => x.id === q.get('tab')) ? q.get('tab')! : 'plugins'
  return (
    <>
      <PageHeader title={t('扩展')} sub={t('安装插件，管理 API 令牌和 Webhook，连接外部工具与服务')} />
      <div className="tabs ext-tabs" role="tablist">
        {all.map((x) => <button key={x.id} type="button" role="tab" aria-selected={tab === x.id} className={'tab' + (tab === x.id ? ' on' : '')} onClick={() => setQ({ tab: x.id }, { replace: true })}>{x.label}</button>)}
      </div>
      {tab === 'plugins' && <PluginManager />}
      {tab === 'market' && <PluginMarket />}
      {tab === 'tokens' && <APITokens />}
      {tab === 'webhooks' && <Webhooks />}
    </>
  )
}
