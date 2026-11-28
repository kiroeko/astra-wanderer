import React, { useEffect, useState } from 'react';
import { Badge, Card, formatTime } from './OperatorUI.jsx';

export function AccountDataActions({ account, api, action, path, canExport, canDelete, onDeletion }) {
  const [operation, setOperation] = useState('');
  const [error, setError] = useState('');
  const [exporting, setExporting] = useState(false);
  const deleting = operation === 'delete';
  const canUseOperation = deleting ? canDelete : operation === 'export' && canExport;

  function choose(operation) {
    setError('');
    setOperation(operation);
  }

  async function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason')).trim();
    setError('');
    if (!reason) {
      setError('请输入操作原因。');
      return;
    }
    if (deleting) {
      const confirmAccountId = String(fields.get('confirm_account_id')).trim();
      if (confirmAccountId !== account.id) {
        setError('输入的账号 ID 与当前账号不一致。');
        return;
      }
      action({ title: '永久注销账号', target: `${account.display_name}（${account.id}）将立即退出，账号及角色存档随后清理。`,
        path, method: 'DELETE', requestKey: crypto.randomUUID(), destructive: true, body: { confirm_account_id: confirmAccountId, reason },
        onSuccess: (receipt) => {
          onDeletion(account.id, receipt);
          return '注销申请已提交。';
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
      setError(failure.message);
    } finally {
      setExporting(false);
    }
  }

  if (!canExport && !canDelete) return null;
  if (!canUseOperation) return <div className="button-row">
    {canExport && <button className="secondary" onClick={() => choose('export')}>导出账号数据</button>}
    {canDelete && <button className="danger" onClick={() => choose('delete')}>注销账号</button>}
  </div>;

  return <>
    <form className="inline-form" onSubmit={submit} key={operation}>
      {deleting && <label>输入当前账号 ID<input name="confirm_account_id" maxLength={64} autoComplete="off" spellCheck={false} required /></label>}
      <label>{deleting ? '注销原因' : '导出原因'}<input name="reason" maxLength={160} disabled={exporting} required /></label>
      <button className={deleting ? 'danger' : 'primary'} disabled={exporting}>
        {deleting ? '核对注销申请' : exporting ? '导出中…' : '下载归档'}</button>
      <button type="button" className="secondary" disabled={exporting} onClick={() => choose('')}>取消</button>
    </form>
    {error && <p className="notice error" role="alert">{error}</p>}
  </>;
}

export function AccountDeletionTracker({ api, accountsPath, tracking, onTrack, onClose }) {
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
          error: error.status === 404 ? '未查到仍在保留期内的注销记录。' : error.message }));
      }
    }
    check();
    return () => { active = false; clearTimeout(timer); };
  }, [account, accountsPath, api, tracking]);

  return <Card title="账号注销进度" action={<button className="secondary" onClick={onClose}>关闭</button>}>
    <div className="details">
      <form className="inline-form" onSubmit={(event) => {
        event.preventDefault();
        const id = String(new FormData(event.currentTarget).get('account_id')).trim();
        onTrack({ id });
      }}>
        <label>账号 ID<input key={account || ''} name="account_id" defaultValue={account || ''} maxLength={64}
          pattern="[A-Za-z0-9_.\u002d]+" autoComplete="off" spellCheck={false} required /></label>
        <button className="secondary">查询进度</button>
      </form>
      {account && !receipt && !current.error && <p role="status">查询中…</p>}
      {receipt && <div role="status" className="button-row">
        <Badge tone={receipt.state === 'complete' ? 'green' : 'amber'}>
          {receipt.state === 'complete' ? '已注销' : '清理中'}
        </Badge>
        <span>申请时间 <time dateTime={receipt.requested_at}>{formatTime(receipt.requested_at)}</time></span>
        {receipt.completed_at && <span>完成时间 <time dateTime={receipt.completed_at}>{formatTime(receipt.completed_at)}</time></span>}
      </div>}
      {current.error && <div className="button-row">
        <p className="notice error" role="alert">{current.error}</p>
        <button className="secondary" onClick={() => onTrack({ id: account, receipt })}>重试</button>
      </div>}
    </div>
  </Card>;
}
