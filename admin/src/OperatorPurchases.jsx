import React, { useState } from 'react';
import { Card, PageStatus, Pagination, queryPath, Table, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { economicDateInput, economicInterval, exactAmount } from './operatorEconomy.js';

const purchasePath = '/v1/admin/platform-purchases';
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const purchaseKey = (order) => order.provider + '/' + order.order_id;
const providerName = (provider) => provider === 'steam' ? 'Steam' : provider;
const purchaseAmount = (order, number) => number(exactAmount(order.amount)) + ' ' + order.currency;

function PurchaseDetails({ api, selected, close, refreshKey, focusRef }) {
  const { t, number, time } = useLocale();
  const path = purchasePath + '/' + encodeURIComponent(selected.provider) + '/' + encodeURIComponent(selected.order_id);
  const page = usePage(api, path, refreshKey);
  const order = page.data;
  return <Card title={t('purchase.details')} focusRef={focusRef} accessibleName={t('purchase.details')}
    action={<button className="secondary" onClick={close}>{t('purchase.close')}</button>}>
    <PageStatus page={page} />
    {order && <div className="details">
      <dl className="key-values">
        <div><dt>{t('purchase.provider')}</dt><dd>{providerName(order.provider)}</dd></div>
        <div><dt>{t('purchase.order')}</dt><dd className="mono identifier">{order.order_id}</dd></div>
        <div><dt>{t('guild.accountId')}</dt><dd className="mono identifier">{order.account_id}</dd></div>
        <div><dt>{t('ranking.characterId')}</dt><dd className="mono identifier">{order.character_id}</dd></div>
        <div><dt>{t('purchase.product')}</dt><dd>{order.product}</dd></div>
        <div><dt>{t('purchase.minorUnits')}</dt><dd className="mono">{purchaseAmount(order, number)}</dd></div>
        <div><dt>{t('purchase.recorded')}</dt><dd><time dateTime={order.recorded_at}>{time(order.recorded_at, true)}</time></dd></div>
        <div><dt>{t('economy.gold')}</dt><dd>{number(exactAmount(order.gold))}</dd></div>
        <div><dt>{t('economy.item')}</dt><dd>{order.item.key
          ? t('economy.quantity', { key: order.item.key, count: number(exactAmount(order.item.quantity)) }) : '—'}</dd></div>
        <div><dt>{t('purchase.ledgerId')}</dt><dd className="mono identifier">{order.ledger_id || '—'}</dd></div>
      </dl>
    </div>}
  </Card>;
}

export function OperatorPurchases({ api, refreshKey }) {
  const { t, time, number } = useLocale();
  const [filters, setFilters] = useState({});
  const [selected, setSelected] = useState(null);
  const [error, setError] = useState('');
  const pager = usePager();
  const detailFocus = useDetailFocus(selected && purchaseKey(selected));
  const page = usePage(api, queryPath(purchasePath, { ...filters, after: pager.cursor }), refreshKey);

  function apply(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    try {
      setFilters({
        ...economicInterval(fields),
        provider: String(fields.get('provider')).trim(),
        account_id: String(fields.get('account_id')).trim(),
        order_id: String(fields.get('order_id')).trim(),
      });
      setError('');
      setSelected(null);
      pager.reset();
      page.refresh();
    } catch (failure) {
      setError(failure.message);
    }
  }

  function clear() {
    setFilters({});
    setError('');
    setSelected(null);
    pager.reset();
    page.refresh();
  }

  return <>
    <Card title={t('purchase.filters')}>
      <form className="details" onSubmit={apply} onReset={clear}>
        <div className="storage-fields">
          <label>{t('purchase.provider')}<input name="provider" maxLength={24} pattern={keyPattern} placeholder="steam" /></label>
          <label>{t('guild.accountId')}<input name="account_id" maxLength={64} pattern={keyPattern} /></label>
          <label>{t('purchase.order')}<input name="order_id" maxLength={64} pattern={keyPattern} /></label>
          <label>{t('economy.fromUTC')}<input name="from" {...economicDateInput} /></label>
          <label>{t('economy.untilUTC')}<input name="until" {...economicDateInput} /></label>
        </div>
        {error && <p className="notice error" role="alert">{t(error)}</p>}
        <div className="button-row"><button className="primary">{t('room.applyFilters')}</button>
          <button className="secondary" type="reset">{t('audit.clear')}</button></div>
      </form>
    </Card>
    <div className={selected ? 'split' : undefined}>
      <Card title={t('purchase.history')} focusRef={detailFocus.directory} accessibleName={t('purchase.history')}>
        <PageStatus page={page} />
        {page.data && <Table headers={['purchase.recorded', 'purchase.providerOrder', 'guild.accountId', 'purchase.product',
          'purchase.minorUnits', 'purchase.action'].map((key) => t(key))}
          empty={t('purchase.empty')} rows={page.data.purchases.map((order) => <tr key={purchaseKey(order)}
            className={selected && purchaseKey(selected) === purchaseKey(order) ? 'selected' : undefined}>
            <td><time dateTime={order.recorded_at}>{time(order.recorded_at, true)}</time></td>
            <td>{providerName(order.provider)}<small className="mono identifier">{order.order_id}</small></td>
            <td><span className="mono identifier">{order.account_id}</span></td><td>{order.product}</td>
            <td className="mono">{purchaseAmount(order, number)}</td>
            <td><button className="secondary" onClick={(event) => {
              detailFocus.remember(event.currentTarget, purchaseKey(order));
              setSelected(order);
            }}
              aria-label={t('purchase.open', { provider: providerName(order.provider), id: order.order_id })}>
              {t('notice.view')}</button></td>
          </tr>)} />}
        {(pager.previous || page.data?.next) && <div className="details storage-pagination">
          <Pagination pager={pager} next={page.data?.next} onMove={() => setSelected(null)} />
        </div>}
      </Card>
      {selected && <PurchaseDetails api={api} selected={selected} focusRef={detailFocus.panel}
        close={() => { setSelected(null); detailFocus.restore(); }} refreshKey={refreshKey} />}
    </div>
  </>;
}
