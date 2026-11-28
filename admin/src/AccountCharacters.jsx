import React, { useEffect, useRef, useState } from 'react';
import { Badge, formatTime, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { LedgerAnnotations } from './LedgerAnnotations.jsx';

const encoded = encodeURIComponent;
const assetKey = /^[A-Za-z0-9_.\-]{1,64}$/;
const assetKeyPattern = assetKey.source.slice(1, -1);
const maxGrantAmount = 1_000_000;
const maxGrantCurrencies = 64;

const currencyLabel = (key) => key === 'gold' ? '金币（gold）' : key;
const sortedCurrencies = (data) => Object.keys(data).sort().map((key) => [key, data[key]]);
const assetSources = { battle: '战斗', trade: '交易', grant: '运营补发', loot: '探索拾取', farm: '农场收获', tournament: '赛事奖励', purchase: '平台购买',
  'multi-update': '批量更新', 'account-import': '归档导入' };

const reconciliationStatuses = {
  balanced: ['green', '账实一致'], drift: ['amber', '发现差额'], unverified: ['red', '证据不足'],
};

const reconciliationIssues = {
  balance_without_ledger: '存在余额，但缺少该资产的流水。',
  ledger_value_out_of_bounds: '流水合计超出资产允许范围。',
  malformed_ledger: '流水记录的资产类型或数量无效。',
  grant_evidence: '运营补发收据与流水不符。',
  room_reward_evidence: '房间奖励收据与流水不符。',
  purchase_evidence: '购买收据与流水不符。',
  trade_evidence: '交易收据与流水不符。',
  tournament_evidence: '赛事奖励记录与流水不符。',
  farm_evidence: '农场收获记录与流水不符。',
  loot_evidence: '探索拾取记录与流水不符。',
  multi_update_evidence: '批量更新收据与流水不符。',
};

function ReconciliationStatus({ status }) {
  const [tone, label] = reconciliationStatuses[status] ?? ['neutral', '状态未知'];
  return <Badge tone={tone}>{label}</Badge>;
}

export function AccountReconciliation({ account, characters, api, refresh, select, canAnnotate, action }) {
  const [open, setOpen] = useState(false);
  const report = usePage(api, open ? `/v1/admin/accounts/${encoded(account)}/reconciliation` : null, refresh);
  return <><section className="details">
    <div className="button-row">
      <button className="secondary" aria-expanded={open} onClick={() => setOpen(!open)}>
        {open ? '收起账号对账' : '核对账号资产'}
      </button>
      {open && <button className="secondary" disabled={report.loading} onClick={report.refresh}>刷新账号对账</button>}
    </div>
    {open && <><PageStatus page={report} />{report.data && <Table headers={['角色', '对账状态', '差额项', '操作']}
      empty="暂无角色资产。" rows={report.data.characters.map((row) => <tr key={row.character_id}>
        <td><b>{characters.find((item) => item.id === row.character_id)?.name}</b><small className="mono identifier">{row.character_id}</small></td>
        <td><ReconciliationStatus status={row.status} /></td>
        <td>{row.differences.length}</td>
        <td><button className="secondary" onClick={() => select(row.character_id)}>查看角色资产</button></td>
      </tr>)} />}</>}
  </section><AccountAssetLedger account={account} api={api} refresh={refresh} canAnnotate={canAnnotate} action={action} /></>;
}

function AccountAssetLedger({ account, api, refresh, canAnnotate, action }) {
  const [open, setOpen] = useState(false);
  const [filters, setFilters] = useState({});
  const [error, setError] = useState('');
  const [annotationLedger, setAnnotationLedger] = useState('');
  const pager = usePager();
  const path = `/v1/admin/accounts/${encoded(account)}/ledger`;
  const page = usePage(api, open ? queryPath(path, { ...filters, after: pager.cursor }) : null, refresh);

  function apply(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    try {
      const from = fields.get('from') ? new Date(fields.get('from')).toISOString() : '';
      const until = fields.get('until') ? new Date(fields.get('until')).toISOString() : '';
      if (from && until && from >= until) {
        setError('截止时间须晚于起始时间。');
        return;
      }
      setFilters({ from, until });
      setError('');
      setAnnotationLedger('');
      pager.reset();
    } catch {
      setError('请选择有效的筛选时间。');
    }
  }

  function clear() {
    setFilters({});
    setError('');
    setAnnotationLedger('');
    pager.reset();
  }

  return <details className="details" onToggle={(event) => {
    setOpen(event.currentTarget.open);
    if (!event.currentTarget.open) setAnnotationLedger('');
  }}>
    <summary>账号资产流水</summary>
    <form className="inline-form" onSubmit={apply} onReset={clear}>
      <label>起始时间（本地）<input name="from" type="datetime-local" step="1" /></label>
      <label>截止时间（本地）<input name="until" type="datetime-local" step="1" /></label>
      <button className="primary">筛选流水</button><button className="secondary" type="reset">清除筛选</button>
    </form>
    {error && <p className="notice error" role="alert">{error}</p>}
    <PageStatus page={page} />
    {page.data && <Table headers={['时间', '角色', '来源', '货币变动', '物品变动', '收据与说明']} rows={page.data.entries.map((entry) =>
      <React.Fragment key={entry.id}>
        <tr><td>{formatTime(entry.at)}</td><td>{entry.character_name}<small className="mono identifier">{entry.character_id}</small></td>
          <td>{assetSources[entry.source] ?? entry.source}</td><td><CurrencyChanges changes={entry.currency_deltas} /></td>
          <td>{entry.item.key ? `${entry.item.key} × ${entry.item.quantity}` : '—'}</td>
          <td><AssetReceipt entry={entry} expanded={annotationLedger === entry.id} toggle={setAnnotationLedger} /></td></tr>
        {annotationLedger === entry.id && <tr className="ledger-annotation-row"><td colSpan={6}>
          <LedgerAnnotations character={entry.character_id} entry={entry} api={api} canWrite={canAnnotate} action={action} />
        </td></tr>}
      </React.Fragment>)} />}
    <Pagination pager={pager} next={page.data?.next} onMove={() => setAnnotationLedger('')} />
  </details>;
}

function CharacterReconciliation({ character, path, api, canReconcile, action, refresh }) {
  const [open, setOpen] = useState(false);
  const [stale, setStale] = useState(false);
  const [error, setError] = useState('');
  const lastIntent = useRef(null);
  const report = usePage(api, open ? path : null, refresh);
  const result = report.data;
  const repairable = result?.status === 'drift' && result.repairable && result.differences.length > 0;

  function reload() {
    setStale(false);
    setError('');
    report.refresh();
  }

  function requestRepair(event) {
    event.preventDefault();
    if (!canReconcile || stale || !repairable) return;
    const reason = String(new FormData(event.currentTarget).get('reason') ?? '').trim();
    if (!reason || [...reason].length > 160) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    setError('');
    const { revision, differences } = result;
    if (lastIntent.current?.revision !== revision || lastIntent.current?.reason !== reason) {
      lastIntent.current = { revision, reason, key: crypto.randomUUID() };
    }
    action({
      title: '修复角色资产余额', target: `${character.name} · 按流水合计修复 ${differences.length} 项余额`,
      path, method: 'POST', body: { revision, reason }, requestKey: lastIntent.current.key, destructive: true,
      onSuccess: ({ adjusted }) => { reload(); return `已按流水修复 ${adjusted} 项余额。`; },
      onError: (failure) => {
        if (failure.status !== 409) return false;
        setStale(true);
        setError('对账结果已变化。请重新对账后再核对修复。');
        return true;
      },
    });
  }

  return <section>
    <h3>资产对账</h3>
    <div className="button-row">
      <button className="secondary" aria-expanded={open} onClick={() => setOpen(!open)}>
        {open ? '收起角色对账' : '核对角色资产'}
      </button>
      {open && <button className="secondary" disabled={report.loading} onClick={reload}>重新对账</button>}
      {open && result && <ReconciliationStatus status={result.status} />}
    </div>
    {open && <>
      <PageStatus page={report} />
      {error && <p className="notice error" role="alert">{error}</p>}
      {result && <>
        {result.issues.length > 0 && <ul>{result.issues.map((issue) => <li key={issue}>{reconciliationIssues[issue] ?? issue}</li>)}</ul>}
        <Table headers={['类型', '资产键', '实际余额', '流水合计']} empty="暂无余额差额。" rows={result.differences.map((row) =>
          <tr key={`${row.kind}/${row.asset}`}><td>{row.kind === 'currency' ? '货币' : '物品'}</td>
            <td>{row.kind === 'currency' ? currencyLabel(row.asset) : row.asset}</td><td>{row.actual}</td><td>{row.expected}</td>
        </tr>)} />
        {canReconcile && repairable && !stale && <form className="inline-form" key={result.revision} onSubmit={requestRepair}>
          <label>修复原因<input name="reason" maxLength={320} required /></label>
          <button className="danger">核对修复</button>
        </form>}
      </>}
    </>}
  </section>;
}

function CurrencyChanges({ changes }) {
  const deltas = sortedCurrencies(changes);
  if (!deltas.length) return '—';
  return deltas.map(([key, delta]) => <div key={key}>{currencyLabel(key)} · {delta > 0 ? `+${delta}` : delta}</div>);
}

function AssetReceipt({ entry, expanded, toggle }) {
  return <><span className="mono identifier">{entry.receipt_id}</span>
    {entry.request_key && <small>工单号 {entry.request_key}</small>}{entry.reason && <small>{entry.reason}</small>}
    <button type="button" className="secondary ledger-annotation-toggle" aria-expanded={expanded}
      aria-label={`${expanded ? '收起' : '查看'}流水备注 ${entry.id}`}
      onClick={() => toggle(expanded ? '' : entry.id)}>{expanded ? '收起备注' : '查看备注'}</button></>;
}

function AssetGrantForm({ character, path, action, setError }) {
  const [rows, setRows] = useState([0]);
  const nextRow = useRef(1);

  function requestGrant(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const currencyKeys = fields.getAll('currency');
    const currencyAmounts = fields.getAll('amount');
    const currencies = new Map();
    for (let i = 0; i < currencyKeys.length; i++) {
      const key = currencyKeys[i].trim();
      const rawAmount = currencyAmounts[i];
      if (!key && !rawAmount) continue;
      const amount = Number(rawAmount);
      if (!assetKey.test(key) || !Number.isInteger(amount) || amount < 1 || amount > maxGrantAmount) {
        setError('每种货币都需要有效的币种键和 1 至 1,000,000 的整数数量。');
        return;
      }
      if (currencies.has(key)) {
        setError(`币种「${key}」重复。每次补发只能填写一次同一个币种。`);
        return;
      }
      currencies.set(key, amount);
    }

    const key = String(fields.get('item')).trim();
    const quantity = Number(fields.get('quantity'));
    const reason = String(fields.get('reason')).trim();
    const requestKey = String(fields.get('request')).trim();
    if (!Number.isInteger(quantity) || quantity < 0 || quantity > maxGrantAmount ||
        (key ? !assetKey.test(key) || quantity === 0 : quantity > 0)) {
      setError('补发物品时，请填写有效的物品键，以及 1 至 1,000,000 的整数数量。');
      return;
    }
    if (!currencies.size && !quantity) {
      setError('请至少填写一种需要补发的货币或物品。');
      return;
    }
    if (!assetKey.test(requestKey) || !reason || new TextEncoder().encode(reason).length > 512) {
      setError('请填写有效的工单号及操作原因，原因最多 512 个 UTF-8 字节。');
      return;
    }

    setError('');
    const assets = [...currencies].map(([currency, amount]) => `${currencyLabel(currency)} × ${amount}`);
    if (quantity) assets.push(`${key} × ${quantity}`);
    action({ title: '补发资产', target: `${character.name} · ${assets.join('、')} · ${reason}`,
      path: `${path}/grants`, method: 'POST', body: { currencies: Object.fromEntries(currencies), item: { key, quantity }, reason }, requestKey,
      onSuccess: (receipt) => `补发已入账。收据 ${receipt.id}` });
  }

  return <section><h3>补发资产</h3><form className="asset-grant-form" onSubmit={requestGrant}>
    <div className="inline-form"><label>工单号<input name="request" pattern={assetKeyPattern} maxLength={64} required /></label></div>
    {rows.map((row) => <div className="inline-form" key={row}>
      <label>币种键<input name="currency" pattern={assetKeyPattern} maxLength={64} placeholder="如 gold" /></label>
      <label>货币数量<input name="amount" type="number" min="1" max={maxGrantAmount} step="1" /></label>
      <button type="button" className="secondary" onClick={() => setRows((current) => current.filter((key) => key !== row))}>移除币种</button>
    </div>)}
    <div className="button-row"><button type="button" className="secondary" disabled={rows.length >= maxGrantCurrencies}
      onClick={() => {
        const row = nextRow.current++;
        setRows((current) => [...current, row]);
      }}>添加币种</button></div>
    <div className="inline-form">
      <label>物品键<input name="item" pattern={assetKeyPattern} maxLength={64} /></label>
      <label>物品数量<input name="quantity" type="number" min="0" max={maxGrantAmount} step="1" defaultValue="0" required /></label>
      <label>原因<input name="reason" maxLength={512} required /></label>
      <button className="primary">核对补发</button>
    </div>
  </form></section>;
}

export function CharacterAssets({ id, api, canGrant, canReconcile, canAnnotate, action, refresh }) {
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  const [paging, setPaging] = useState(false);
  const [older, setOlder] = useState(true);
  const [annotationLedger, setAnnotationLedger] = useState('');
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

  return <div className="details character-assets">
    {error && <p className="notice error" role="alert">{error}</p>}
    <dl className="key-values"><div><dt>角色 ID</dt><dd className="mono identifier">{id}</dd></div>
      <div><dt>模板</dt><dd>{character.template}</dd></div><div><dt>存档修订</dt><dd>{character.revision}</dd></div>
      <div><dt>保存时间</dt><dd>{formatTime(character.updated_at)}</dd></div></dl>
    <details><summary>存档内容</summary><pre>{JSON.stringify(character.save, null, 2)}</pre></details>
    <section><h3>钱包</h3><Table headers={['币种键', '余额']} empty="暂无货币余额" rows={sortedCurrencies(inventory.currencies).map(([key, balance]) =>
      <tr key={key}><td>{currencyLabel(key)}</td><td>{balance}</td></tr>)} /></section>
    <section><h3>背包</h3><Table headers={['物品键', '数量']} rows={inventory.items.map((item) =>
      <tr key={item.key}><td>{item.key}</td><td>{item.quantity}</td></tr>)} /></section>
    <section><h3>资产流水</h3><Table headers={['时间', '来源', '货币变动', '物品变动', '收据与说明']}
      rows={ledger.map((entry) => <React.Fragment key={entry.id}>
        <tr><td>{formatTime(entry.at)}</td><td>{assetSources[entry.source] ?? entry.source}</td>
          <td><CurrencyChanges changes={entry.currency_deltas} /></td><td>{entry.item.key ? `${entry.item.key} × ${entry.item.quantity}` : '—'}</td>
          <td><AssetReceipt entry={entry} expanded={annotationLedger === entry.id} toggle={setAnnotationLedger} /></td></tr>
        {annotationLedger === entry.id && <tr className="ledger-annotation-row"><td colSpan={5}>
          <LedgerAnnotations character={id} entry={entry} api={api} canWrite={canAnnotate} action={action} />
        </td></tr>}
      </React.Fragment>)} />
      {ledger.length >= 50 && older && <button className="secondary" disabled={paging} onClick={nextPage}>加载更早流水</button>}</section>
    <CharacterReconciliation character={character} path={`${path}/reconciliation`} api={api}
      canReconcile={canReconcile} action={action} refresh={refresh} />
    <details><summary>战斗奖励收据（最近 50 笔）</summary>
      <Table headers={['时间', '玩法', '收据', '金币', '物品']} rows={rewards.map((reward) =>
        <tr key={reward.result_id}><td>{formatTime(reward.at)}</td><td>{reward.mode}</td>
          <td className="mono identifier">{reward.result_id}</td><td>{reward.gold}</td><td>{reward.item.key} × {reward.item.quantity}</td></tr>)} /></details>
    {canGrant && <AssetGrantForm character={character} path={path} action={action} setError={setError} />}
  </div>;
}
