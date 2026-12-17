<template>
  <div class="app-shell min-h-screen" :class="{ 'sidebar-is-collapsed': sidebarCollapsed }">
    <a class="console-skip" href="#app-main">{{ t('home.orbit.skip') }}</a>
    <!-- Sidebar -->
    <AppSidebar />

    <!-- Main Content Area -->
    <div class="app-frame relative min-h-screen min-w-0">
      <!-- Header -->
      <AppHeader />

      <!-- Main Content -->
      <main id="app-main" class="app-main min-w-0" tabindex="-1">
        <div class="w-full">
          <nav
            v-if="billingNav && !authStore.isSimpleMode"
            :aria-label="t('nav.billing')"
            class="mb-4 flex flex-wrap gap-1 border-b border-gray-200 dark:border-dark-700 print:hidden"
          >
            <RouterLink
              v-for="item in billingLinks"
              :key="item.path"
              :to="item.path"
              class="-mb-px border-b-2 border-transparent px-3 py-2 text-sm font-medium text-gray-600 hover:text-primary-600 dark:text-gray-300"
              exact-active-class="!border-primary-500 !text-primary-600 dark:!text-primary-400"
            >
              {{ t(item.label) }}
            </RouterLink>
          </nav>
          <slot />
        </div>
      </main>
    </div>
  </div>
</template>

<script setup lang="ts">
import '@/styles/onboarding.css'
import { computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores'
import { useAuthStore } from '@/stores/auth'
import { FeatureFlags, isFeatureFlagEnabled } from '@/utils/featureFlags'
import { useOnboardingTour } from '@/composables/useOnboardingTour'
import { useOnboardingStore } from '@/stores/onboarding'
import AppSidebar from './AppSidebar.vue'
import AppHeader from './AppHeader.vue'

defineProps<{ billingNav?: boolean }>()
const billingLinks = computed(() => [
  ...(isFeatureFlagEnabled(FeatureFlags.payment) ? [{ path: '/orders', label: 'nav.myOrders' }] : []),
  { path: '/redeem', label: 'nav.redeem' },
  { path: '/bills', label: 'bills.title' }
])

const appStore = useAppStore()
const { t } = useI18n()
const authStore = useAuthStore()
const sidebarCollapsed = computed(() => appStore.sidebarCollapsed)
const isAdmin = computed(() => authStore.user?.role === 'admin')

const { replayTour } = useOnboardingTour({
  storageKey: isAdmin.value ? 'admin_guide' : 'user_guide',
  autoStart: true
})

const onboardingStore = useOnboardingStore()

onMounted(() => {
  onboardingStore.setReplayCallback(replayTour)
})

defineExpose({ replayTour })
</script>
