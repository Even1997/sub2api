import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import OpenAIWSContinuitySettings from '../OpenAIWSContinuitySettings.vue'

const { get, put } = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }))
vi.mock('@/api', () => ({ adminAPI: { settings: { getOpenAIWSContinuity: get, updateOpenAIWSContinuity: put } } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key.split('.').pop() }) }))

const settings = {
  http_recovery: false, turn_recovery: false, history_recovery: false,
  group_ids: [], api_key_ids: [], http_ready: true, pool_ready: true, history_ready: true,
}
const save = '[data-testid="ws-continuity-save"]'

describe('Codex continuity scope', () => {
  beforeEach(() => {
    get.mockReset().mockResolvedValue(settings)
    put.mockReset().mockImplementation(async payload => ({ ...settings, ...payload }))
  })

  it('can opt into HTTP alone with the WS router disabled', async () => {
    get.mockResolvedValue({ ...settings, pool_ready: false, history_ready: false })
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    await view.get('#ws-continuity-http').trigger('click')
    expect(view.get(save).attributes('disabled')).toBeDefined()
    expect(view.text()).not.toContain('poolBlocked')
    expect(view.text()).not.toContain('httpBlocked')
    await view.get('#ws-continuity-groups').setValue('12')
    await view.get('#ws-continuity-keys').setValue('93')
    await view.get(save).trigger('click')
    await flushPromises()
    expect(put).toHaveBeenCalledWith({ http_recovery: true, turn_recovery: false, history_recovery: false, group_ids: [12], api_key_ids: [93] })
    expect(view.get('#ws-continuity-http').attributes('aria-checked')).toBe('true')
  })

  it('shows HTTP prerequisites separately from WS', async () => {
    get.mockResolvedValue({ ...settings, http_recovery: true, group_ids: [7], api_key_ids: [5], http_ready: false, pool_ready: false })
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    expect(view.text()).toContain('httpBlocked')
    expect(view.text()).not.toContain('poolBlocked')
  })

  it('never saves an empty scope, non-ID or secret and submits both lists once', async () => {
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    expect(view.get('#ws-continuity-turn').attributes('aria-checked')).toBe('false')
    await view.get('#ws-continuity-turn').trigger('click')
    expect(view.get(save).attributes('disabled')).toBeDefined()
    await view.get('#ws-continuity-groups').setValue('7，7, 8')
    for (const id of ['sk-secret', '0', '-2', '3.2', '9007199254740993', '2e7', '']) {
      await view.get('#ws-continuity-keys').setValue(id)
      await view.get('#ws-continuity-keys').trigger('keydown.enter')
      expect(view.get(save).attributes('disabled')).toBeDefined()
      expect(put).not.toHaveBeenCalled()
    }
    await view.get('#ws-continuity-keys').setValue('17 19')
    await view.get(save).trigger('click')
    await flushPromises()
    expect(put).toHaveBeenCalledTimes(1)
    expect(put).toHaveBeenCalledWith({ http_recovery: false, turn_recovery: true, history_recovery: false, group_ids: [7, 8], api_key_ids: [17, 19] })
    expect(view.get('[role=status]').text()).toBe('saved')
    expect(view.get(save).attributes('disabled')).toBeDefined()
  })

  it('reports missing prerequisites, allows shutdown and keeps edits on a failed save', async () => {
    get.mockResolvedValue({ ...settings, history_recovery: true, group_ids: [10], api_key_ids: [18], history_ready: false })
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    expect(view.text()).toContain('historyBlocked')
    await view.get('#ws-continuity-history').trigger('click')
    put.mockRejectedValueOnce(new Error('failed'))
    await view.get(save).trigger('click')
    await flushPromises()
    expect(view.get('[role=alert]').text()).toBe('saveFailed')
    expect(view.get('#ws-continuity-history').attributes('aria-checked')).toBe('false')
    await view.get(save).trigger('click')
    await flushPromises()
    expect(put).toHaveBeenLastCalledWith({ http_recovery: false, turn_recovery: false, history_recovery: false, group_ids: [10], api_key_ids: [18] })
    expect(view.text()).toContain('saved')
  })

  it('keeps settings hidden on a read error and refreshes the stored state', async () => {
    get.mockRejectedValueOnce(new Error('missing'))
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    expect(view.get('[role=alert]').text()).toBe('loadFailed')
    expect(view.find(save).exists()).toBe(false)
    await view.get('button').trigger('click')
    await flushPromises()
    expect(view.get('#ws-continuity-history').attributes('aria-checked')).toBe('false')
    expect(put).not.toHaveBeenCalled()
  })
})
