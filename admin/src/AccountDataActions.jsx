import React, { useEffect, useRef, useState } from 'react';
import { Badge, Card } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

export function AccountDataActions({ account, api, action, path, canExport, canDelete, onDeletion }) {
  const { t, errorText } = useLocale();
  const [operation, setOperation] = useState('');
  const [error, setError] = useState(null);
  const [exporting, setExporting] = useState(false);
  const deleteIntent = useRef(null);
  const deleting = operation === 'delete';
  const canUseOperation = deleting ? canDelete : operation === 'export' && canExport;

  function choose(operation) {
    setError(null);
    setOperation(operation);
  }

  async function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason')).trim();
    setError(null);
    if (!reason || [...reason].length > 160) {
      setError({ key: 'account.invalidReason' });
      return;
    }
    if (deleting) {
      const confirmAccountId = String(fields.get('confirm_account_id')).trim();
      if (confirmAccountId !== account.id) {
        setError({ key: 'accountArchive.confirmMismatch' });
        return;
      }
      if (deleteIntent.current?.reason !== reason) deleteIntent.current = { reason, key: crypto.randomUUID() };
      action({
        title: { key: 'accountData.deletePermanent' },
        target: { key: 'accountData.deleteTarget', values: { name: account.display_name, id: account.id } },
        path, method: 'DELETE', requestKey: deleteIntent.current.key, destructive: true,
        body: { confirm_account_id: confirmAccountId, reason },
        onSuccess: (receipt) => {
          onDeletion(account.id, receipt);
          return { key: 'accountData.deleteSubmitted' };
        },
      });
      return;
    }

    setExporting(true);
    try {
      const archive = await api(`${path}/export`, { method: 'POST', body: { reason }, responseType: 'blob' });
      const url = URL.createObjectURL(archive);
      const link = document.createElement('a');
      link.href = url;
      link.download = `astra-account-${account.id}-v1.json`;
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      setOperation('');
    } catch (failure) {
      setError({ failure });
    } finally {
      setExporting(false);
    }
  }

  if (!canExport && !canDelete) return null;
  if (!canUseOperation) return <div className="button-row">
    {canExport && <button className="secondary" onClick={() => choose('export')}>{t('accountData.export')}</button>}
    {canDelete && <button className="danger" onClick={() => choose('delete')}>{t('accountData.delete')}</button>}
  </div>;

  return <>
    <form className="inline-form" onSubmit={submit} key={operation}>
      {deleting && <label>{t('accountArchive.confirmAccount')}<input name="confirm_account_id" maxLength={64}
        autoComplete="off" spellCheck={false} required /></label>}
      <label>{t(deleting ? 'accountData.deleteReason' : 'accountData.exportReason')}
        <input name="reason" maxLength={320} disabled={exporting} required /></label>
      <button className={deleting ? 'danger' : 'primary'} disabled={exporting}>
        {t(deleting ? 'accountData.reviewDeletion' : exporting ? 'accountData.exporting' : 'accountData.download')}</button>
      <button type="button" className="secondary" disabled={exporting} onClick={() => choose('')}>{t('common.cancel')}</button>
    </form>
    {error && <p className="notice error" role="alert">{error.key ? t(error.key) : errorText(error.failure)}</p>}
  </>;
}

export function AccountDeletionTracker({ api, accountsPath, tracking, onTrack, onClose }) {
  const { t, time, errorText } = useLocale();
  const account = tracking.id;
  const [result, setResult] = useState(null);
  const current = result?.tracking === tracking ? result : {};
  const receipt = current.receipt ?? tracking.receipt;

  useEffect(() => {
    if (!account || tracking.receipt?.state === 'complete') return;
    let active = true;
    let timer;
    async function check() {
      try {
        const receipt = await api(`${accountsPath}/${encodeURIComponent(account)}/deletion`);
        if (!active) return;
        setResult({ tracking, receipt });
        if (receipt.state === 'pending') timer = setTimeout(check, 2000);
      } catch (error) {
        if (!active) return;
        setResult((previous) => ({ tracking, receipt: previous?.tracking === tracking ? previous.receipt : undefined,
          error }));
      }
    }
    check();
    return () => { active = false; clearTimeout(timer); };
  }, [account, accountsPath, api, tracking]);

  return <Card title={t('accountData.tracker')} action={<button className="secondary" onClick={onClose}>{t('common.close')}</button>}>
    <div className="details">
      <form className="inline-form" onSubmit={(event) => {
        event.preventDefault();
        const id = String(new FormData(event.currentTarget).get('account_id')).trim();
        onTrack({ id });
      }}>
        <label>{t('accountData.accountId')}<input key={account || ''} name="account_id" defaultValue={account || ''} maxLength={64}
          pattern="[A-Za-z0-9_.\u002d]+" autoComplete="off" spellCheck={false} required /></label>
        <button className="secondary">{t('accountData.checkStatus')}</button>
      </form>
      {account && !receipt && !current.error && <p role="status">{t('common.loading')}</p>}
      {receipt && <div role="status" className="button-row">
        <Badge tone={receipt.state === 'complete' ? 'green' : 'amber'}>
          {t(receipt.state === 'complete' ? 'accountData.deleted' : 'accountData.deleting')}
        </Badge>
        <span>{t('accountData.requestedAt')} <time dateTime={receipt.requested_at}>{time(receipt.requested_at, true)}</time></span>
        {receipt.completed_at && <span>{t('accountData.completedAt')} <time dateTime={receipt.completed_at}>{time(receipt.completed_at, true)}</time></span>}
      </div>}
      {current.error && <div className="button-row">
        <p className="notice error" role="alert">
          {current.error.status === 404 ? t('accountData.deletionMissing') : errorText(current.error)}
        </p>
        <button className="secondary" onClick={() => onTrack({ id: account, receipt })}>{t('common.retry')}</button>
      </div>}
    </div>
  </Card>;
}
