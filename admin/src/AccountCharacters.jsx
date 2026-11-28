import React, { useEffect, useState } from 'react';
import { formatTime, Table } from './OperatorUI.jsx';

const encoded = encodeURIComponent;

export function CharacterAssets({ id, api, canGrant, action, refresh }) {
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  const [paging, setPaging] = useState(false);
  const [older, setOlder] = useState(true);
  const path = `/v1/admin/characters/${encoded(id)}`;
  useEffect(() => {
    let active = true;
    setError('');
    setOlder(true);
    api(path).then((snapshot) => { if (active) setData(snapshot); })
      .catch((failure) => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [path, api, refresh]);

  if (!data) return <p className={error ? 'details notice error' : 'details'} role={error ? 'alert' : 'status'}>{error || '正在读取角色…'}</p>;
  const { character, inventory, rewards, ledger } = data;
  const sources = { battle: '战斗', trade: '交易', grant: '运营补发', loot: '探索拾取', farm: '农场收获', tournament: '赛事奖励', purchase: '平台购买' };

  async function nextPage() {
    setPaging(true);
    setError('');
    const before = ledger.at(-1).id;
    try {
      const rows = await api(`${path}/ledger?before=${encoded(before)}`);
      if (rows.length === 0) setOlder(false);
      else setData((current) => current.ledger.at(-1)?.id === before ?
        { ...current, ledger: [...current.ledger, ...rows] } : current);
    } catch (failure) { setError(failure.message); }
    finally { setPaging(false); }
  }

  function requestGrant(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const gold = Number(fields.get('gold'));
    const quantity = Number(fields.get('quantity'));
    const key = String(fields.get('item')).trim();
    const reason = String(fields.get('reason')).trim();
    const requestKey = String(fields.get('request')).trim();
    if ((!gold && !quantity) || Boolean(key) !== Boolean(quantity) || !reason) {
      setError('请输入补发数量和原因。填写物品时，请同时指定物品键和数量。');
      return;
    }
    setError('');
    const items = quantity ? `，${key} × ${quantity}` : '';
    action({ title: '补发资产', target: `${character.name} · ${gold} 金币${items} · ${reason}`,
      path: `${path}/grants`, method: 'POST', body: { gold, item: { key, quantity }, reason }, requestKey,
      onSuccess: (receipt) => `补发已入账。收据 ${receipt.id}` });
  }

  return <div className="details character-assets">
    {error && <p className="notice error" role="alert">{error}</p>}
    <dl className="key-values"><div><dt>角色 ID</dt><dd className="mono identifier">{id}</dd></div>
      <div><dt>模板</dt><dd>{character.template}</dd></div><div><dt>存档修订</dt><dd>{character.revision}</dd></div>
      <div><dt>保存时间</dt><dd>{formatTime(character.updated_at)}</dd></div><div><dt>金币</dt><dd>{inventory.gold}</dd></div></dl>
    <details><summary>存档内容</summary><pre>{JSON.stringify(character.save, null, 2)}</pre></details>
    <section><h3>背包</h3><Table headers={['物品键', '数量']} rows={inventory.items.map((item) =>
      <tr key={item.key}><td>{item.key}</td><td>{item.quantity}</td></tr>)} /></section>
    <section><h3>资产流水</h3><Table headers={['时间', '来源', '金币变动', '物品变动', '收据与说明']}
      rows={ledger.map((entry) => <tr key={entry.id}><td>{formatTime(entry.at)}</td><td>{sources[entry.source]}</td>
        <td>{entry.gold_delta}</td><td>{entry.item.key ? `${entry.item.key} × ${entry.item.quantity}` : '—'}</td>
        <td><span className="mono identifier">{entry.receipt_id}</span>
          {entry.request_key && <small>工单号 {entry.request_key}</small>}{entry.reason && <small>{entry.reason}</small>}</td></tr>)} />
      {ledger.length >= 50 && older && <button className="secondary" disabled={paging} onClick={nextPage}>加载更早流水</button>}</section>
    <details><summary>战斗奖励收据（最近 50 笔）</summary>
      <Table headers={['时间', '玩法', '收据', '金币', '物品']} rows={rewards.map((reward) =>
        <tr key={reward.result_id}><td>{formatTime(reward.at)}</td><td>{reward.mode}</td>
          <td className="mono identifier">{reward.result_id}</td><td>{reward.gold}</td><td>{reward.item.key} × {reward.item.quantity}</td></tr>)} /></details>
    {canGrant && <section><h3>补发资产</h3><form className="inline-form" onSubmit={requestGrant}>
      <label>工单号<input name="request" pattern="[A-Za-z0-9_.\-]+" maxLength="64" required /></label>
      <label>金币<input name="gold" type="number" min="0" max="1000000" defaultValue="0" required /></label>
      <label>物品键<input name="item" pattern="[A-Za-z0-9_.\-]+" maxLength="64" /></label>
      <label>物品数量<input name="quantity" type="number" min="0" max="1000000" defaultValue="0" required /></label>
      <label>原因<input name="reason" maxLength="128" required /></label><button className="primary">核对补发</button>
    </form></section>}
  </div>;
}
