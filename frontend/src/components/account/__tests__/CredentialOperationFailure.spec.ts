import { describe, it, expect } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import View from '../CredentialOperationFailure.vue'
import zh from '@/i18n/locales/zh/tokenGuardV2'
import en from '@/i18n/locales/en/tokenGuardV2'
import { safeOperationFailure, safeDiagnosticToken, taskOperationFailure } from '@/utils/credentialOperationFailure'

describe('credential operation failure display', () => {
  it('preserves fixed identity validation reasons and drops arbitrary identity text', () => {
    for (const reason of ['account_id_missing', 'account_id_mismatch', 'user_id_missing', 'email_missing', 'token_account_conflict', 'id_token_invalid']) {
      expect(safeDiagnosticToken(reason)).toBe(reason)
    }
    for (const text of ['user@example.test', 'account_id_mismatch user@example.test', 'token private', 'workspace-actual-id']) {
      expect(safeDiagnosticToken(text)).toBe('unknown')
    }
  })
  it.each(Object.keys(zh.operationFailure.reasons))('shows %s with its manual action and original time', code => {
    const failure = safeOperationFailure({ code, stage: 'web_login', occurred_at: '2026-10-01T01:02:03Z' })
    const view = mount(View, { props: { failure }, global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { tokenGuardV2: zh } } })] } })
    expect(view.text()).toContain(zh.operationFailure.reasons[code as keyof typeof zh.operationFailure.reasons])
    expect(view.text()).toContain(zh.operationFailure.actions[failure.action as keyof typeof zh.operationFailure.actions])
    expect(view.text()).toContain('web_login')
    expect(view.text()).toContain(new Date('2026-10-01T01:02:03Z').toLocaleString())
    expect(view.find('details').exists()).toBe(true)
    expect(Object.keys(en.operationFailure.reasons)).toEqual(Object.keys(zh.operationFailure.reasons))
  })

  it('reads only safe legacy re-login details and prefers the structured failure', () => {
    const error = 'local_protocol_failed stage=web_login reason=security_check elapsed_ms=867 exit=1'
    const task = { status: 'failed', error }
    expect(taskOperationFailure(task)).toMatchObject({ code: 'security_check', stage: 'web_login', action: 'review_authorization' })
    expect(taskOperationFailure({ ...task, error: 'local_protocol_failed stage=session_select reason=session_unavailable elapsed_ms=15 exit=1' })).toMatchObject({ code: 'requires_relogin', stage: 'session_select' })
    expect(taskOperationFailure({ ...task, error: 'account_retired' })?.code).toBe('account_retired')
    expect(taskOperationFailure({ ...task, failure: safeOperationFailure({ code: 'runtime_error' }) })).toMatchObject({ code: 'runtime_error', action: 'check_worker' })
    for (const invalid of [error + ' synthetic-private', error.replace('867', '9999999'), error.replace('web_login', 'private_stage')]) {
      expect(taskOperationFailure({ ...task, error: invalid })).toMatchObject({ code: 'unknown', stage: 'unknown' })
    }
  })

  it('drops all arbitrary values, unrecorded time and sensitive text', () => {
    const view = mount(View, { props: { failure: { code: 'synthetic-private', category: 'account_deleted', stage: 'password synthetic-private', action: 'token synthetic-private', occurred_at: 'https://example.test/?cookie=synthetic-private' } }, global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { tokenGuardV2: zh } } })] } })
    expect(view.text()).toContain('未知异常')
    expect(view.text()).toContain('时间未记录')
    expect(view.text()).not.toContain('synthetic-private')
    expect(view.text()).not.toContain('账号已删除')
  })
})
