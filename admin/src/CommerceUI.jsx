import React, { useRef, useState } from 'react';
import { exactAmount } from './operatorEconomy.js';
import { hasMessage } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

export const commerceKeyPattern = '[A-Za-z0-9_.\\u002d]+';
export const providerName = (provider) => provider === 'steam' ? 'Steam' : provider;

export function commerceAmount({ amount, currency }, number) {
  return amount == null || !currency ? '—' : number(exactAmount(amount)) + ' ' + currency;
}

export function commerceLabel(t, namespace, value) {
  if (!value) return '—';
  const label = namespace + '.' + value;
  return hasMessage(label) ? t(label) : value;
}

export function CommerceReasonAction({ label, reviewLabel, action, request }) {
  const { t } = useLocale();
  const [editing, setEditing] = useState(false);
  const [error, setError] = useState(false);
  const intent = useRef(null);

  function review(event) {
    event.preventDefault();
    const reason = String(new FormData(event.currentTarget).get('reason')).trim();
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError(true);
      return;
    }
    setError(false);
    if (intent.current?.reason !== reason) intent.current = { reason, key: crypto.randomUUID() };
    action({
      ...request, title: { key: label }, method: 'POST', body: { reason }, requestKey: intent.current.key, refreshGlobal: false,
      onSuccess: (receipt) => {
        intent.current = null;
        setEditing(false);
        return request.onSuccess(receipt);
      },
    });
  }

  if (!editing) return <button className="secondary" type="button" onClick={() => setEditing(true)}>{t(label)}</button>;
  return <form className="inline-form" onSubmit={review}>
    <label>{t('account.reason')}<input name="reason" maxLength={320} required autoFocus onChange={() => setError(false)} /></label>
    <button className="primary">{t(reviewLabel)}</button>
    <button className="secondary" type="button" onClick={() => { setEditing(false); setError(false); }}>{t('common.cancel')}</button>
    {error && <p className="notice error" role="alert">{t('account.invalidReason')}</p>}
  </form>;
}
