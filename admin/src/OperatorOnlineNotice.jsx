import React, { useRef, useState } from 'react';
import { useLocale } from './i18n/LocaleProvider.jsx';

function readRecipients(raw) {
  const ids = raw.trim().split(/[,\s]+/u);
  if (ids.length > 64 || new Set(ids).size !== ids.length || !ids.every((id) => /^[A-Za-z0-9_.-]{1,64}$/.test(id))) {
    return null;
  }
  return ids.sort();
}

export function OperatorOnlineNotice({ action }) {
  const { t, number } = useLocale();
  const [audience, setAudience] = useState('accounts');
  const [recipientIDs, setRecipientIDs] = useState('');
  const [error, setError] = useState('');
  const form = useRef(null);
  const panel = useRef(null);
  const summary = useRef(null);
  const intent = useRef(null);

  function review(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const accounts = audience === 'accounts' ? readRecipients(recipientIDs) : undefined;
    if (accounts === null) {
      setError('onlineNotice.invalidAccounts');
      return;
    }
    const title = String(fields.get('title')).trim();
    const body = String(fields.get('body')).trim();
    const reason = String(fields.get('reason')).trim();
    if (!title || [...title].length > 100 || !body || [...body].length > 1000 ||
      /[\x00\p{Surrogate}]/u.test(title + body) || new TextEncoder().encode(JSON.stringify({ title, body })).length > 4096) {
      setError('onlineNotice.invalidMessage');
      return;
    }
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }
    setError('');
    const payload = { audience, account_ids: accounts, title, body, reason };
    const shape = JSON.stringify(payload);
    if (intent.current?.shape !== shape) intent.current = { shape, key: crypto.randomUUID() };
    action({
      title: { key: 'onlineNotice.title' },
      target: accounts
        ? { key: 'onlineNotice.confirmAccounts', values: { title, count: number(accounts.length) } }
        : { key: 'onlineNotice.confirmAll', values: { title } },
      path: '/v1/admin/notifications/online', method: 'POST', body: payload,
      requestKey: intent.current.key, refreshGlobal: false,
      onSuccess: ({ queued_feeds }) => {
        intent.current = null;
        form.current?.reset();
        setAudience('accounts');
        setRecipientIDs('');
        if (panel.current) panel.current.open = false;
        requestAnimationFrame(() => summary.current?.focus());
        return { key: 'onlineNotice.queued', values: { count: number(queued_feeds) } };
      },
    });
  }

  return <details className="details" ref={panel}>
    <summary ref={summary}>{t('onlineNotice.title')}</summary>
    <form className="operator-message-form" ref={form} onSubmit={review} onChange={() => setError('')}>
      <p className="operator-message-help">{t('onlineNotice.effect')}</p>
      <label>{t('notice.audience')}<select value={audience} onChange={(event) => setAudience(event.target.value)}>
        <option value="accounts">{t('onlineNotice.accounts')}</option>
        <option value="all">{t('onlineNotice.all')}</option>
      </select></label>
      {audience === 'accounts' && <label>{t('onlineNotice.accountIds')}
        <textarea name="account_ids" value={recipientIDs} rows={3} maxLength={4160} placeholder={t('onlineNotice.accountHint')}
          required onChange={(event) => setRecipientIDs(event.target.value)} />
      </label>}
      <label>{t('notice.title')}<input name="title" required maxLength={200} /></label>
      <label>{t('notice.body')}<textarea name="body" rows={4} required maxLength={2000} /></label>
      <label>{t('account.reason')}<input name="reason" required maxLength={320} /></label>
      {error && <p className="notice error" role="alert">{t(error)}</p>}
      <button className="primary">{t('onlineNotice.review')}</button>
    </form>
  </details>;
}
