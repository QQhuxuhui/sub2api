import adminAccessKeys from './adminAccessKeys'
import openaiPriorityTier from './openaiPriorityTier'
import openaiFillInstructions from './openaiFillInstructions'
import landing from './landing'
import common from './common'
import dashboard from './dashboard'
import channelMonitorV2 from './channelMonitorV2'
import batchImage from './batchImage'
import intentRouter from './intentRouter'
import iqProbe from './iqProbe'
import iqShowcase from './iqShowcase'
import admin from './admin'
import misc from './misc'

export default {
  adminAccessKeys,
  openaiPriorityTier,
  openaiFillInstructions,
  ...landing,
  ...common,
  ...dashboard,
  ...channelMonitorV2,
  ...batchImage,
  ...intentRouter,
  ...iqProbe,
  ...iqShowcase,
  admin,
  ...misc,
}
