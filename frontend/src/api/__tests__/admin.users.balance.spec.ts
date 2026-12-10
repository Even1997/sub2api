import { expect, it, vi } from 'vitest'
import { updateBalance } from '../admin/users'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('../client', () => ({ apiClient: { post } }))

it('sends the operation key and rereads the balance when a previous result is replayed', async () => {
  post.mockResolvedValue({ data: { id: 3, balance: 9 }, headers: { 'x-idempotency-replayed': 'true' } })
  expect(await updateBalance(3, 5, 'add', '', 'same-operation')).toEqual({ id: 3 })
  expect(post).toHaveBeenCalledWith('/admin/users/3/balance', { balance: 5, operation: 'add', notes: '' }, {
    headers: { 'Idempotency-Key': 'same-operation' }
  })
})
