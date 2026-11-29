import React, { useState } from 'react';
import { Badge, Card, PageStatus, Pagination, Table, queryPath, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { commerceAmount, commerceKeyPattern, commerceLabel, CommerceReasonAction, providerName } from './CommerceUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const path = '/v1/admin/platform-subscriptions';
const statuses = ['pending', 'active', 'canceled', 'expired', 'revoked'];
const tones = { pending: 'amber', active: 'green', revoked: 'red' };
const subscriptionKey = ({ provider, subscription_id }) => provider + '/' + subscription_id;

function SubscriptionDetails({ api, selected, close, focusRef, refreshKey, canReconcile, action, refreshList }) {
  const { t, time, number } = useLocale();
  const detail = `${path}/${encodeURIComponent(selected.provider)}/${encodeURIComponent(selected.subscription_id)}`;
  const page = usePage(api, detail, refreshKey);
  const subscription = page.data;
  return <Card title={t('subscription.details')} focusRef={focusRef} accessibleName={t('subscription.details')}
    action={<div className="button-row">
      <button className="secondary" type="button" onClick={page.refresh}>{t('commerce.refresh')}</button>
      <button className="secondary" type="button" onClick={close}>{t('subscription.close')}</button>
    </div>}>
    <PageStatus page={page} />
    {subscription && <div className="details subscription-detail">
      <dl className="key-values">
        <div><dt>{t('purchase.provider')}</dt><dd>{providerName(subscription.provider)}</dd></div>
        <div><dt>{t('subscription.id')}</dt><dd className="mono identifier">{subscription.subscription_id}</dd></div>
        <div><dt>{t('guild.accountId')}</dt><dd className="mono identifier">{subscription.account_id}</dd></div>
        <div><dt>{t('purchase.product')}</dt><dd>{subscription.product}</dd></div>
        <div><dt>{t('purchase.minorUnits')}</dt><dd>{commerceAmount(subscription, number)}</dd></div>
        <div><dt>{t('commerce.status')}</dt><dd><Badge tone={tones[subscription.status]}>
          {commerceLabel(t, 'subscription.status', subscription.status)}</Badge></dd></div>
        <div><dt>{t('subscription.billing')}</dt><dd>{commerceLabel(t, 'subscription.billing', subscription.billing_status)}</dd></div>
        <div><dt>{t('subscription.entitlement')}</dt><dd>
          <span className="mono identifier">{subscription.entitlement}</span>
          {typeof subscription.entitled === 'boolean' && <small>{t(subscription.entitled ? 'subscription.entitled' : 'subscription.notEntitled')}</small>}
        </dd></div>
        <div><dt>{t('subscription.periodStart')}</dt><dd>{time(subscription.current_period_start, true)}</dd></div>
        <div><dt>{t('subscription.periodEnd')}</dt><dd>{time(subscription.current_period_end, true)}</dd></div>
        <div><dt>{t('commerce.updated')}</dt><dd>{time(subscription.updated_at, true)}</dd></div>
      </dl>
      {canReconcile && subscription.reconciliation_available && <CommerceReasonAction
        label="subscription.reconcile" reviewLabel="purchase.reconcile.review" action={action} request={{
          path: detail + '/reconcile',
          target: { key: 'subscription.reconcileTarget', values: { id: subscription.subscription_id } },
          onSuccess() {
            page.refresh();
            refreshList();
            return { key: 'subscription.reconciled' };
          },
        }} />}
      {subscription.payments && <section className="subscription-payments" aria-label={t('subscription.payments')}>
        <h3>{t('subscription.payments')}</h3>
        <Table headers={['settlement.transaction', 'commerce.status', 'subscription.periodStart', 'subscription.periodEnd',
          'commerce.updated'].map((key) => t(key))} empty={t('subscription.noPayments')}
          rows={subscription.payments.map((payment) => <tr key={payment.transaction_id}>
            <td className="mono identifier">{payment.transaction_id}</td>
            <td>{commerceLabel(t, 'subscription.payment', payment.state)}</td>
            <td>{time(payment.period_start, true)}</td><td>{time(payment.period_end, true)}</td><td>{time(payment.updated_at, true)}</td>
          </tr>)} />
      </section>}
    </div>}
  </Card>;
}

export function OperatorSubscriptions({ api, refreshKey, canReconcile, action, initialSubscription }) {
  const { t, time } = useLocale();
  const [selected, setSelected] = useState(initialSubscription ?? null);
  const [filters, setFilters] = useState({});
  const pager = usePager();
  const detailFocus = useDetailFocus(selected && subscriptionKey(selected));
  const page = usePage(api, queryPath(path, { ...filters, after: pager.cursor }), refreshKey);

  function updateFilters(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    setFilters({ provider: fields.get('provider').trim(), account_id: fields.get('account_id').trim(), status: fields.get('status') });
    setSelected(null);
    pager.reset();
    page.refresh();
  }

  return <>
    <Card title={t('subscription.filters')}>
      <form className="details" onSubmit={updateFilters}
        onReset={() => { setFilters({}); setSelected(null); pager.reset(); page.refresh(); }}>
        <div className="storage-fields">
          <label>{t('purchase.provider')}<input name="provider" maxLength={24} pattern={commerceKeyPattern} placeholder="steam" /></label>
          <label>{t('guild.accountId')}<input name="account_id" maxLength={64} pattern={commerceKeyPattern} /></label>
          <label>{t('commerce.status')}<select name="status"><option value="">{t('commerce.allStatuses')}</option>
            {statuses.map((status) => <option key={status} value={status}>{t('subscription.status.' + status)}</option>)}</select></label>
        </div>
        <div className="button-row"><button className="primary">{t('room.applyFilters')}</button>
          <button className="secondary" type="reset">{t('audit.clear')}</button></div>
      </form>
    </Card>
    <div className={selected ? 'split' : undefined}>
      <Card title={t('commerce.view.subscriptions')} focusRef={detailFocus.directory} accessibleName={t('commerce.view.subscriptions')}>
        <PageStatus page={page} />
        {page.data && <Table headers={['subscription.providerId', 'guild.accountId', 'purchase.product', 'commerce.status',
          'subscription.periodEnd', 'purchase.action'].map((key) => t(key))} empty={t('subscription.empty')}
          rows={(page.data.subscriptions ?? []).map((subscription) => <tr key={subscriptionKey(subscription)}
            className={selected && subscriptionKey(selected) === subscriptionKey(subscription) ? 'selected' : undefined}>
            <td>{providerName(subscription.provider)}<small className="mono identifier">{subscription.subscription_id}</small></td>
            <td className="mono identifier">{subscription.account_id}</td><td>{subscription.product}</td>
            <td><Badge tone={tones[subscription.status]}>{commerceLabel(t, 'subscription.status', subscription.status)}</Badge></td>
            <td>{time(subscription.current_period_end, true)}</td>
            <td><button type="button" className="secondary" onClick={(event) => {
              detailFocus.remember(event.currentTarget, subscriptionKey(subscription));
              setSelected(subscription);
            }} aria-label={t('subscription.open', { id: subscription.subscription_id })}>{t('notice.view')}</button></td>
          </tr>)} />}
        {(pager.previous || page.data?.next) && <div className="details storage-pagination">
          <Pagination pager={pager} next={page.data?.next} onMove={() => setSelected(null)} />
        </div>}
      </Card>
      {selected && <SubscriptionDetails key={subscriptionKey(selected)} api={api} selected={selected}
        focusRef={detailFocus.panel} close={() => { setSelected(null); detailFocus.restore(); }}
        refreshKey={refreshKey} canReconcile={canReconcile} action={action} refreshList={page.refresh} />}
    </div>
  </>;
}
