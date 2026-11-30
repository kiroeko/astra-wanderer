import React, { useState } from 'react';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { commerceAmount, commerceKeyPattern, commerceLabel, CommerceReasonAction, providerName } from './CommerceUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { economicInterval, exactAmount } from './operatorEconomy.js';
import { UtcDateTimeInput } from './UtcDateTimeInput.jsx';
import { OperatorSubscriptions } from './OperatorSubscriptions.jsx';
import { OperatorSettlement } from './OperatorSettlement.jsx';

const purchasePath = '/v1/admin/platform-purchases';
const purchaseKey = (order) => order.provider + '/' + order.order_id;

function PurchaseReconciliation({ order, path, canReconcile, action, refresh }) {
  const { t, time } = useLocale();
  const { reversal } = order;
  const retry = reversal?.status === 'insufficient_assets';
  const applicable = canReconcile && (retry || !reversal && order.reconciliation_available);
  return <>
    {reversal && <section aria-label={t('purchase.reconcile.section')}>
      <h3>{t('purchase.reconcile.section')}</h3>
      <Badge tone={retry ? 'amber' : 'neutral'}>{commerceLabel(t, 'purchase.reconcile.result', reversal.status)}</Badge>
      <dl className="key-values">
        <div><dt>{t('purchase.reconcile.kind')}</dt><dd>{commerceLabel(t, 'purchase.reconcile.kind', reversal.kind)}</dd></div>
        <div><dt>{t('purchase.reconcile.confirmed')}</dt><dd>{time(reversal.confirmed_at, true)}</dd></div>
        {reversal.recovered_at && <div><dt>{t('purchase.reconcile.recovered')}</dt><dd>{time(reversal.recovered_at, true)}</dd></div>}
      </dl>
    </section>}
    {applicable && <CommerceReasonAction label={retry ? 'purchase.reconcile.retry' : 'purchase.reconcile'}
      reviewLabel="purchase.reconcile.review" action={action} request={{
        target: { key: retry ? 'purchase.reconcile.retryTarget' : 'purchase.reconcile.target', values: { order: order.order_id } },
        path: path + '/reconcile',
        onSuccess(result) {
          refresh();
          return { key: result.reversal ? 'purchase.reconcile.result.' + result.reversal.status : 'purchase.reconcile.result.paid' };
        },
      }} />}
  </>;
}

function PurchaseRefund({ order, path, canRefund, action, refresh }) {
  const { t, time } = useLocale();
  const refund = order.refund_request;
  const tones = { confirmed: 'green', pending: 'amber', declined: 'red', evidence_mismatch: 'red' };
  const canRequest = canRefund && order.refund_available &&
    (!refund || refund.status === 'declined' || refund.status === 'evidence_mismatch');
  if (!refund && !canRequest) return null;
  return <section aria-label={t('purchase.refund.section')}>
    <h3>{t('purchase.refund.section')}</h3>
    {refund && <>
      <Badge tone={tones[refund.status]}>{commerceLabel(t, 'purchase.refund.status', refund.status)}</Badge>
      <dl className="key-values">
        <div><dt>{t('purchase.refund.requested')}</dt><dd>{time(refund.requested_at, true)}</dd></div>
        <div><dt>{t('commerce.updated')}</dt><dd>{time(refund.updated_at, true)}</dd></div>
      </dl>
    </>}
    {canRequest && <CommerceReasonAction label={refund ? 'purchase.refund.retry' : 'purchase.refund.request'}
      reviewLabel="purchase.refund.review" action={action} request={{
        target: { key: 'purchase.refund.target', values: { provider: providerName(order.provider), order: order.order_id } },
        path: path + '/refund', destructive: true,
        onSuccess() {
          refresh();
          return { key: 'purchase.refund.recorded' };
        },
      }} />}
  </section>;
}

function PurchaseDetails({ api, selected, close, refreshKey, focusRef, canReconcile, canRefund, action }) {
  const { t, number, time } = useLocale();
  const path = purchasePath + '/' + encodeURIComponent(selected.provider) + '/' + encodeURIComponent(selected.order_id);
  const page = usePage(api, path, refreshKey);
  const order = page.data;
  return <Card title={t('purchase.details')} focusRef={focusRef} accessibleName={t('purchase.details')}
    action={<div className="button-row">
      <button className="secondary" type="button" onClick={page.refresh}>{t('commerce.refresh')}</button>
      <button className="secondary" type="button" onClick={close}>{t('purchase.close')}</button>
    </div>}>
    <PageStatus page={page} />
    {order && <div className="details">
      <dl className="key-values">
        <div><dt>{t('purchase.provider')}</dt><dd>{providerName(order.provider)}</dd></div>
        <div><dt>{t('purchase.order')}</dt><dd className="mono identifier">{order.order_id}</dd></div>
        <div><dt>{t('guild.accountId')}</dt><dd className="mono identifier">{order.account_id}</dd></div>
        <div><dt>{t('ranking.characterId')}</dt><dd className="mono identifier">{order.character_id}</dd></div>
        <div><dt>{t('purchase.product')}</dt><dd>{order.product}</dd></div>
        <div><dt>{t('purchase.minorUnits')}</dt><dd className="mono">{commerceAmount(order, number)}</dd></div>
        <div><dt>{t('purchase.recorded')}</dt><dd><time dateTime={order.recorded_at}>{time(order.recorded_at, true)}</time></dd></div>
        <div><dt>{t('economy.gold')}</dt><dd>{number(exactAmount(order.gold))}</dd></div>
        <div><dt>{t('economy.item')}</dt><dd>{order.item.key
          ? t('economy.quantity', { key: order.item.key, count: number(exactAmount(order.item.quantity)) }) : '—'}</dd></div>
        <div><dt>{t('purchase.ledgerId')}</dt><dd className="mono identifier">{order.ledger_id || '—'}</dd></div>
      </dl>
      <PurchaseRefund order={order} path={path} canRefund={canRefund} action={action} refresh={page.refresh} />
      <PurchaseReconciliation order={order} path={path} canReconcile={canReconcile} action={action} refresh={page.refresh} />
    </div>}
  </Card>;
}

function PurchaseOrders({ api, refreshKey, canReconcile, canRefund, action, initialOrder }) {
  const { t, time, number } = useLocale();
  const [filters, setFilters] = useState({});
  const [selected, setSelected] = useState(initialOrder ?? null);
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
          <label>{t('purchase.provider')}<input name="provider" maxLength={24} pattern={commerceKeyPattern} placeholder="steam" /></label>
          <label>{t('guild.accountId')}<input name="account_id" maxLength={64} pattern={commerceKeyPattern} /></label>
          <label>{t('purchase.order')}<input name="order_id" maxLength={64} pattern={commerceKeyPattern} /></label>
          <UtcDateTimeInput label={t('economy.fromUTC')} name="from" minYear={1} seconds />
          <UtcDateTimeInput label={t('economy.untilUTC')} name="until" minYear={1} seconds />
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
            <td className="mono">{commerceAmount(order, number)}</td>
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
      {selected && <PurchaseDetails key={purchaseKey(selected)} api={api} selected={selected} focusRef={detailFocus.panel}
        canReconcile={canReconcile} canRefund={canRefund} action={action}
        close={() => { setSelected(null); detailFocus.restore(); }} refreshKey={refreshKey} />}
    </div>
  </>;
}

export function OperatorPurchases(props) {
  const { t } = useLocale();
  const [view, setView] = useState({ section: 'orders' });
  return <>
    <div className="button-row" role="group" aria-label={t('commerce.views')}>
      {['orders', 'subscriptions', 'reconciliation'].map((section) => <button key={section} type="button"
        className={view.section === section ? 'primary' : 'secondary'} aria-pressed={view.section === section}
        onClick={() => { if (view.section !== section) setView({ section }); }}>{t('commerce.view.' + section)}</button>)}
    </div>
    {view.section === 'orders' && <PurchaseOrders {...props} initialOrder={view.order} />}
    {view.section === 'subscriptions' && <OperatorSubscriptions {...props} initialSubscription={view.subscription} />}
    {view.section === 'reconciliation' && <OperatorSettlement api={props.api} refreshKey={props.refreshKey}
      canReconcile={props.canReconcile} action={props.action}
      openOrder={(order) => setView({ section: 'orders', order })}
      openSubscription={(subscription) => setView({ section: 'subscriptions', subscription })} />}
  </>;
}
