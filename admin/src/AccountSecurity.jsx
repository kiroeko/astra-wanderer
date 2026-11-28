import React, { useState } from 'react';
import { Badge, Card, PageStatus, Table, usePage } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const providerName = (key) => key === 'steam' ? 'Steam' : key;

export function AccountSecurity({ account, api, path, action, showBindings, canUnlink, canRevoke, refreshKey }) {
  const { t } = useLocale();
  const [opened, setOpened] = useState(false);
  const [command, setCommand] = useState(null);
  const [error, setError] = useState('');
  const bindingsPath = path + '/platform-identities';
  const page = usePage(api, opened && showBindings ? bindingsPath : null, refreshKey);
  const binding = command?.binding;
  const revoking = command?.kind === 'revoke';

  function select(next) {
    setCommand(next);
    setError('');
  }

  function submit(event) {
    event.preventDefault();
    const reason = String(new FormData(event.currentTarget).get('reason')).replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }
    const values = { name: account.display_name, id: account.id };
    action({
      title: { key: revoking ? 'accountSecurity.revokeAll' : 'accountSecurity.unlinkTitle' },
      requestKey: crypto.randomUUID(),
      destructive: true,
      target: revoking ? { key: 'accountSecurity.revokeEffect', values }
        : { key: 'accountSecurity.unlinkEffect', values: { ...values, provider: providerName(binding.provider), channel: binding.external_id } },
      method: revoking ? 'POST' : 'DELETE',
      path: revoking ? path + '/game-sessions/revoke' : bindingsPath + '/' + encodeURIComponent(binding.provider),
      body: revoking ? { reason } : { revision: binding.revision, reason },
      onSuccess: (receipt) => {
        select(null);
        return { key: revoking ? 'accountSecurity.revoked' : 'accountSecurity.unlinked', values: { count: receipt.revoked_sessions } };
      },
      onError: (failure) => {
        if (!binding || failure.status !== 409 || failure.code !== 'conflict') return false;
        select(null);
        page.refresh();
        setError('accountSecurity.bindingChanged');
        return true;
      },
    });
  }

  return <Card title={t('accountSecurity.title')}>
    <div className="details">
      <div className="button-row">
        {showBindings && <button className="secondary" aria-expanded={opened} onClick={() => {
          setOpened(!opened);
          if (binding) select(null);
        }}>{t(opened ? 'accountSecurity.hideBindings' : 'accountSecurity.showBindings')}</button>}
        {canRevoke && <button className="secondary" onClick={() => select({ kind: 'revoke' })}>{t('accountSecurity.revokeAll')}</button>}
      </div>
      {(revoking ? canRevoke : binding && canUnlink && showBindings) && <form className="inline-form" onSubmit={submit}
        key={revoking ? 'revoke' : binding.revision}>
        <label>{revoking ? t('accountSecurity.revokeReason') : t('accountSecurity.unlinkReason', { provider: providerName(binding.provider) })}
          <input name="reason" maxLength={320} required autoFocus /></label>
        <button className="danger">{t(revoking ? 'accountSecurity.reviewRevoke' : 'accountSecurity.reviewUnlink')}</button>
        <button type="button" className="secondary" onClick={() => select(null)}>{t('common.cancel')}</button>
      </form>}
      {error && <p className="notice error" role="alert">{t(error)}</p>}
    </div>
    {opened && showBindings && <>
      <PageStatus page={page} />
      {page.data && <Table headers={['accountSecurity.channel', 'accountSecurity.externalId', 'accountSecurity.status',
        ...(canUnlink ? ['accountSecurity.action'] : [])].map((key) => t(key))}
        empty={t('accountSecurity.noBindings')} rows={page.data.bindings.map((row) => <tr key={row.provider}>
          <td>{providerName(row.provider)}</td><td className="mono identifier">{row.external_id}</td>
          <td><Badge tone={row.enabled ? 'green' : 'neutral'}>{t(row.enabled ? 'accountSecurity.enabled' : 'accountSecurity.disabled')}</Badge></td>
          {canUnlink && <td><button className="secondary" onClick={() => select({ kind: 'unlink', binding: row })}>
            {t('accountSecurity.unlinkProvider', { provider: providerName(row.provider) })}</button></td>}
        </tr>)} />}
    </>}
  </Card>;
}
