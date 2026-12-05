import React, { useEffect, useRef, useState } from 'react';
import { Badge, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { LedgerAnnotations } from './LedgerAnnotations.jsx';
import { formatMessage, hasMessage } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { economicInterval, exactAmount } from './operatorEconomy.js';
import { UtcDateTimeInput } from './UtcDateTimeInput.jsx';

const encoded = encodeURIComponent;
const assetKey = /^[A-Za-z0-9_.\-]{1,64}$/;
const assetKeyPattern = assetKey.source.slice(1, -1);
const maxGrantAmount = 1_000_000;
const maxGrantCurrencies = 64;

const currencyLabel = (t, key) => key === 'gold' ? t('economy.goldKey') : key;
const sortedCurrencies = (data) => Object.keys(data).sort().map((key) => [key, data[key]]);
const assetSources = new Set(['battle', 'trade', 'grant', 'loot', 'farm', 'tournament', 'purchase', 'purchase_refund', 'multi-update', 'account-import']);
const assetSource = (t, key) => assetSources.has(key) ? t('ledger.source.' + key) : key;
const itemAmount = (t, number, item) => item.key
  ? t('economy.quantity', { key: item.key, count: number(exactAmount(item.quantity)) }) : '—';

const reconciliationTones = { balanced: 'green', drift: 'amber', unverified: 'red' };

function ReconciliationStatus({ status }) {
  const { t } = useLocale();
  const label = 'reconcile.status.' + status;
  return <Badge tone={Object.hasOwn(reconciliationTones, status) ? reconciliationTones[status] : 'neutral'}>
    {t(hasMessage(label) ? label : 'reconcile.status.unknown')}
  </Badge>;
}

export function AccountReconciliation({ account, characters, api, refresh, select, canAnnotate, action }) {
  const { t, number } = useLocale();
  const [open, setOpen] = useState(false);
  const report = usePage(api, open ? `/v1/admin/accounts/${encoded(account)}/reconciliation` : null, refresh);
  return <><section className="details">
    <div className="button-row">
      <button className="secondary" aria-expanded={open} onClick={() => setOpen(!open)}>
        {t(open ? 'reconcile.hideAccount' : 'reconcile.openAccount')}
      </button>
      {open && <button className="secondary" disabled={report.loading} onClick={report.refresh}>{t('reconcile.refreshAccount')}</button>}
    </div>
    {open && <><PageStatus page={report} />{report.data && <Table
      headers={['ranking.character', 'reconcile.status', 'reconcile.differences', 'common.actions'].map((key) => t(key))}
      empty={t('reconcile.noCharacters')} rows={report.data.characters.map((row) => <tr key={row.character_id}>
        <td><b>{characters.find((item) => item.id === row.character_id)?.name}</b><small className="mono identifier">{row.character_id}</small></td>
        <td><ReconciliationStatus status={row.status} /></td>
        <td>{number(row.differences.length)}</td>
        <td><button className="secondary" onClick={() => select(row.character_id)}>{t('reconcile.viewAssets')}</button></td>
      </tr>)} />}</>}
  </section><AccountAssetLedger account={account} api={api} refresh={refresh} canAnnotate={canAnnotate} action={action} /></>;
}

function AccountAssetLedger({ account, api, refresh, canAnnotate, action }) {
  const { t, time, number } = useLocale();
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
      setFilters(economicInterval(fields));
      setError('');
      setAnnotationLedger('');
      pager.reset();
    } catch (failure) {
      setError(failure.message);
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
    <summary>{t('ledger.account')}</summary>
    <form className="inline-form" onSubmit={apply} onReset={clear}>
      <UtcDateTimeInput label={t('economy.fromUTC')} name="from" minYear={1} seconds />
      <UtcDateTimeInput label={t('economy.untilUTC')} name="until" minYear={1} seconds />
      <button className="primary">{t('ledger.filter')}</button><button className="secondary" type="reset">{t('audit.clear')}</button>
    </form>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <PageStatus page={page} />
    {page.data && <Table headers={['ledger.time', 'ranking.character', 'ledger.source', 'ledger.currencyDeltas', 'ledger.itemDelta', 'ledger.receiptColumn'].map((key) => t(key))} rows={page.data.entries.map((entry) =>
      <React.Fragment key={entry.id}>
        <tr><td>{time(entry.at, true)}</td><td>{entry.character_name}<small className="mono identifier">{entry.character_id}</small></td>
          <td>{assetSource(t, entry.source)}</td><td><CurrencyChanges changes={entry.currency_deltas} /></td>
          <td>{itemAmount(t, number, entry.item)}</td>
          <td><AssetReceipt entry={entry} expanded={annotationLedger === entry.id} toggle={setAnnotationLedger} /></td></tr>
        {annotationLedger === entry.id && <tr className="ledger-annotation-row"><td colSpan={6}>
          <LedgerAnnotations character={entry.character_id} entry={entry} api={api} canWrite={canAnnotate} action={action} />
        </td></tr>}
      </React.Fragment>)} />}
    <Pagination pager={pager} next={page.data?.next} onMove={() => setAnnotationLedger('')} />
  </details>;
}

function CharacterReconciliation({ character, path, api, canReconcile, action, refresh, onRepaired }) {
  const { t, number } = useLocale();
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
      setError('reconcile.invalidReason');
      return;
    }
    setError('');
    const { revision, differences } = result;
    if (lastIntent.current?.revision !== revision || lastIntent.current?.reason !== reason) {
      lastIntent.current = { revision, reason, key: crypto.randomUUID() };
    }
    action({
      title: { key: 'reconcile.repairTitle' },
      target: { key: 'reconcile.repairTarget', values: { name: character.name, count: differences.length } },
      path, method: 'POST', body: { revision, reason }, requestKey: lastIntent.current.key, destructive: true, refreshGlobal: false,
      onSuccess: ({ adjusted }) => { onRepaired(); return { key: 'reconcile.repairComplete', values: { count: adjusted } }; },
      onError: (failure) => {
        if (failure.status !== 409) return false;
        setStale(true);
        setError(failure.code === 'asset_reconciliation_unavailable' ? 'error.asset_reconciliation_unavailable' : 'reconcile.stale');
        return true;
      },
    });
  }

  return <section>
    <h3>{t('reconcile.title')}</h3>
    <div className="button-row">
      <button className="secondary" aria-expanded={open} onClick={() => setOpen(!open)}>
        {t(open ? 'reconcile.hideCharacter' : 'reconcile.openCharacter')}
      </button>
      {open && <button className="secondary" disabled={report.loading} onClick={reload}>{t('reconcile.refreshCharacter')}</button>}
      {open && result && <ReconciliationStatus status={result.status} />}
    </div>
    {open && <>
      <PageStatus page={report} />
      {error && <p className="notice error" role="alert">{t(error)}</p>}
      {result && <>
        {result.issues.length > 0 && <ul>{result.issues.map((issue) => {
          const key = 'reconcile.issue.' + issue;
          return <li key={issue}>{hasMessage(key) ? t(key) : issue}</li>;
        })}</ul>}
        <Table headers={['kind', 'asset', 'actual', 'expected'].map((key) => t('reconcile.' + key))}
          empty={t('reconcile.noDifferences')} rows={result.differences.map((row) =>
          <tr key={`${row.kind}/${row.asset}`}><td>{t(row.kind === 'currency' ? 'reconcile.currency' : 'reconcile.item')}</td>
            <td>{row.kind === 'currency' ? currencyLabel(t, row.asset) : row.asset}</td>
            <td>{number(exactAmount(row.actual))}</td><td>{number(exactAmount(row.expected))}</td>
        </tr>)} />
        {canReconcile && repairable && !stale && <form className="inline-form" key={result.revision} onSubmit={requestRepair}>
          <label>{t('reconcile.reason')}<input name="reason" maxLength={320} required /></label>
          <button className="danger">{t('reconcile.review')}</button>
        </form>}
      </>}
    </>}
  </section>;
}

function CurrencyChanges({ changes }) {
  const { t, number } = useLocale();
  const deltas = sortedCurrencies(changes);
  if (!deltas.length) return '—';
  return deltas.map(([key, delta]) => {
    const value = exactAmount(delta);
    const text = number(value);
    return <div key={key}>{t('ledger.currencyChange', { currency: currencyLabel(t, key), delta: value > 0 ? '+' + text : text })}</div>;
  });
}

function AssetReceipt({ entry, expanded, toggle }) {
  const { t } = useLocale();
  return <><span className="mono identifier">{entry.receipt_id}</span>
    {entry.request_key && <small>{t('ledger.reference', { key: entry.request_key })}</small>}{entry.reason && <small>{entry.reason}</small>}
    <button type="button" className="secondary ledger-annotation-toggle" aria-expanded={expanded}
      aria-label={t(expanded ? 'ledger.note.closeFor' : 'ledger.note.openFor', { id: entry.id })}
      onClick={() => toggle(expanded ? '' : entry.id)}>{t(expanded ? 'ledger.note.close' : 'ledger.note.open')}</button></>;
}

function AssetGrantForm({ character, path, action, setError, shared }) {
  const { t, number } = useLocale();
  const [rows, setRows] = useState([0]);
  const [sendMail, setSendMail] = useState(false);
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
        setError({ key: 'grant.invalidCurrency' });
        return;
      }
      if (currencies.has(key)) {
        setError({ key: 'grant.duplicate', values: { key } });
        return;
      }
      currencies.set(key, amount);
    }

    const key = String(fields.get('item')).trim();
    const quantity = Number(fields.get('quantity'));
    const reason = String(fields.get('reason')).trim();
    const requestKey = String(fields.get('request')).trim();
    const byMail = fields.has('by_mail');
    const mailText = byMail ? { title: String(fields.get('mail_title')).trim(), body: String(fields.get('mail_body')).trim() } : null;
    if (!Number.isInteger(quantity) || quantity < 0 || quantity > maxGrantAmount ||
        (key ? !assetKey.test(key) || quantity === 0 : quantity > 0)) {
      setError({ key: 'grant.invalidItem' });
      return;
    }
    if (!currencies.size && !quantity) {
      setError({ key: 'grant.empty' });
      return;
    }
    if (!assetKey.test(requestKey) || !reason || new TextEncoder().encode(reason).length > 512) {
      setError({ key: 'grant.invalidReference' });
      return;
    }
    if (mailText && (!mailText.title || !mailText.body)) {
      setError({ key: 'grant.invalidMailText' });
      return;
    }

    setError(null);
    const assets = [...currencies].map(([currency, amount]) => t('economy.quantity', {
      key: currencyLabel(t, currency), count: number(amount),
    }));
    if (quantity) assets.push(t('economy.quantity', { key, count: number(quantity) }));
    action({
      title: { key: 'grant.title' },
      target: { key: byMail ? 'grant.reviewMailTarget' : 'grant.reviewTarget', values: { name: character.name, assets: assets.join(', '), reason } },
      path: path + '/grants',
      method: 'POST',
      body: { currencies: Object.fromEntries(currencies), item: { key, quantity }, reason,
        ...(mailText ? { by_mail: true, mail_text: mailText } : {}) },
      requestKey,
      onSuccess: (receipt) => ({ key: receipt.delivery?.mail?.length ? 'grant.savedMail' : 'grant.saved',
        values: { id: receipt.id, mail: receipt.delivery?.mail?.map((message) => message.id).join(', ') } }),
    });
  }

  return <section><h3>{t('grant.title')}</h3><form className="asset-grant-form" onSubmit={requestGrant}>
    <div className="inline-form"><label>{t('grant.reference')}<input name="request" pattern={assetKeyPattern} maxLength={64} required /></label></div>
    {rows.map((row) => <div className="inline-form" key={row}>
      <label>{t('grant.currency')}<input name="currency" pattern={assetKeyPattern} maxLength={64} placeholder="gold" /></label>
      <label>{t('grant.currencyAmount')}<input name="amount" type="number" min="1" max={maxGrantAmount} step="1" /></label>
      <button type="button" className="secondary" onClick={() => setRows((current) => current.filter((key) => key !== row))}>{t('grant.removeCurrency')}</button>
    </div>)}
    <div className="button-row"><button type="button" className="secondary" disabled={rows.length >= maxGrantCurrencies}
      onClick={() => {
        const row = nextRow.current++;
        setRows((current) => [...current, row]);
      }}>{t('grant.addCurrency')}</button></div>
    <div className="inline-form">
      <label>{t('economy.itemKey')}<input name="item" pattern={assetKeyPattern} maxLength={64} /></label>
      <label>{t('grant.itemCount')}<input name="quantity" type="number" min="0" max={maxGrantAmount} step="1" defaultValue="0" required /></label>
      <label>{t('grant.reason')}<input name="reason" maxLength={512} required /></label>
      {shared && <label><input type="checkbox" name="by_mail" checked={sendMail} onChange={(event) => setSendMail(event.target.checked)} />{t('grant.byMail')}</label>}
    </div>
    {shared && sendMail && <div className="inline-form">
      <label>{t('grant.mailTitle')}<input name="mail_title" maxLength={100} required /></label>
      <label>{t('grant.mailBody')}<textarea name="mail_body" maxLength={2000} required /></label>
    </div>}
    <button className="primary">{t('grant.review')}</button>
  </form></section>;
}

export function CharacterAssets({ id, api, canGrant, canReconcile, canAnnotate, action, refresh, onRepaired }) {
  const { t, time, number, errorText } = useLocale();
  const [data, setData] = useState(null);
  const [error, setError] = useState(null);
  const [refreshing, setRefreshing] = useState(true);
  const [paging, setPaging] = useState(false);
  const [older, setOlder] = useState(true);
  const [annotationLedger, setAnnotationLedger] = useState('');
  const snapshotRequest = useRef(null);
  const path = `/v1/admin/characters/${encoded(id)}`;
  useEffect(() => {
    const request = new AbortController();
    const { signal } = request;
    snapshotRequest.current = request;
    setRefreshing(true);
    setError(null);
    setOlder(true);
    setPaging(false);
    api(path, { signal }).then((snapshot) => { if (!signal.aborted) setData(snapshot); })
      .catch((failure) => { if (!signal.aborted) setError(failure); })
      .finally(() => { if (!signal.aborted) setRefreshing(false); });
    return () => request.abort();
  }, [path, api, refresh]);

  const errorMessage = error && (error.key ? formatMessage(t, error) : errorText(error));
  if (!data) return <p className={error ? 'details notice error' : 'details'} role={error ? 'alert' : 'status'}>{errorMessage || t('common.loading')}</p>;
  const { character, inventory, rewards, ledger } = data;

  async function nextPage() {
    const signal = snapshotRequest.current?.signal;
    if (!signal || signal.aborted || refreshing) return;
    setPaging(true);
    setError(null);
    const before = ledger.at(-1).id;
    try {
      const rows = await api(`${path}/ledger?before=${encoded(before)}`, { signal });
      if (signal.aborted) return;
      if (rows.length === 0) setOlder(false);
      else setData((current) => current.ledger.at(-1)?.id === before ?
        { ...current, ledger: [...current.ledger, ...rows] } : current);
    } catch (failure) {
      if (!signal.aborted) setError(failure);
    } finally {
      if (!signal.aborted) setPaging(false);
    }
  }

  return <div className="details character-assets">
    {error && <p className="notice error" role="alert">{errorMessage}</p>}
    <dl className="key-values"><div><dt>{t('ranking.characterId')}</dt><dd className="mono identifier">{id}</dd></div>
      <div><dt>{t('economy.template')}</dt><dd>{character.template}</dd></div><div><dt>{t('economy.saveRevision')}</dt><dd>{character.revision}</dd></div>
      <div><dt>{t('economy.savedAt')}</dt><dd>{time(character.updated_at, true)}</dd></div></dl>
    <details><summary>{t('economy.saveContents')}</summary><pre>{JSON.stringify(character.save, null, 2)}</pre></details>
    <section><h3>{t('economy.wallet')}</h3><Table headers={[t('grant.currency'), t('economy.balance')]} empty={t('economy.noBalance')} rows={sortedCurrencies(inventory.currencies).map(([key, balance]) =>
      <tr key={key}><td>{currencyLabel(t, key)}</td><td>{number(exactAmount(balance))}</td></tr>)} /></section>
    <section><h3>{t('economy.inventory')}</h3><Table headers={[t('economy.itemKey'), t('economy.count')]} rows={inventory.items.map((item) =>
      <tr key={item.key}><td>{item.key}</td><td>{number(exactAmount(item.quantity))}</td></tr>)} /></section>
    <section><h3>{t('ledger.title')}</h3><Table headers={['ledger.time', 'ledger.source', 'ledger.currencyDeltas', 'ledger.itemDelta', 'ledger.receiptColumn'].map((key) => t(key))}
      rows={ledger.map((entry) => <React.Fragment key={entry.id}>
        <tr><td>{time(entry.at, true)}</td><td>{assetSource(t, entry.source)}</td>
          <td><CurrencyChanges changes={entry.currency_deltas} /></td><td>{itemAmount(t, number, entry.item)}</td>
          <td><AssetReceipt entry={entry} expanded={annotationLedger === entry.id} toggle={setAnnotationLedger} /></td></tr>
        {annotationLedger === entry.id && <tr className="ledger-annotation-row"><td colSpan={5}>
          <LedgerAnnotations character={id} entry={entry} api={api} canWrite={canAnnotate} action={action} />
        </td></tr>}
      </React.Fragment>)} />
      {ledger.length >= 50 && older && <button className="secondary" disabled={refreshing || paging}
        onClick={nextPage}>{t('ledger.loadEarlier')}</button>}</section>
    <CharacterReconciliation character={character} path={`${path}/reconciliation`} api={api}
      canReconcile={canReconcile} action={action} refresh={refresh} onRepaired={onRepaired} />
    <details><summary>{t('economy.recentRewards')}</summary>
      <Table headers={['ledger.time', 'tournament.mode', 'economy.receipt', 'economy.gold', 'economy.item'].map((key) => t(key))} rows={rewards.map((reward) =>
        <tr key={reward.result_id}><td>{time(reward.at, true)}</td><td>{reward.mode}</td>
          <td className="mono identifier">{reward.result_id}</td><td>{number(exactAmount(reward.gold))}</td><td>{itemAmount(t, number, reward.item)}</td></tr>)} /></details>
    {canGrant && <AssetGrantForm character={character} path={path} action={action} setError={setError} shared={inventory.shared} />}
  </div>;
}
