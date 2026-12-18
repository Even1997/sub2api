import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import OpenAIWSContinuitySettings from '../OpenAIWSContinuitySettings.vue'

const { get, put } = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }))
vi.mock('@/api', () => ({ adminAPI: { settings: { getOpenAIWSContinuity: get, updateOpenAIWSContinuity: put } } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key.split('.').pop() }) }))

const settings = {
  http_recovery: false, turn_recovery: false, history_recovery: false,
  http_ready: true, pool_ready: true, history_ready: true,
}
const save = '[data-testid="ws-continuity-save"]'

describe('Global Codex continuity switches', () => {
  beforeEach(() => {
    get.mockReset().mockResolvedValue(settings)
    put.mockReset().mockImplementation(async payload => ({ ...settings, ...payload }))
  })

  it('can opt into HTTP alone with the WS router disabled', async () => {
    get.mockResolvedValue({ ...settings, pool_ready: false, history_ready: false })
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    await view.get('#ws-continuity-http').trigger('click')
    expect(view.get(save).attributes('disabled')).toBeUndefined()
    expect(view.text()).not.toContain('poolBlocked')
    expect(view.text()).not.toContain('httpBlocked')
    await view.get(save).trigger('click')
    await flushPromises()
    expect(put).toHaveBeenCalledWith({ http_recovery: true, turn_recovery: false, history_recovery: false })
    expect(view.get('#ws-continuity-http').attributes('aria-checked')).toBe('true')
  })

  it('shows HTTP prerequisites separately from WS', async () => {
    get.mockResolvedValue({ ...settings, http_recovery: true, http_ready: false, pool_ready: false })
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    expect(view.text()).toContain('httpBlocked')
    expect(view.text()).not.toContain('poolBlocked')
  })

  it('enables both WS switches globally without any group or key fields', async () => {
    const view = mount(OpenAIWSContinuitySettings)
    await flushPromises()
    expect(view.find('input[type=text], input:not([type])').exists()).toBe(false)
    expect(view.get(save).attributes('disabled')).toBeDefined()
    await view.get('#ws-continuity-turn').trigger('click')
    await view.get('#ws-continuity-history').trigger('click')
    await view.get(save).trigger('click')
    await flushPromises()
    expect(put).toHaveBeenCalledTimes(1)
    expect(put).toHaveBeenCalledWith({ http_recovery: false, turn_recovery: true, history_recovery: true })
    expect(view.get('[role=status]').text()).toBe('saved')
    expect(view.get(save).attributes('disabled')).toBeDefined()
  })

  it('reports missing prerequisites, allows shutdown and keeps edits on a failed save', async () => {
    get.mockResolvedValue({ ...settings, history_recovery: true, history_ready: false })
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
    expect(put).toHaveBeenLastCalledWith({ http_recovery: false, turn_recovery: false, history_recovery: false })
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
