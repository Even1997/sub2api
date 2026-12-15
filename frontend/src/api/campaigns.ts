import { apiClient } from './client'

export interface CardSpec {
  model: string
  pay_percent: number
  hours: number
  cap: number | null
}
export interface CardTerms extends CardSpec {
  days: number
  valid_from?: string
  valid_to?: string
}
export interface Rules extends CardTerms {
  name: string
  start: string
  end: string
  payment: number
  first_recharge?: boolean
  qq: boolean
  group: string
  tiers: { people: number; cards: number }[]
}
export interface Campaign {
  id: number
  rules: Rules
  enabled: boolean
  locked?: boolean
  version: number
}
export interface Application {
  code: string
  recharged?: boolean
  qualified: boolean
  review: 'none' | 'pending' | 'approved' | 'rejected'
  qq_mask?: string
  reason?: string
  paid: number
}
export interface Entry extends Application {
  id: number
  user_id: number
  owner_id: number
  duplicate: boolean
  qualified_count: number | null
  bound_at: string
  reviewed_by: number | null
}
export interface Report {
  code: string
  owner_id: number
  bound: number
  qualified: number
  paid: number
  issued: number
  activated: number
  saved: number
}
export interface ModelCard extends CardSpec {
  ranch?: boolean
  spend_id?: number | null
  manual_spec?: CardTerms | null
  id: number
  user_id: number
  issuer_id?: number
  code: string | null
  note: string
  issued_at: string
  valid_from: string
  valid_until: string
  activated_at: string | null
  ends_at: string | null
  revoked: boolean
  used: number
}
export interface SpendTier {
  amount: number
  pay_percent: number
  seconds: number
  cap: number
}
export interface SpendOffer {
  id: number
  name: string
  model: string
  starts_at: string
  ends_at: string
  period_days: number
  tiers: SpendTier[]
}
export interface SpendProgress extends SpendOffer {
  resets_at: string
  spent: number
}
export interface SpendCampaign extends SpendOffer {
  enabled: boolean
  locked: boolean
  version: number
  issued: number
  saved: number
}
export function durationLabel(seconds: number) {
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
    .map((n) => String(n).padStart(2, '0'))
    .join(':')
}
export interface UserCampaign extends Pick<Campaign, 'id' | 'rules' | 'enabled'> {
  code?: string
  member?: Application & { pin?: string }
  qualified: number
  open: boolean
  invites: { id: number; qualified: boolean; bound_at: string }[]
}
export interface CampaignAdmin {
  events: Campaign[]
  pending: number
  page_size: number
  total: number
  manual_total: number
  manual_saved: number
  members: Entry[]
  codes: Report[]
  manual: ModelCard[]
}

export const campaignAPI = {
  async admin(id: number, view: string, page: number, search: string, code: string) {
    const { data } = await apiClient.get<Partial<CampaignAdmin>>('/admin/campaigns', {
      params: { id, view, page, search, code },
    })
    return { ...emptyCampaignAdmin(), ...data }
  },
  async user() {
    return (
      await apiClient.get<{
        now: string
        events: UserCampaign[]
        ranch?: boolean
        cards: ModelCard[]
        spend?: SpendProgress[]
      }>('/campaigns')
    ).data
  },
  async spend() {
    return (await apiClient.get<SpendCampaign[]>('/admin/campaigns/spend')).data
  },
  async saveSpend(data: SpendCampaign) {
    return (await apiClient.post<{ id: number }>('/admin/campaigns/spend', data)).data
  },
  async save(data: Campaign) {
    return (await apiClient.post<{ id: number }>('/admin/campaigns', data)).data
  },
  grant: (data: { user_id: number; count: number; card: CardTerms; note: string }, key: string) =>
    apiClient.post('/admin/campaigns/grant', data, { headers: { 'Idempotency-Key': key } }),
  review: (id: number, data: { approve: boolean; qq: string; pin: string; reason: string }) =>
    apiClient.post(`/admin/campaigns/members/${id}/review`, data),
  code: async (id: number) => (await apiClient.post<{ code: string }>(`/campaigns/${id}/code`, {})).data.code,
  bind: (id: number, code: string) => apiClient.post(`/campaigns/${id}/bind`, { code }),
  submit: (id: number, qq: string) => apiClient.post(`/campaigns/${id}/submit`, { qq }),
  activate: (id: number) => apiClient.post(`/campaigns/cards/${id}/activate`, {}),
}
export function emptyCampaignAdmin(): CampaignAdmin {
  return {
    events: [],
    codes: [],
    members: [],
    manual: [],
    pending: 0,
    page_size: 25,
    total: 0,
    manual_total: 0,
    manual_saved: 0,
  }
}
export const usd = (value: number) => '$' + value.toLocaleString('zh-CN', { maximumFractionDigits: 8 })
export const dateTime = (v: string) =>
  new Date(v).toLocaleString('zh-CN', { hour12: false, timeZone: 'Asia/Shanghai' })
export function cardStatus(c: ModelCard, now: number) {
  if (c.revoked) return '已暂停'
  if (c.cap && c.used >= c.cap) return '已用完'
  if (c.ends_at) return Date.parse(c.ends_at) > now ? '使用中' : '已结束'
  if (Date.parse(c.valid_until) <= now) return '已过期'
  return Date.parse(c.valid_from) > now ? '未到激活期' : '待激活'
}
export function stage(m: Application, rules: Rules) {
  if (m.qualified) return '已达标'
  if (rules.first_recharge) return m.recharged ? '首充未达标' : '待首充'
  if (m.review === 'pending') return '待核验'
  if (m.review === 'rejected') return '待补正'
  if (m.review === 'approved') return '实付不足'
  if (rules.qq && m.paid >= rules.payment) return '待提交 QQ'
  return '待达标'
}
