import { useCallback, useRef, useState } from 'react';
import { legacyErrorMessage } from './i18n/catalog.js';

const endpoint = (import.meta.env.VITE_API_URL || '').replace(/\/+$/, '');
class ApiError extends Error {
  constructor(status, code, detail) {
    super(legacyErrorMessage(code, detail));
    this.status = status;
    this.code = code ?? 'unknown';
    this.detail = detail;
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
    throw new ApiError(0, 'network');
  }
  if (result.status === 204) return null;
  if (result.ok && responseType === 'text') return result.text();
  if (result.ok && responseType === 'blob') {
    return result.blob().catch(() => { throw new ApiError(0, 'download'); });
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
