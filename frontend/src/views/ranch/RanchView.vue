<template>
  <div ref="host" class="fixed inset-0 bg-cyan-900 text-white">
    <div v-if="!ready" class="grid h-full place-content-center gap-5 text-center">
      <p role="status">{{ error || '正在靠岸…' }}</p>
      <RouterLink v-if="error" class="underline" to="/campaigns">返回活动中心</RouterLink>
    </div>
  </div>
</template>

<script setup lang="ts">
import { nextTick, onMounted, onBeforeUnmount, ref } from 'vue'
import { useRouter } from 'vue-router'
import { apiClient } from '@/api/client'
import { extractApiErrorMessage } from '@/utils/apiError'

const host = ref<HTMLElement>()
const error = ref('')
const ready = ref(false)
const router = useRouter()
const controller = new AbortController()
onMounted(async () => {
  try {
    const { signal } = controller
    const { data } = await apiClient.get('/ranch', { signal })
    const { mountFarm } = await import('./game.js')
    ready.value = true
    await nextTick()
    if (!signal.aborted && host.value) {
      mountFarm(
        host.value,
        data,
        (wallet: boolean) => router.push(wallet ? '/campaigns?tab=cards' : '/campaigns'),
        signal,
      )
    }
  } catch (e) {
    ready.value = false
    error.value = extractApiErrorMessage(e, '牧场暂时无法连接')
  }
})
onBeforeUnmount(() => controller.abort())
</script>
