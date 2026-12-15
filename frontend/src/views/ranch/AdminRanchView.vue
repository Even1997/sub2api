<template>
  <AppLayout>
    <main class="mx-auto max-w-6xl space-y-5 text-sm text-gray-900 dark:text-gray-100">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 class="text-2xl font-semibold">牧场运营</h1>
          <p class="mt-1 text-gray-500">风屿牧场 · 每周一北京时间 00:00 重置限购和周预算</p>
        </div>
        <div class="flex gap-2">
          <RouterLink class="btn btn-secondary" to="/ranch">管理员进岛</RouterLink>
          <button type="button" class="btn btn-secondary" :disabled="busy" @click="load()">刷新</button>
        </div>
      </header>
      <p v-if="error" role="alert" class="text-red-500">{{ error }}</p>
      <form v-if="cfg" @input="status = ''" class="space-y-4" @submit.prevent="save">
        <section class="card space-y-4 p-5">
          <div class="flex flex-wrap items-center justify-between gap-3">
            <label class="flex items-center gap-2 text-base font-semibold">
              <input v-model="cfg.public" type="checkbox" /> 对用户开放牧场
            </label>
            <label class="flex items-center gap-2 font-semibold">
              <input v-model="cfg.rules.exchange" type="checkbox" /> 允许兑换真实折扣卡
            </label>
          </div>
          <p class="rounded-xl bg-amber-50 px-4 py-3 text-amber-900 dark:bg-amber-950 dark:text-amber-200">
            {{ cfg.public ? '所有登录用户可从活动中心进入。' : '仅管理员可进入，普通用户看不到入口。' }}
            {{
              cfg.rules.exchange
                ? '兑换会消耗真实库存，卡券进入主站卡包，管理员也相同。'
                : '暂停新换券，仍可经营、买道具、使用已兑卡。'
            }}
          </p>
          <div class="grid gap-4 md:grid-cols-3">
            <label
              >每单积分<input
                v-model.number="cfg.rules.payout"
                class="input mt-1"
                type="number"
                min="1"
                max="500"
                required
            /></label>
            <label
              >每人每周五折卡 · 跨模型
              <select v-model.number="cfg.rules.weekly" class="input mt-1">
                <option :value="1">1 张</option>
                <option :value="2">2 张</option>
              </select>
            </label>
            <label
              >周预算（美元）· 已预留 {{ usd(cfg.held) }}
              <input
                v-model.number="cfg.budget"
                class="input mt-1"
                type="number"
                :min="cfg.held"
                max="999999"
                step="0.01"
                required
              />
            </label>
          </div>
          <label class="block"
            >岛上公告<input
              v-model.trim="cfg.rules.message"
              class="input mt-1"
              type="text"
              maxlength="64"
              placeholder="玩家可在今日手账和商店看到"
          /></label>
        </section>
        <div class="grid items-start gap-5 lg:grid-cols-[1fr_320px]">
          <div class="space-y-4">
            <section class="card space-y-3 p-5">
              <div class="flex items-center justify-between">
                <h2 class="text-lg font-semibold">兑换商店</h2>
                <button
                  type="button"
                  class="btn btn-secondary"
                  :disabled="cfg.goods.length >= 100"
                  @click="add"
                >
                  ＋ 新增折扣卡
                </button>
              </div>
              <p class="text-gray-500">
                限购填 0 不另限单品次数。五折卡仍受总限额约束；库存跨周不补。已发卡保持原条款。
              </p>
              <details
                v-for="(g, i) in cfg.goods"
                :key="i"
                class="rounded-xl border p-4 dark:border-dark-700"
                :open="i === 0 || i >= originalLength"
              >
                <summary class="cursor-pointer break-words font-medium">
                  {{ g.name || '新商品' }} · {{ g.price }} 分 · {{ g.on ? '在售' : '已下架' }}
                  {{ g.kind === 'ticket' ? ' · 余 ' + g.stock + ' 张' : '' }}
                </summary>
                <div class="mt-4 grid gap-3 sm:grid-cols-2">
                  <label
                    >商品名<input v-model.trim="g.name" class="input mt-1" required maxlength="24"
                  /></label>
                  <label
                    >兑换积分<input
                      v-model.number="g.price"
                      type="number"
                      min="1"
                      max="99999"
                      class="input mt-1"
                      required
                  /></label>
                  <label v-if="g.kind !== 'land'"
                    >每人每周限购<input
                      v-model.number="g.limit"
                      type="number"
                      min="0"
                      max="9999"
                      class="input mt-1"
                      required
                  /></label>
                  <label class="flex items-center gap-2"><input v-model="g.on" type="checkbox" /> 上架</label>
                  <template v-if="g.kind === 'ticket'">
                    <label class="sm:col-span-2"
                      >计费模型 ID<input v-model.trim="g.model" class="input mt-1" required maxlength="128"
                    /></label>
                    <label
                      >打几折<input
                        v-model.number="g.rate"
                        type="number"
                        min="5"
                        max="9.9"
                        step=".1"
                        class="input mt-1"
                        required
                    /></label>
                    <label
                      >剩余库存<input
                        v-model.number="g.stock"
                        type="number"
                        min="0"
                        max="999999"
                        class="input mt-1"
                        required
                    /></label>
                    <label
                      >最高减免（美元）<input
                        v-model.number="g.cap"
                        type="number"
                        min=".01"
                        max="10000"
                        step=".01"
                        class="input mt-1"
                        required
                    /></label>
                    <label
                      >领取后激活期限（小时）<input
                        v-model.number="g.validHours"
                        type="number"
                        min="1"
                        max="8760"
                        class="input mt-1"
                        required
                    /></label>
                    <label
                      >激活后持续（小时）<input
                        v-model.number="g.hours"
                        type="number"
                        min="1"
                        max="8760"
                        class="input mt-1"
                        required
                    /></label>
                  </template>
                </div>
              </details>
            </section>
            <section class="card p-5">
              <h2 class="mb-3 text-lg font-semibold">生产与航线</h2>
              <div class="grid gap-4 sm:grid-cols-2">
                <label v-for="(label, key) in timers" :key="key"
                  >{{ label }}
                  <input
                    v-model.number="cfg.rules[key]"
                    type="number"
                    min="1"
                    :max="key === 'bake' ? 1440 : 24"
                    class="input mt-1"
                    required
                  />
                </label>
              </div>
              <p class="mt-2 text-gray-500">只对下一次开始的计时生效。首炉 1 分钟，试航 3 分钟。</p>
            </section>
          </div>
          <aside class="card space-y-3 p-5 lg:sticky lg:top-20">
            <h2 class="text-lg font-semibold">单卡试算</h2>
            <label class="block"
              >选择卡券<select v-model.number="selected" class="input mt-1">
                <option v-for="i in tickets" :key="i" :value="i">{{ cfg.goods[i].name }}</option>
              </select></label
            >
            <label v-for="(label, key) in estimates" :key="key" class="block"
              >{{ label }}
              <input v-model.number="sample[key]" type="number" min="0" class="input mt-1" />
            </label>
            <div class="rounded-xl bg-teal-950 p-4 text-white">
              <p>预计可发 {{ forecast.count }} 张 / 需求 {{ forecast.demand }} 张</p>
              <p class="mt-2 text-xs text-teal-100">最多新增预留</p>
              <strong class="text-2xl text-amber-200">{{ usd(forecast.cost) }}</strong>
            </div>
            <p class="text-xs text-gray-500">
              按一周只换此卡估算，取库存和剩余预算的较小值。预留不等于实际支出。
            </p>
          </aside>
        </div>
        <div
          class="card sticky bottom-3 z-10 flex flex-wrap items-center justify-between gap-2 p-4 shadow-lg"
        >
          <span role="status" :class="error ? 'text-red-500' : 'text-gray-500'">{{
            error || status || '保存后对后续操作生效'
          }}</span>
          <button class="btn btn-primary" :disabled="busy">保存配置</button>
        </div>
      </form>
      <section v-if="cfg" class="card overflow-x-auto p-5">
        <h2 class="mb-4 text-lg font-semibold">最近发券 · 最多 100 条</h2>
        <p v-if="!cfg.history.length">暂无兑换记录</p>
        <table v-else class="w-full whitespace-nowrap text-left">
          <thead>
            <tr>
              <th
                v-for="h in ['时间', '用户 UID', '卡片', '积分', '状态', '已减 / 上限']"
                :key="h"
                class="p-2"
              >
                {{ h }}
              </th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in cfg.history" :key="item.id" class="border-t dark:border-dark-700">
              <td class="p-2">{{ new Date(item.issued_at).toLocaleString() }}</td>
              <td class="p-2">{{ item.user_id }}</td>
              <td class="p-2">{{ item.name }} · {{ item.model }}</td>
              <td class="p-2">{{ item.points }}</td>
              <td class="p-2">
                {{
                  item.revoked
                    ? '已撤销'
                    : item.used >= item.cap
                      ? '已用完'
                      : Date.parse(item.ends_at || item.valid_until) <= Date.now()
                        ? '已过期'
                        : item.ends_at
                          ? '生效中'
                          : '待激活'
                }}
              </td>
              <td class="p-2">{{ usd(item.used) }} / {{ usd(item.cap) }}</td>
            </tr>
          </tbody>
        </table>
      </section>
    </main>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import { apiClient } from '@/api/client'
import { extractApiErrorMessage } from '@/utils/apiError'
const timers = {
  bake: '第二炉起 · 烘焙分钟',
  tide: '寻宝奖励间隔（小时）',
  wood: '松木湾（小时）',
  seed: '花种岛（小时）',
}
const estimates = { people: '参与人数', orders: '日均交单', bank: '周初积分（每人）' }
interface Product {
  kind: string
  name: string
  price: number
  limit: number
  on: boolean
  model: string
  stock: number
  rate: number
  hours: number
  validHours: number
  cap: number
}
interface RecordRow {
  id: number
  user_id: number
  name: string
  model: string
  points: number
  issued_at: string
  ends_at?: string
  valid_until: string
  used: number
  cap: number
  revoked: boolean
}
interface Settings {
  public: boolean
  shopVersion: number
  revision: number
  budget: number
  held: number
  goods: Product[]
  history: RecordRow[]
  rules: Record<keyof typeof timers, number> & {
    weekly: number
    payout: number
    exchange: boolean
    message: string
  }
}
const cfg = ref<Settings>()
const busy = ref(false),
  error = ref(''),
  status = ref(''),
  originalLength = ref(0)
const sample = ref({ people: 50, orders: 2, bank: 0 })
const selected = ref(0)
const tickets = computed(() => cfg.value?.goods.flatMap((v, i) => (v.kind === 'ticket' ? [i] : [])) ?? [])
const usd = (v: number) => '$' + v.toFixed(2)
const forecast = computed(() => {
  const c = cfg.value,
    g = c?.goods[selected.value]
  if (!c || !g || !g.price || !g.cap) return { count: 0, cost: 0, demand: 0 }
  const { orders, people, bank } = sample.value
  const n = Math.min(
    g.limit || Infinity,
    g.rate === 5 ? c.rules.weekly : Infinity,
    Math.floor((Number(bank) + 7 * orders * c.rules.payout) / g.price),
  )
  const demand = Math.max(0, n * people)
  const available = Math.floor(
    (Math.round(c.budget * 100) - Math.round(c.held * 100)) / Math.round(g.cap * 100),
  )
  const count = c.rules.exchange && g.on ? Math.max(0, Math.min(available, demand, g.stock)) : 0
  return { count, cost: count * g.cap, demand }
})
function add() {
  if (!cfg.value) return
  selected.value = cfg.value.goods.length
  cfg.value.goods.push({
    ...cfg.value.goods[0],
    name: '新模型折扣卡',
    on: false,
    model: '',
    stock: 0,
    limit: 0,
  })
}
const endpoint = '/admin/ranch'
async function load(save = false) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  status.value = ''
  try {
    const c = cfg.value
    const { data } =
      save && c
        ? await apiClient.put<Settings>(endpoint, {
            public: c.public,
            shopVersion: c.shopVersion,
            revision: c.revision,
            budget: c.budget,
            rules: c.rules,
            goods: c.goods,
          })
        : await apiClient.get<Settings>(endpoint)
    cfg.value = data
    originalLength.value = data.goods.length
    if (!data.goods[selected.value]) selected.value = 0
    if (save) status.value = '配置已保存'
  } catch (e) {
    error.value = extractApiErrorMessage(e, '操作失败，请重试')
  } finally {
    busy.value = false
  }
}
function save() {
  void load(true)
}
onMounted(() => load())
</script>
