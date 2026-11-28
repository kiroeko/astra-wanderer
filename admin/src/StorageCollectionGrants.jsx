import React, { useEffect, useState } from 'react';
import { Card } from './OperatorUI.jsx';

const path = '/v1/admin/storage/grants';
const accountPattern = '[A-Za-z0-9_.\\u002d]+';

export function StorageCollectionGrants({ api, collections, action, refreshKey }) {
  const [account, setAccount] = useState('');
  const [lookup, setLookup] = useState({ id: '', sequence: 0 });
  const [assigned, setAssigned] = useState(null);
  const [failure, setFailure] = useState('');
  const [collection, setCollection] = useState('');
  const [reason, setReason] = useState('');
  const target = lookup.id ? `${path}/${encodeURIComponent(lookup.id)}` : '';

  useEffect(() => {
    if (!target) return;
    let active = true;
    setAssigned(null);
    setFailure('');
    api(target).then((value) => {
      if (active) setAssigned(value.collections);
    }).catch((error) => { if (active) setFailure(error.message); });
    return () => { active = false; };
  }, [api, target, lookup.sequence, refreshKey]);

  const choices = [...new Set([...collections.map(({ key }) => key), ...(assigned ?? [])])].sort();
  const revoking = assigned?.includes(collection);

  function submit(event) {
    event.preventDefault();
    if (!assigned || !collection) return;
    const why = reason.trim();
    if (!why || Array.from(why).length > 160) { setFailure('请输入 1–160 个字符的操作原因。'); return; }
    action({ title: revoking ? '撤销存档集合权限' : '授予存档集合权限', target: `${lookup.id} · ${collection}`,
      path: `${target}/${encodeURIComponent(collection)}`, method: revoking ? 'DELETE' : 'PUT', requestKey: crypto.randomUUID(),
      body: { reason: why }, onSuccess: (receipt) => {
        setReason('');
        if (!receipt.changed) return '该集合权限已处于目标状态。';
        return revoking ? '集合权限已撤销。' : '集合权限已授予。';
      },
    });
  }

  return <Card title="存档集合授权">
    <div className="details">
      <form className="button-row" onSubmit={(event) => {
        event.preventDefault();
        setCollection('');
        setReason('');
        setLookup((last) => ({ id: account.trim(), sequence: last.sequence + 1 }));
      }}>
        <label>运营账号 ID <input value={account} required maxLength={64} pattern={accountPattern} onChange={(event) => setAccount(event.target.value)} /></label>
        <button className="secondary">查看授权</button>
      </form>
      {failure && <p className="notice error" role="alert">{failure}</p>}
      {target && !failure && assigned === null && <p role="status">正在读取集合权限…</p>}
      {assigned && <>
        <p>已授权集合 · {assigned.length ? assigned.join('、') : '无'}</p>
        <form className="storage-filters" onSubmit={submit}>
          <div className="storage-fields">
            <label>集合<select required value={collection} onChange={(event) => setCollection(event.target.value)}>
              <option value="">选择集合</option>
              {choices.map((key) => <option key={key} value={key}>{key}</option>)}
            </select></label>
            <label>操作原因<input required maxLength={320} value={reason} onChange={(event) => setReason(event.target.value)} /></label>
          </div>
          <button className={revoking ? 'danger' : 'secondary'}>{revoking ? '撤销集合权限' : '授予集合权限'}</button>
        </form>
      </>}
    </div>
  </Card>;
}
