import License from '../components/License'
import { PageHeader } from '../components/ui'
import { t } from '../i18n'

// LicensePage: the license on its own page (plan, activation, usage).
export default function LicensePage() {
  return (
    <>
      <PageHeader title={t('许可证')} sub={t('套餐、激活与用量')} />
      <License />
    </>
  )
}
