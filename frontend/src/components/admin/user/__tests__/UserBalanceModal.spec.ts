import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UserBalanceModal from '../UserBalanceModal.vue'
import type { AdminUser } from '@/types'
const mocks = vi.hoisted(() => ({ updateBalance: vi.fn(), showError: vi.fn(), showSuccess: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { users: mocks } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
beforeEach(() => { vi.clearAllMocks(); vi.spyOn(console, 'error').mockImplementation(() => {}) })
afterEach(() => vi.restoreAllMocks())
describe('balance operation', () => {
  it('emits the server balance and prevents duplicate submissions while a deposit is pending', async () => {
    const committed = { id: 1, email: 'a@example.com', balance: 5.75 } as AdminUser
    let finish!: (user: AdminUser) => void
    mocks.updateBalance.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const w = mount(UserBalanceModal, { props: { show: true, operation: 'add', user: { ...committed, balance: 5 } },
      global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } } })
    await w.get('input[type="number"]').setValue('1')
    await w.get('form').trigger('submit')
    await w.get('form').trigger('submit')
    expect(mocks.updateBalance).toHaveBeenCalledOnce()
    finish(committed)
    await flushPromises()
    expect(w.emitted('success')).toEqual([[committed]])
    expect(w.emitted('close')).toHaveLength(1)
  })
  it('does not update or close a different user opened during the request', async () => {
    const user = { id: 1, email: 'a@example.com', balance: 5 } as AdminUser
    let finish!: (user: AdminUser) => void
    mocks.updateBalance.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const w = mount(UserBalanceModal, { props: { show: true, operation: 'add', user },
      global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } } })
    await w.get('input[type="number"]').setValue('1')
    await w.get('form').trigger('submit')
    await w.setProps({ user: { ...user, id: 2 } })
    finish({ ...user, id: 2, balance: 90 })
    await flushPromises()
    expect(w.emitted('success')).toEqual([[{ id: 1 }]])
    expect(w.emitted('close')).toBeUndefined()
  })
  it('keeps a reopened dialog for the same user open when the first request finishes', async () => {
    const user = { id: 1, email: 'a@example.com', balance: 5 } as AdminUser
    let finish!: (user: AdminUser) => void
    mocks.updateBalance.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const w = mount(UserBalanceModal, { props: { show: true, operation: 'add', user },
      global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } } })
    await w.get('input').setValue('1')
    await w.get('form').trigger('submit')
    await w.setProps({ show: false })
    await w.setProps({ show: true })
    finish({ ...user, balance: 6 })
    await flushPromises()
    expect(w.emitted('success')).toEqual([[{ id: 1 }]])
    expect(w.emitted('close')).toBeUndefined()
  })

  it('reuses a key after an uncertain result and rotates it for a changed amount', async () => {
    mocks.updateBalance.mockRejectedValue(new Error('response lost'))
    const user = { id: 1, email: 'a@example.com', balance: 5 } as AdminUser
    const w = mount(UserBalanceModal, { props: { show: true, operation: 'add', user },
      global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } } })
    for (const amount of ['1', '1', '2']) {
      await w.get('input').setValue(amount)
      await w.get('form').trigger('submit')
      await flushPromises()
    }
    const [first, retry, changed] = mocks.updateBalance.mock.calls.map(args => args[4])
    expect(first).toBeTruthy()
    expect(retry).toBe(first)
    expect(changed).not.toBe(first)
  })
  it.each([
    [{ message: 'User balance changed; retry' }, 'User balance changed; retry'],
    [{ response: { data: { detail: 'Legacy detail' } } }, 'Legacy detail'],
    [{}, 'common.error'],
  ])('shows the available API error and keeps the dialog open', async (error, message) => {
    mocks.updateBalance.mockRejectedValueOnce(error)
    const w = mount(UserBalanceModal, { props: { show: true, operation: 'add', user: { id: 1, email: 'a@example.com', balance: 5 } as AdminUser },
      global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } } })
    await w.get('input[type="number"]').setValue('1')
    await w.get('form').trigger('submit'); await flushPromises()
    expect(mocks.showError).toHaveBeenCalledWith(message)
    expect(w.emitted('success')).toBeUndefined(); expect(w.emitted('close')).toBeUndefined()
    expect(w.get('button[type="submit"]').attributes('disabled')).toBeUndefined()
  })
})
