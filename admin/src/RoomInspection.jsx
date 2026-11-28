import React, { useState } from 'react';
import { Table } from './OperatorUI.jsx';

export function RoomInspection({ roomId, canReadState, api }) {
  const [snapshot, setSnapshot] = useState(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function inspect(section) {
    setBusy(true);
    setError('');
    const query = new URLSearchParams();
    if (section !== 'summary') {
      query.set('epoch', snapshot.epoch);
      if (section === 'state' || snapshot.state) query.set('state', '1');
      if (section === 'actions' || snapshot.action_catalog) query.set('actions', '1');
    }
    try {
      const search = query.size ? `?${query}` : '';
      setSnapshot(await api(`/v1/admin/rooms/${encodeURIComponent(roomId)}/inspect${search}`));
    } catch (failure) {
      setError(failure.message);
      setSnapshot(null);
    } finally {
      setBusy(false);
    }
  }

  const catalog = canReadState ? snapshot?.action_catalog : undefined;
  return <section className="details"><div className="button-row">
    <button className="secondary" disabled={busy} onClick={() => inspect('summary')}>{snapshot ? '刷新房间检查' : '检查房间'}</button>
    {snapshot?.state_available && canReadState && <button className="secondary" disabled={busy} onClick={() => inspect('state')}>读取公开状态</button>}
    {snapshot && canReadState && <button className="secondary" disabled={busy} onClick={() => inspect('actions')}>查看网络动作</button>}
  </div>
    {error && <p className="notice error" role="alert">{error}</p>}
    {snapshot && <><dl className="key-values">
      <div><dt>房间实例</dt><dd className="mono">{snapshot.epoch}</dd></div><div><dt>采样 tick</dt><dd>{snapshot.tick}</dd></div>
      <div><dt>实体</dt><dd>{snapshot.actor_count}</dd></div><div><dt>状态记录</dt><dd>{snapshot.record_count}</dd></div>
      <div><dt>区域记录</dt><dd>{snapshot.regional_record_count}</dd></div>
    </dl>{canReadState && snapshot.state && <pre className="room-inspection-state">{JSON.stringify(snapshot.state, null, 2)}</pre>}
      {canReadState && snapshot.truncated?.length > 0 && <p>已截断字段 {snapshot.truncated.join('、')}</p>}
    </>}
    {catalog && (catalog.restricted ? <Table headers={['动作编号', '名称', '插件', '登记载荷大小（字节）']}
      empty="此房间没有登记网络动作"
      rows={catalog.actions.map((action) => <tr key={action.kind}>
        <td className="mono">{action.kind}</td><td>{action.name || '—'}</td><td>{action.plugin || '—'}</td>
        <td>{action.payload_bytes?.join('、') ?? '由玩法验证'}</td>
      </tr>)} /> : <p>此房间的网络动作由玩法直接处理。</p>)}
  </section>;
}
