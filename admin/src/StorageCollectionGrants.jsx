import React, { useState } from 'react';
import { Card, PageStatus, usePage } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const path = '/v1/admin/storage/grants';
const accountPattern = '[A-Za-z0-9_.\\u002d]+';

export function StorageCollectionGrants({ api, collections, action, refreshKey }) {
  const { t, locale } = useLocale();
  const [account, setAccount] = useState('');
  const [lookup, setLookup] = useState({ id: '', sequence: 0 });
  const [validation, setValidation] = useState('');
  const [collection, setCollection] = useState('');
  const [reason, setReason] = useState('');
  const target = lookup.id ? path + '/' + encodeURIComponent(lookup.id) : null;
  const page = usePage(api, target, refreshKey + '/' + lookup.sequence);
  const assigned = page.data?.collections;
  const choices = [...new Set([...collections.map(({ key }) => key), ...(assigned ?? [])])].sort();
  const revoking = assigned?.includes(collection);
  const list = assigned?.length ? new Intl.ListFormat(locale, { type: 'unit' }).format(assigned) : '';

  function submit(event) {
    event.preventDefault();
    if (!assigned || !collection) return;
    const why = reason.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!why || [...why].length > 160 || /[\x00\p{Surrogate}]/u.test(why)) {
      setValidation('account.invalidReason');
      return;
    }
    action({
      title: { key: revoking ? 'storage.grants.revokeTitle' : 'storage.grants.grantTitle' },
      target: { key: 'storage.grants.target', values: { account: lookup.id, collection } },
      path: target + '/' + encodeURIComponent(collection),
      method: revoking ? 'DELETE' : 'PUT',
      requestKey: crypto.randomUUID(),
      destructive: Boolean(revoking),
      body: { reason: why },
      onSuccess: (receipt) => {
        setReason('');
        setValidation('');
        if (!receipt.changed) return { key: 'storage.grants.already' };
        return { key: revoking ? 'storage.grants.revoked' : 'storage.grants.granted' };
      },
    });
  }

  return <Card title={t('storage.grants.title')}>
    <div className="details">
      <form className="inline-form" onSubmit={(event) => {
        event.preventDefault();
        setCollection('');
        setReason('');
        setValidation('');
        setLookup((last) => ({ id: account.trim(), sequence: last.sequence + 1 }));
      }}>
        <label>{t('storage.grants.account')}<input value={account} required maxLength={64} pattern={accountPattern}
          onChange={(event) => setAccount(event.target.value)} /></label>
        <button className="secondary">{t('storage.grants.lookup')}</button>
      </form>
      <PageStatus page={page} />
      {validation && <p className="notice error" role="alert">{t(validation)}</p>}
      {assigned && <>
        <p>{list ? t('storage.grants.assigned', { list }) : t('storage.grants.none')}</p>
        <form className="storage-editor" onSubmit={submit}>
          <div className="storage-fields">
            <label>{t('storage.collection')}<select aria-label={t('storage.collection')} required value={collection}
              onChange={(event) => { setCollection(event.target.value); setValidation(''); }}>
              <option value="">{t('storage.chooseCollection')}</option>
              {choices.map((key) => <option key={key} value={key}>{key}</option>)}
            </select></label>
            <label>{t('storage.reason')}<input required maxLength={320} value={reason}
              onChange={(event) => { setReason(event.target.value); setValidation(''); }} /></label>
          </div>
          <div className="button-row"><button className={revoking ? 'danger' : 'secondary'}>
            {t(revoking ? 'storage.grants.revoke' : 'storage.grants.grant')}</button></div>
        </form>
      </>}
    </div>
  </Card>;
}
