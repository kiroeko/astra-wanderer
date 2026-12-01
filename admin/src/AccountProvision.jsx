import React, { useRef } from 'react';
import { Card, PageStatus, usePage } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

export function AccountProvision({ api, action, accountsPath, onClose, onCreated }) {
  const { t } = useLocale();
  const templates = usePage(api, accountsPath + '/starter-templates');
  const lastRequest = useRef(null);

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const body = {
      username: String(fields.get('username')).trim().toLowerCase(),
      display_name: String(fields.get('display_name')).trim(),
      password: String(fields.get('password')),
      starter_template: String(fields.get('starter_template')),
      email: String(fields.get('email')).trim(),
      reason: String(fields.get('reason')).trim(),
    };
    const fingerprint = JSON.stringify(body);
    if (lastRequest.current?.fingerprint !== fingerprint) {
      lastRequest.current = { fingerprint, key: crypto.randomUUID() };
    }
    action({
      title: { key: 'account.provision' },
      target: { key: 'account.provisionTarget', values: { username: body.username, name: body.display_name } },
      method: 'POST', path: accountsPath, body, requestKey: lastRequest.current.key,
      onSuccess: ({ account }) => {
        onCreated(account.id);
        return { key: 'account.provisioned', values: { username: account.username } };
      },
    });
  }

  return <Card title={t('account.provision')}
    action={<button className="secondary" onClick={onClose}>{t('common.cancel')}</button>}>
    <PageStatus page={templates} />
    {templates.data?.length === 0 && <p className="details" role="status">{t('account.noStarterTemplates')}</p>}
    {templates.data?.length > 0 && <form className="details inline-form" onSubmit={submit}>
      <label>{t('staff.username')}<input name="username" autoComplete="off" autoCapitalize="none" spellCheck={false}
        pattern="[A-Za-z0-9_.\x2D]{3,32}" minLength={3} maxLength={32} required autoFocus /></label>
      <label>{t('account.displayName')}<input name="display_name" maxLength={64} required /></label>
      <label>{t('account.initialPassword')}<input name="password" type="password" autoComplete="new-password" minLength={12} maxLength={256} required /></label>
      <label>{t('account.recoveryEmailOptional')}<input name="email" type="email" maxLength={254} autoComplete="off" /></label>
      <label>{t('account.starterTemplate')}<select name="starter_template" required>
        {templates.data.map((item) => <option key={item.key} value={item.key}>{item.name}</option>)}
      </select></label>
      <label>{t('account.reason')}<input name="reason" maxLength={160} required /></label>
      <button className="primary">{t('account.provision')}</button>
    </form>}
  </Card>;
}
