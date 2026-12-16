<template>
  <AppLayout>
    <div class="mx-auto max-w-6xl space-y-5 text-sm text-gray-900 dark:text-gray-100">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h1 class="text-2xl font-semibold">活动中心</h1>
        <button class="btn btn-secondary" :disabled="busy" @click="refresh">刷新记录</button>
      </div>
      <nav class="flex flex-wrap gap-5 border-b dark:border-dark-700">
        <button
          v-for="(label, i) in ['活动大厅', '邀请好友', '我的卡包']"
          v-show="i !== 1 || !event?.rules.first_recharge"
          :key="label"
          class="border-b-2 pb-3 font-medium"
          :class="tab === i ? 'border-primary-500 text-primary-600' : 'border-transparent'"
          :aria-pressed="tab === i"
          @click="switchTab(i)"
        >
          {{ label }} {{ i === 2 ? '(' + cards.length + ')' : '' }}
        </button>
      </nav>
      <p v-if="error" role="alert" class="text-red-500">{{ error }}</p>
      <template v-if="tab !== 2">
        <RouterLink v-if="tab === 0 && ranch" to="/ranch" class="card flex items-center justify-between gap-4 border-emerald-200 bg-emerald-50 p-5 text-emerald-950 hover:border-emerald-500 dark:bg-emerald-950 dark:text-emerald-100">
          <div>
            <strong class="text-lg">风屿牧场</strong>
            <p class="mt-1">收获农产、出海建岛，用订单积分兑换好礼。</p>
          </div>
          <span class="btn btn-primary shrink-0">进入牧场</span>
        </RouterLink>
        <div v-if="tab === 0 && spend.length" class="grid items-start gap-4 md:grid-cols-2">
          <SpendReward v-for="item in spend" :key="item.id" :offer="item" :cards="cards" :now="now" />
        </div>
        <p v-if="!events.length && (tab || (!spend.length && !ranch)) && !busy && !error" class="card p-6">
          暂无可参与的活动，已获卡券可在「我的卡包」使用。
        </p>
        <template v-if="event">
          <select
            v-if="events.length > 1"
            v-model="id"
            aria-label="选择活动"
            class="input max-w-sm"
            @change="resetFields"
          >
            <option v-for="a in events" :key="a.id" :value="a.id">{{ a.rules.name }}</option>
          </select>
          <div class="grid items-start gap-5 md:grid-cols-5">
            <section class="card min-w-0 space-y-5 p-5 md:col-span-3">
              <header>
                <h2 class="break-words text-xl font-semibold">{{ event.rules.name }}</h2>
                <p class="text-gray-500">
                  {{ event.rules.start }} 至 {{ event.rules.end }} · {{ event.open ? '进行中' : '未开放' }}
                </p>
              </header>
              <template v-if="event.rules.first_recharge">
                <p class="text-base leading-relaxed">
                  好友通过链接注册，首充满 <strong>¥{{ event.rules.payment }}</strong>，
                  你就能获得 <strong>1 张{{ event.rules.pay_percent === 50 ? '半价' : '折扣' }}卡</strong>。
                </p>
                <div v-if="event.open" class="space-y-2">
                  <button class="btn btn-primary w-full sm:w-auto" :disabled="busy" @click="share(event)">
                    复制邀请链接
                  </button>
                  <p v-if="event.code" class="select-all break-all text-xs text-gray-500">{{ inviteLink(event.code) }}</p>
                </div>
                <div v-if="member" class="rounded-xl bg-gray-50 p-3 dark:bg-dark-700">
                  <p>你已通过好友链接注册 · {{ stage(member, event.rules) }}</p>
                  <RouterLink v-if="event.open && !member.recharged" class="text-primary-600" to="/purchase">
                    去充值 →
                  </RouterLink>
                  <p v-else-if="member.recharged" class="text-sm">首笔计入 ¥{{ member.paid }}</p>
                </div>
                <p v-if="event.rules.group" class="text-sm text-gray-500">
                  交流 QQ 群 {{ event.rules.group }} · 自愿加入，不影响奖励
                </p>
              </template>
              <template v-else-if="tab === 0">
                <section class="space-y-3">
                  <h3 class="font-semibold">1 填写本期活动邀请码</h3>
                  <p v-if="member">已绑定 {{ member.code }} · {{ stage(member, event.rules) }}</p>
                  <form
                    v-else-if="event.open"
                    class="space-y-2"
                    @submit.prevent="execute(() => campaignAPI.bind(id, code), '已绑定邀请码')"
                  >
                    <div class="flex flex-wrap gap-2">
                      <input
                        v-model.trim="code"
                        required
                        aria-label="活动邀请码"
                        placeholder="请输入好友分享的活动码"
                        class="input min-w-0 flex-1"
                        maxlength="24"
                      /><button class="btn btn-primary" :disabled="busy || !code">确认绑定</button>
                    </div>
                    <small
                      >仅限活动期内注册的新用户。首次充值前绑定，同时只能参加一场邀请活动，确认后不可更换。</small
                    >
                  </form>
                </section>
                <section class="space-y-2">
                  <h3 class="font-semibold">2 累计实付充值满 ¥{{ event.rules.payment }}</h3>
                  <p v-if="member">
                    已实付 ¥{{ member.paid }}
                    <RouterLink
                      v-if="member.paid < event.rules.payment && event.open"
                      class="ml-2 text-primary-600"
                      to="/purchase"
                      >去充值 →</RouterLink
                    >
                  </p>
                  <small
                    >只计绑定后在活动开放期间创建并到账的人民币在线余额订单。扣除退款，不计停用期间到账、赠金和兑换码。</small
                  >
                </section>
                <section v-if="event.rules.qq" class="space-y-3">
                  <h3 class="font-semibold">3 加入 QQ 群 {{ event.rules.group }}</h3>
                  <template v-if="member?.pin">
                    <p>请用 QQ {{ member.qq_mask }} 私信群管理员，发送以下信息。请勿发到群内。</p>
                    <p class="font-mono">{{ verificationMessage }}</p>
                    <button
                      class="btn btn-secondary"
                      @click="copyToClipboard(verificationMessage, '核验信息已复制')"
                    >
                      复制私信内容
                    </button>
                  </template>
                  <form
                    v-else-if="member && member.review !== 'approved' && event.open"
                    class="space-y-2"
                    @submit.prevent="execute(() => campaignAPI.submit(id, qq), '已生成核验码')"
                  >
                    <p v-if="member.reason" class="text-orange-600">退回原因：{{ member.reason }}</p>
                    <p v-if="member.paid >= event.rules.payment">
                      充值已达标。入群后填写本人 QQ，点「生成核验码」提交申请，再私信群管理员。
                    </p>
                    <div v-if="member.paid >= event.rules.payment" class="flex flex-wrap gap-2">
                      <input
                        v-model.trim="qq"
                        class="input min-w-0 flex-1"
                        placeholder="本人入群 QQ 号"
                        aria-label="入群 QQ 号"
                        inputmode="numeric"
                        pattern="[1-9][0-9]{4,11}"
                        required
                      /><button class="btn btn-primary" :disabled="busy">生成核验码</button>
                    </div>
                    <small v-else>达到充值门槛后可提交核验。</small>
                  </form>
                </section>
                <p v-if="member?.qualified" class="font-medium text-emerald-600">已计入好友的邀请进度。</p>
              </template>
              <template v-else>
                <div
                  v-if="event.code"
                  class="flex flex-wrap items-center justify-between gap-2 rounded-xl bg-gray-50 p-3 dark:bg-dark-700"
                >
                  <span class="font-mono text-xl font-semibold">{{ event.code }}</span
                  ><button class="btn btn-primary" @click="copyToClipboard(event.code, '活动码已复制')">
                    复制活动码
                  </button>
                </div>
                <button
                  v-else-if="event.open"
                  class="btn btn-primary"
                  :disabled="busy"
                  @click="execute(() => campaignAPI.code(id), '活动码已生成')"
                >
                  生成我的活动码
                </button>
                <p>
                  请好友在「活动大厅」填写专属码，实付满 ¥{{ event.rules.payment
                  }}{{ event.rules.qq ? ' 并通过 QQ 群核验' : '' }}。本期活动独立于注册邀请码和推广返利。
                </p>
              </template>
              <template v-if="tab === 1 || event.rules.first_recharge">
                <h3 class="font-semibold">有效邀请 {{ event.qualified }} 人</h3>
                <div
                  v-for="item in event.invites"
                  :key="item.id"
                  class="flex flex-wrap justify-between gap-2 border-t pt-2 dark:border-dark-700"
                >
                  <span>#{{ item.id }} · {{ dateTime(item.bound_at) }}</span
                  >{{ item.qualified ? '已达标' : '未达标' }}
                </div>
              </template>
            </section>
            <aside class="card min-w-0 space-y-4 p-5 md:col-span-2">
              <h2 class="font-semibold">邀请人奖励</h2>
              <ModelTicket
                :spec="event.rules"
                :validity="
                  event.rules.days
                    ? '领卡后 ' + event.rules.days + ' 天内激活'
                    : event.rules.valid_from + ' 至 ' + event.rules.valid_to + ' 激活'
                "
              />
              <div v-for="(tier, i) in event.rules.tiers" :key="tier.people" class="flex justify-between">
                <span>满 {{ tier.people }} 人</span
                ><strong
                  >{{ event.qualified >= tier.people ? '已达标 · ' : '' }}{{ i ? '再' : '' }}送
                  {{ tier.cards }} 张</strong
                >
              </div>
              <p v-if="event.rules.first_recharge" class="text-sm leading-relaxed text-gray-500">
                每位新好友限一次，只看首笔人民币在线余额充值，不累计。退款后实付不足 ¥{{ event.rules.payment }}，对应卡券暂停。
              </p>
              <small v-else>每档限一次。退款导致人数不足时，该档卡券将暂停。</small>
            </aside>
          </div>
        </template>
      </template>
      <div v-else class="space-y-4">
        <p>
          北京时间。消费卡到账即计时，其他卡需要手动激活。每笔余额计费的 Token 费用自动选最省的一张，不叠加。
        </p>
        <div class="grid items-start gap-4 md:grid-cols-2 xl:grid-cols-3">
          <section v-for="c in cards" :key="c.id" class="card min-w-0 space-y-3 p-4">
            <ModelTicket
              :spec="c"
              :validity="c.ends_at ? '至 ' + dateTime(c.ends_at) : '激活截止 ' + dateTime(c.valid_until)"
              >{{ status(c) }}</ModelTicket
            >
            <p class="break-words">{{ c.ranch ? '牧场兑换' : c.spend_id ? '消费奖励' : c.code || '管理员发放' }} · {{ c.note }}</p>
            <p v-if="c.activated_at">生效时间：{{ dateTime(c.activated_at) }}</p>
            <p>
              已减免 {{ usd(c.used) }} <span v-if="c.cap"> / {{ usd(c.cap) }}</span>
            </p>
            <p v-if="status(c) === '未到激活期'">可激活时间：{{ dateTime(c.valid_from) }}</p>
            <template v-if="status(c) === '待激活'">
              <p v-if="active.has(c.model)">同模型已有卡计时中，结束或用完后可激活。</p>
              <div v-else-if="confirming === c.id" class="space-y-2">
                <p>现在开始计时 {{ c.hours }} 小时，不可暂停。</p>
                <button
                  class="btn btn-primary"
                  :disabled="busy"
                  @click="execute(() => campaignAPI.activate(c.id), '已激活')"
                >
                  确认激活
                </button>
                <button class="btn btn-secondary ml-2" @click="confirming = 0">取消</button>
              </div>
              <button v-else class="btn btn-primary w-full" @click="confirming = c.id">立即激活</button>
            </template>
          </section>
        </div>
        <p v-if="!cards.length && !busy">暂无卡券</p>
      </div>
    </div>
  </AppLayout>
</template>
<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import ModelTicket from '@/components/campaigns/ModelTicket.vue'
import SpendReward from '@/components/campaigns/SpendReward.vue'
import type { SpendProgress } from '@/api/campaigns'
import {
  campaignAPI,
  cardStatus,
  dateTime,
  stage,
  usd,
  type UserCampaign,
  type ModelCard,
} from '@/api/campaigns'
import { useClipboard } from '@/composables/useClipboard'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorMessage } from '@/utils/apiError'

const { copyToClipboard } = useClipboard()
const app = useAppStore()
const auth = useAuthStore()
const spend = ref<SpendProgress[]>([])
const events = ref<UserCampaign[]>([]),
  cards = ref<ModelCard[]>([])
const ranch = ref(false)
const tab = ref(new URLSearchParams(window.location.search).get('tab') === 'cards' ? 2 : 0),
  id = ref(0),
  confirming = ref(0),
  busy = ref(false),
  error = ref('')
const code = ref(''),
  qq = ref(''),
  now = ref(Date.now())
const event = computed(() => events.value.find((e) => e.id === id.value))
const member = computed(() => event.value?.member)
const verificationMessage = computed(() =>
  [auth.user?.id && `UID：${auth.user.id}`, `核验码：${member.value?.pin}`].filter(Boolean).join('，'),
)
let offset = 0
let timer: number
const status = (c: ModelCard) => cardStatus(c, now.value)
const active = computed(
  () =>
    new Set(
      cards.value
        .filter(
          (c) => !c.spend_id && c.ends_at && Date.parse(c.ends_at) > now.value && (!c.cap || c.used < c.cap),
        )
        .map((c) => c.model),
    ),
)
async function execute(action?: () => Promise<unknown>, message?: string) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    if (action) {
      await action()
      app.showSuccess(message || '完成')
      confirming.value = 0
      code.value = ''
      qq.value = ''
    }
    const data = await campaignAPI.user()
    offset = Date.parse(data.now) - Date.now()
    now.value = Date.now() + offset
    events.value = data.events
    ranch.value = !!data.ranch
    cards.value = data.cards
    spend.value = data.spend ?? []
    if (!event.value) id.value = (events.value.find((a) => a.open) || events.value[0])?.id || 0
  } catch (e) {
    error.value = extractApiErrorMessage(e, '操作失败，请刷新后重试')
  } finally {
    busy.value = false
  }
}
const inviteLink = (code: string) => `${window.location.origin}/register?campaign=${encodeURIComponent(code)}`
async function share(activity: UserCampaign) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    activity.code ||= await campaignAPI.code(activity.id)
    if (!activity.code) throw new Error('邀请链接生成失败，请刷新后重试')
    await copyToClipboard(inviteLink(activity.code), '邀请链接已复制')
  } catch (e) {
    error.value = extractApiErrorMessage(e, '邀请链接生成失败，请重试')
  } finally {
    busy.value = false
  }
}
function switchTab(i: number) {
  tab.value = i
  confirming.value = 0
}
function resetFields() {
  if (event.value?.rules.first_recharge) tab.value = 0
  code.value = ''
  qq.value = ''
}
function refresh() {
  void execute()
}
onMounted(() => {
  refresh()
  timer = window.setInterval(() => {
    const previous = now.value
    now.value = Date.now() + offset
    if (spend.value.some((a) => previous < Date.parse(a.resets_at) && Date.parse(a.resets_at) <= now.value))
      refresh()
  }, 1000)
  window.addEventListener('focus', refresh)
})
onUnmounted(() => {
  clearInterval(timer)
  window.removeEventListener('focus', refresh)
})
</script>
