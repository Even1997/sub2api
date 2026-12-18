<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api'
import type { OpenAIWSContinuityStatus } from '@/api/admin/settings'
import Toggle from '@/components/common/Toggle.vue'

const { t } = useI18n()
const label = (key: string) => t('admin.settings.gatewayForwarding.wsContinuity.' + key)
const stored = ref<OpenAIWSContinuityStatus>()
const http = ref(false)
const turn = ref(false)
const history = ref(false)
const groups = ref('')
const keys = ref('')
const loading = ref(true)
const saving = ref(false)
const error = ref('')
const saved = ref(false)

function parseIds(value: string) {
  if (!value.trim()) return []
  const parts = value.trim().split(/[\s,，]+/)
  if (parts.some(id => !/^[1-9]\d*$/.test(id) || !Number.isSafeInteger(Number(id)))) return null
  return [...new Set(parts.map(Number))]
}

const scope = computed(() => {
  const group_ids = parseIds(groups.value)
  const api_key_ids = parseIds(keys.value)
  if (!group_ids || !api_key_ids || ((http.value || turn.value || history.value) && (!group_ids.length || !api_key_ids.length))) return null
  return { group_ids, api_key_ids, http_recovery: http.value, turn_recovery: turn.value, history_recovery: history.value }
})

const dirty = computed(() => {
  const p = stored.value
  return p && (http.value !== p.http_recovery || turn.value !== p.turn_recovery || history.value !== p.history_recovery ||
    groups.value !== p.group_ids.join(', ') || keys.value !== p.api_key_ids.join(', '))
})

function apply(p: OpenAIWSContinuityStatus) {
  http.value = p.http_recovery
  turn.value = p.turn_recovery
  history.value = p.history_recovery
  groups.value = p.group_ids.join(', ')
  keys.value = p.api_key_ids.join(', ')
  stored.value = p
}

async function load() {
  loading.value = true
  error.value = ''
  saved.value = false
  try {
    apply(await adminAPI.settings.getOpenAIWSContinuity())
  } catch {
    error.value = 'loadFailed'
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!scope.value || !stored.value || saving.value || !dirty.value) return
  saving.value = true
  error.value = ''
  saved.value = false
  try {
    apply(await adminAPI.settings.updateOpenAIWSContinuity(scope.value))
    saved.value = true
  } catch {
    error.value = 'saveFailed'
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="space-y-4 border-b border-gray-100 pb-5 dark:border-dark-700 md:col-span-2" aria-labelledby="ws-continuity-title">
    <div>
      <div class="flex flex-wrap items-center gap-2">
        <h3 id="ws-continuity-title" class="text-sm font-medium text-gray-800 dark:text-gray-200">{{ label('title') }}</h3>
        <span v-if="stored" class="rounded bg-gray-100 px-2 py-0.5 text-xs text-gray-600 dark:bg-dark-700 dark:text-gray-300">
          {{ label(dirty ? 'pending' : http || turn || history ? 'configured' : 'off') }}
        </span>
      </div>
      <p class="mt-1 text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label('hint') }}</p>
    </div>
    <p v-if="loading" class="text-sm text-gray-500">{{ t('common.loading') }}</p>
    <fieldset v-else-if="stored" class="min-w-0 space-y-4" :disabled="saving">
      <div class="flex items-start justify-between gap-4">
        <div>
          <label for="ws-continuity-http" class="text-sm font-medium text-gray-700 dark:text-gray-300">{{ label('http') }}</label>
          <p id="ws-continuity-http-hint" class="mt-1 max-w-2xl text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label('httpHint') }}</p>
        </div>
        <Toggle id="ws-continuity-http" v-model="http" :aria-label="label('http')" aria-describedby="ws-continuity-http-hint" />
      </div>
      <div class="flex items-start justify-between gap-4">
        <div>
          <label for="ws-continuity-turn" class="text-sm font-medium text-gray-700 dark:text-gray-300">{{ label('turn') }}</label>
          <p id="ws-continuity-turn-hint" class="mt-1 max-w-2xl text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label('turnHint') }}</p>
        </div>
        <Toggle id="ws-continuity-turn" v-model="turn" :aria-label="label('turn')" aria-describedby="ws-continuity-turn-hint" />
      </div>
      <div class="flex items-start justify-between gap-4">
        <div>
          <label for="ws-continuity-history" class="text-sm font-medium text-gray-700 dark:text-gray-300">{{ label('history') }}</label>
          <p id="ws-continuity-history-hint" class="mt-1 max-w-2xl text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label('historyHint') }}</p>
        </div>
        <Toggle id="ws-continuity-history" v-model="history" :aria-label="label('history')" aria-describedby="ws-continuity-history-hint" />
      </div>
      <div>
        <div class="grid gap-3 sm:grid-cols-2">
          <label class="text-sm text-gray-700 dark:text-gray-300">
            {{ label('groups') }}
            <input id="ws-continuity-groups" v-model="groups" class="input mt-1 w-full" autocomplete="off" aria-describedby="ws-continuity-scope" @keydown.enter.prevent="save" />
          </label>
          <label class="text-sm text-gray-700 dark:text-gray-300">
            {{ label('keys') }}
            <input id="ws-continuity-keys" v-model="keys" class="input mt-1 w-full" autocomplete="off" aria-describedby="ws-continuity-scope" @keydown.enter.prevent="save" />
          </label>
        </div>
        <p id="ws-continuity-scope" class="mt-1.5 text-xs leading-5 text-gray-500 dark:text-gray-400">{{ label('scope') }}</p>
        <p v-if="!scope" role="alert" class="text-xs text-red-600 dark:text-red-400">{{ label('invalid') }}</p>
      </div>
      <p v-if="http && !stored.http_ready" role="status" class="text-xs text-amber-700 dark:text-amber-300">{{ label('httpBlocked') }}</p>
      <p v-if="(turn || history) && !stored.pool_ready" role="status" class="text-xs text-amber-700 dark:text-amber-300">{{ label('poolBlocked') }}</p>
      <p v-else-if="history && !stored.history_ready" role="status" class="break-words text-xs text-amber-700 dark:text-amber-300">{{ label('historyBlocked') }}</p>
      <div class="flex flex-wrap items-center justify-end gap-3">
        <p v-if="saved && !dirty" role="status" class="mr-auto text-xs text-green-700 dark:text-green-400">{{ label('saved') }}</p>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="dirty" @click="load">{{ t('common.refresh') }}</button>
        <button type="button" class="btn btn-primary btn-sm" data-testid="ws-continuity-save" :disabled="!scope || !dirty || saving" @click="save">
          {{ saving ? t('common.saving') : label('save') }}
        </button>
      </div>
    </fieldset>
    <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ label(error) }}</p>
    <button v-if="!loading && !stored" type="button" class="btn btn-secondary btn-sm" @click="load">{{ t('common.refresh') }}</button>
  </section>
</template>
