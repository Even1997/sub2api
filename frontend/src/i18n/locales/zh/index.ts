import coupon from './coupon'
import qqbot from './qqbot'
import matureProviders from './matureProviders'
import autoCredit from './autoCredit'
import accountPerformance from './accountPerformance'
import apiKeyModelPolicy from './apiKeyModelPolicy'
import lottery from './lottery'
import accountTestTiming from './accountTestTiming'
import bills from './bills'
import openaiAuth from './openaiAuth'
import upstreamEntities from './upstreamEntities'
import profitOps from './profitOps'
import upstreamOps from './upstreamOps'
import channelOps from './channelOps'
import ipAudit from './ipAudit'
import traffic from './traffic'
import connections from './connections'
import securityRecords from './securityRecords'
import siwc from './siwc'
import priorityScheduling from './priorityScheduling'
import qualityOps from './qualityOps'
import controlledExperiments from './controlledExperiments'
import accountOps from './accountOps'
import requestTiming from './requestTiming'
import aiOps from './aiOps'
import aiOpsControl from './aiOpsControl'
import tokenGuard from './tokenGuard'
import tokenGuardV2 from './tokenGuardV2'
import pelicanTests from './pelicanTests'
import modelTrace from './modelTrace'
import adminAccessKeys from './adminAccessKeys'
import landing from './landing'
import common from './common'
import dashboard from './dashboard'
import channelMonitorV2 from './channelMonitorV2'
import channelMonitorV3 from './channelMonitorV3'
import supportTickets from './supportTickets'
import videoTasks from './videoTasks'
import batchImage from './batchImage'
import keyPackages from './keyPackages'
import admin from './admin'
import misc from './misc'

import latencyObservability from './latencyObservability'
import autoConfig from './autoConfig'

export default {
  coupon,
  ...qqbot,
  matureProviders,
  apiKeyModelPolicy,
  autoCredit,
 accountPerformance,
	lottery,
  accountTestTiming,
  bills,
  openaiAuth,
  upstreamEntities,
  traffic,
  ipAudit,
  connections,
  securityRecords,
  siwc,
  autoConfig,
  priorityScheduling,
  qualityOps,
  channelOps,
  upstreamOps,
  profitOps,
  controlledExperiments,
  accountOps,
  aiOps,
  aiOpsControl,
  tokenGuard,
  tokenGuardV2,
  pelicanTests,
  modelTrace,
  requestTiming,
  latencyObservability,
  adminAccessKeys,
  ...landing,
  ...common,
  ...dashboard,
  ...channelMonitorV2,
  ...channelMonitorV3,
  ...supportTickets,
  videoTasks,
  ...batchImage,
  ...keyPackages,
  admin,
  ...misc,
}
