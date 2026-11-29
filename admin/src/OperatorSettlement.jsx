import React, { useState } from 'react';
import { Badge, Card, PageStatus, Pagination, Table, queryPath, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { commerceKeyPattern, commerceLabel, CommerceReasonAction, providerName } from './CommerceUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const path = '/v1/admin/platform-reconciliation';
const statuses = ['open', 'resolved'];

function ProviderReports({ page, refresh }) {
  const { t, time, number } = useLocale();
  return <Card title={t('settlement.providers')} action={<button className="secondary" type="button" onClick={refresh}>{t('commerce.refresh')}</button>}>
    <PageStatus page={page} />
    {page.data && <Table headers={['purchase.provider', 'settlement.stream', 'settlement.cursor', 'settlement.checked', 'settlement.succeeded',
      'settlement.pending', 'settlement.issueCount', 'settlement.error'].map((key) => t(key))} empty={t('settlement.noProviders')}
      rows={(page.data.providers ?? []).map((provider) => <tr key={provider.provider + '/' + provider.stream}>
        <td>{providerName(provider.provider)}</td>
        <td>{commerceLabel(t, 'settlement.stream', provider.stream)}</td>
        <td>{time(provider.cursor_at, true)}</td><td>{time(provider.last_checked_at, true)}</td><td>{time(provider.last_success_at, true)}</td>
        <td>{number(provider.pending)}</td><td>{number(provider.issues)}</td>
        <td>{commerceLabel(t, 'settlement.error', provider.last_error)}</td>
      </tr>)} />}
  </Card>;
}

function IssueDetails({ issue, close, focusRef, canReconcile, action, refresh, openOrder, openSubscription }) {
  const { t, time, number } = useLocale();
  const reference = issue.transaction_id || issue.order_id || issue.subscription_id || issue.id;
  return <Card title={t('settlement.details')} focusRef={focusRef} accessibleName={t('settlement.details')}
    action={<button className="secondary" type="button" onClick={close}>{t('settlement.close')}</button>}>
    <div className="details">
      <dl className="key-values">
        <div><dt>{t('purchase.provider')}</dt><dd>{providerName(issue.provider)}</dd></div>
        <div><dt>{t('settlement.stream')}</dt><dd>{commerceLabel(t, 'settlement.stream', issue.stream)}</dd></div>
        <div><dt>{t('settlement.transaction')}</dt><dd className="mono identifier">{issue.transaction_id || '—'}</dd></div>
        <div><dt>{t('purchase.order')}</dt><dd className="mono identifier">{issue.order_id || '—'}</dd></div>
        <div><dt>{t('subscription.id')}</dt><dd className="mono identifier">{issue.subscription_id || '—'}</dd></div>
        <div><dt>{t('commerce.status')}</dt><dd><Badge tone={issue.status === 'resolved' ? 'green' : 'amber'}>
          {commerceLabel(t, 'settlement.status', issue.status)}</Badge></dd></div>
        <div><dt>{t('settlement.sourceStatus')}</dt><dd>{issue.source_status || '—'}</dd></div>
        <div><dt>{t('settlement.outcome')}</dt><dd>{commerceLabel(t, 'settlement.outcome', issue.outcome)}</dd></div>
        <div><dt>{t('settlement.firstSeen')}</dt><dd>{time(issue.first_seen_at, true)}</dd></div>
        <div><dt>{t('commerce.updated')}</dt><dd>{time(issue.updated_at, true)}</dd></div>
        <div><dt>{t('settlement.attempts')}</dt><dd>{number(issue.attempts)}</dd></div>
      </dl>
      <div className="button-row">
        {issue.order_id && issue.outcome !== 'unfulfilled' && <button className="secondary" type="button"
          onClick={() => openOrder({ provider: issue.provider, order_id: issue.order_id })}>{t('settlement.openOrder')}</button>}
        {issue.subscription_id && <button className="secondary" type="button"
          onClick={() => openSubscription({ provider: issue.provider, subscription_id: issue.subscription_id })}>{t('settlement.openSubscription')}</button>}
      </div>
      {canReconcile && issue.status === 'open' && <CommerceReasonAction label="settlement.retry"
        reviewLabel="settlement.reviewRetry" action={action} request={{
          path: `${path}/issues/${encodeURIComponent(issue.id)}/retry`,
          target: { key: 'settlement.retryTarget', values: { id: reference } },
          onSuccess() {
            refresh();
            return { key: 'settlement.queued' };
          },
        }} />}
    </div>
  </Card>;
}

export function OperatorSettlement({ api, refreshKey, canReconcile, action, openOrder, openSubscription }) {
  const { t, time } = useLocale();
  const [filters, setFilters] = useState({ status: 'open' });
  const [selected, setSelected] = useState(null);
  const pager = usePager();
  const summary = usePage(api, path, refreshKey);
  const page = usePage(api, queryPath(path + '/issues', { ...filters, after: pager.cursor }), refreshKey);
  const issue = page.loading ? selected : page.data?.issues?.find((row) => row.id === selected?.id);
  const detailFocus = useDetailFocus(issue?.id);

  function refresh() { summary.refresh(); page.refresh(); }

  function apply(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    setFilters({ provider: fields.get('provider').trim(), status: fields.get('status') });
    setSelected(null);
    pager.reset();
    page.refresh();
  }

  return <>
    <ProviderReports page={summary} refresh={refresh} />
    <Card title={t('settlement.filters')}>
      <form className="details" onSubmit={apply} onReset={() => { setFilters({ status: 'open' }); setSelected(null); pager.reset(); page.refresh(); }}>
        <div className="storage-fields">
          <label>{t('purchase.provider')}<input name="provider" maxLength={24} pattern={commerceKeyPattern} placeholder="steam" /></label>
          <label>{t('commerce.status')}<select name="status" defaultValue="open"><option value="">{t('commerce.allStatuses')}</option>
            {statuses.map((status) => <option key={status} value={status}>{t('settlement.status.' + status)}</option>)}</select></label>
        </div>
        <div className="button-row"><button className="primary">{t('room.applyFilters')}</button>
          <button className="secondary" type="reset">{t('audit.clear')}</button></div>
      </form>
    </Card>
    <div className={issue ? 'split' : undefined}>
      <Card title={t('settlement.issues')} focusRef={detailFocus.directory} accessibleName={t('settlement.issues')}>
        <PageStatus page={page} />
        {page.data && <Table headers={['commerce.updated', 'purchase.provider', 'settlement.transaction', 'settlement.outcome', 'commerce.status',
          'purchase.action'].map((key) => t(key))} empty={t('settlement.noIssues')}
          rows={(page.data.issues ?? []).map((row) => {
            const reference = row.transaction_id || row.order_id || row.subscription_id || row.id;
            return <tr key={row.id} className={row.id === selected?.id ? 'selected' : undefined}>
              <td>{time(row.updated_at, true)}</td><td>{providerName(row.provider)}</td>
              <td className="mono identifier">{reference}</td>
              <td>{commerceLabel(t, 'settlement.outcome', row.outcome)}</td>
              <td><Badge tone={row.status === 'resolved' ? 'green' : 'amber'}>{commerceLabel(t, 'settlement.status', row.status)}</Badge></td>
              <td><button className="secondary" type="button" aria-label={t('settlement.open', { id: reference })}
                onClick={(event) => { detailFocus.remember(event.currentTarget, row.id); setSelected(row); }}>{t('notice.view')}</button></td>
            </tr>;
          })} />}
        {(pager.previous || page.data?.next_after) && <div className="details storage-pagination">
          <Pagination pager={pager} next={page.data?.next_after} onMove={() => setSelected(null)} />
        </div>}
      </Card>
      {issue && <IssueDetails key={issue.id} issue={issue} focusRef={detailFocus.panel} canReconcile={canReconcile}
        close={() => { setSelected(null); detailFocus.restore(); }} action={action} refresh={refresh}
        openOrder={openOrder} openSubscription={openSubscription} />}
    </div>
  </>;
}
