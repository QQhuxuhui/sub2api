import overview from './overview'
import channels from './channels'
import accounts from './accounts'
import resources from './resources'
import ops from './ops'
import settings from './settings'
import audit from './audit'
import promptAudit from './promptAudit'
import plugins from './plugins'
import openaiCache from './openaiCache'
import openaiCacheUser from './openaiCacheUser'
import openaiCacheExit from './openaiCacheExit'
import openaiCacheOps from './openaiCacheOps'
import bodyBuffer from './bodyBuffer'
import openaiFailover from './openaiFailover'
import anthropicFailover from './anthropicFailover'

export default {
  ...overview,
  ...channels,
  ...accounts,
  ...resources,
  ...ops,
  ...settings,
  ...audit,
  ...promptAudit,
  ...plugins,
  ...openaiCache,
  ...openaiCacheUser,
  ...openaiCacheExit,
  ...openaiCacheOps,
  ...bodyBuffer,
  ...openaiFailover,
  ...anthropicFailover,
}
