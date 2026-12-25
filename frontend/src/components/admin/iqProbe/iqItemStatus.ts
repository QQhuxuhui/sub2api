import type { IQShowcaseItem } from '@/api/admin/iqShowcase'
import { iqScoreTone, iqThreshold } from '@/components/iq/iqStatus'
import type { IQStatus } from '@/components/iq/iqStatus'

type Translate = (key: string) => string

/** Lights of a group monitor. Running wins over the last result. */
export function iqLogicStatus(t: Translate, it: IQShowcaseItem): IQStatus {
  if (it.running_check === 'logic') return { tone: 'running', label: t('iqProbe.status.running') }
  if (!it.logic_enabled) return { tone: 'idle', label: t('iqShowcase.admin.off') }
  if (it.logic_status === '') return { tone: 'idle', label: t('iqShowcase.state.idle') }
  if (it.logic_status !== 'scored') return { tone: 'bad', label: t(`iqProbe.status.${it.logic_status}`) }
  return iqScoreTone(it.score, iqThreshold(it)) === 'low' ? { tone: 'low', label: t('iqProbe.health.low') } : { tone: 'good', label: t('iqShowcase.state.normal') }
}

export function iqSVGStatus(t: Translate, it: IQShowcaseItem): IQStatus {
  if (it.running_check === 'svg') return { tone: 'running', label: t('iqProbe.status.running') }
  if (!it.svg_enabled) return { tone: 'idle', label: t('iqShowcase.admin.off') }
  if (it.last_success === null) return { tone: 'idle', label: t('iqShowcase.state.idle') }
  return it.last_success ? { tone: 'good', label: t('iqShowcase.state.normal') } : { tone: 'bad', label: t('iqShowcase.state.abnormal') }
}
