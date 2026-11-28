import { useCallback, useRef, useState } from 'react';

const endpoint = (import.meta.env.VITE_API_URL || '').replace(/\/+$/, '');
const messages = {
  unauthorized: '请检查账号和密码，或重新登录。',
  forbidden: '当前账号无权执行此操作。',
  invalid: '请检查输入内容。',
  not_found: '找不到对应记录。',
  room_closed: '房间已关闭。',
  room_locked: '节点正在排空，房间暂停接收新玩家。',
  host_unavailable: '房间宿主暂时不可用。',
  conflict: '请求与现有记录冲突，请核对当前状态。',
  tournament_canceled: '赛事已取消。',
  tournament_settled: '赛事已结算。',
  busy: '请求较多，请稍后再试。',
  account_export_too_large: '账号数据超出单次导出的大小上限。',
  storage_import_too_large: '存档文件超出单次导入的大小或行数上限。',
  storage_import_invalid: '请检查存档文件格式。',
  timeout: '服务未在规定时间内响应。',
  invalid_reset_code: '重置码无效或已过期。',
  last_login_identity: '此账号需要保留至少一种登录方式。',
  invalid_operator_invitation: '邀请无效或已过期，请联系管理员重新签发。',
  stale_room_epoch: '房间实例已变化，请重新获取摘要。',
  cpu_profile_disabled: '此节点未启用 CPU 采样。',
  cpu_profile_busy: '已有 CPU 采样正在进行。',
  cpu_profile_cooldown: 'CPU 采样尚在冷却，请稍后重试。',
  cpu_profile_not_ready: '采样文件尚未生成。',
  cpu_profile_unavailable: '此节点暂时无法进行 CPU 采样。',
  mfa_required: '请输入验证器代码或恢复码。',
  mfa_setup_required: '请绑定验证器后再登录。',
  mfa_unavailable: '当前节点无法提供运营验证器服务。',
  operator_password_change_required: '管理员已发起密码重置，请输入运营重置码。',
  password_recovery_unavailable: '当前服务器未开启邮件找回。',
};

class ApiError extends Error {
  constructor(status, code, detail) {
    super(detail || messages[code] || '运营接口暂时不可用，请检查服务状态。');
    this.status = status;
    this.code = code;
  }
}

function configDefinitions(text) {
  const definitions = JSON.parse(text);
  // Keep the server's numeric literals when copying a default into the JSON editor.
  // Older browsers can still author JSON without pre-filling a rounded number.
  if (typeof JSON.rawJSON !== 'function') return definitions;
  const exact = JSON.parse(text, (_key, value, context) =>
    typeof value === 'number' ? JSON.rawJSON(context.source) : value);
  return definitions.map((item, i) => ({ ...item,
    defaultJSON: JSON.stringify(exact[i].default_value, null, 2),
    schemaJSON: JSON.stringify(exact[i].schema, null, 2),
  }));
}

async function send(path, { token, method = 'GET', body, rawBody, requestKey, responseType, signal,
  timeoutMs = responseType === 'blob' ? 35000 : 9000 } = {}) {
  const headers = { Accept: 'application/json' };
  if (token) headers.Authorization = `Bearer ${token}`;
  if (body !== undefined || rawBody !== undefined) headers['Content-Type'] = 'application/json';
  if (requestKey) headers['Idempotency-Key'] = requestKey;
  let result;
  try {
    const deadline = AbortSignal.timeout(timeoutMs);
    result = await fetch(endpoint + path, {
      method, headers, body: rawBody ?? JSON.stringify(body),
      cache: 'no-store', redirect: 'error', signal: signal ? AbortSignal.any([signal, deadline]) : deadline,
    });
  } catch {
    throw new Error('无法连接运营服务，请检查 Go 服务和 API 地址。');
  }
  if (result.status === 204) return null;
  if (result.ok && responseType === 'text') return result.text();
  if (result.ok && responseType === 'blob') {
    return result.blob().catch(() => { throw new Error('下载中断，请重新导出。'); });
  }
  if (result.ok && path === '/v1/admin/config-definitions') return configDefinitions(await result.text());
  const data = await result.json().catch(() => null);
  if (!result.ok || data === null) {
    const safeDetail = path === '/v1/admin/configs' && method === 'POST' && data?.code === 'invalid' ||
      ['/v1/admin/storage/import/preview', '/v1/admin/storage/import'].includes(path) && data?.code === 'storage_import_invalid';
    const detail = safeDetail && typeof data.message === 'string' ? data.message : undefined;
    throw new ApiError(result.status, data?.code, detail);
  }
  return data;
}

export function useOperatorSession() {
  const [session, setSession] = useState(null);
  const current = useRef(null);
  const refreshing = useRef(null);

  const replace = useCallback((value) => {
    current.current = value;
    setSession(value);
  }, []);

  const login = useCallback(async (identifier, password, code) => {
    const result = await send('/v1/admin/sessions', { method: 'POST', body: { identifier, password, code: code || undefined } });
    replace(result);
  }, [replace]);

  const api = useCallback(async (path, options) => {
    let active = current.current;
    if (!active) throw new ApiError(401, 'unauthorized');
    if (Date.parse(active.access_expires) <= Date.now() + 15000) {
      const previous = active;
      const pending = refreshing.current || send('/v1/sessions/refresh', {
        method: 'POST', body: { refresh_token: previous.refresh_token },
      });
      refreshing.current = pending;
      try {
        active = await pending;
        if (current.current === previous) replace(active);
      } catch (error) {
        if (current.current === previous && error.status === 401) replace(null);
        throw error;
      } finally {
        if (refreshing.current === pending) refreshing.current = null;
      }
    }
    if (current.current !== active) throw new ApiError(401, 'unauthorized');
    try {
      return await send(path, { ...options, token: active.access_token });
    } catch (error) {
      if (error.status === 401 && current.current === active) replace(null);
      throw error;
    }
  }, [replace]);

  const logout = useCallback(async () => {
    try { await api('/v1/admin/sessions/current', { method: 'DELETE' }); }
    finally { replace(null); }
  }, [api, replace]);

  async function requestPasswordReset(email) {
    await send('/v1/accounts/password-reset/requests', { method: 'POST', body: { email } });
  }

  async function resetPassword(code, password) {
    await send('/v1/accounts/password-reset', { method: 'POST', body: { code, password } });
  }

  function beginEnrollment(identifier, password) {
    return send('/v1/admin/mfa/enrollment', { method: 'POST', body: { identifier, password } });
  }

  function confirmEnrollment(challenge, code) {
    return send('/v1/admin/mfa/enrollment/confirm', { method: 'POST', body: { challenge, code } });
  }

  function resetOperatorPassword(code, password) {
    return send('/v1/admin/password-reset', { method: 'POST', body: { code, password } });
  }

  function redeemOperatorInvitation(code, password) {
    return send('/v1/admin/staff/invitations/redeem', { method: 'POST', body: { code, password } });
  }

  return { session, login, logout, api, requestPasswordReset, resetPassword, resetOperatorPassword, redeemOperatorInvitation,
    beginEnrollment, confirmEnrollment, finishEnrollment: replace };
}
