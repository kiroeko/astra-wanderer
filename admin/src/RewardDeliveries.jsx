import React, { useState } from 'react';
import { X } from 'lucide-react';
import { Badge, Card, PageStatus, Pagination, Table, queryPath, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const deliveriesPath = '/v1/admin/reward-deliveries';
const filters = { mode: '', state: '' };
const stateTone = { pending: 'neutral', retrying: 'amber', blocked: 'red' };
const failureCodes = new Set(['invalid_intent', 'asset_capacity', 'result_conflict', 'recipient_unavailable', 'delivery_failed']);

function DeliveryState({ value }) {
  const { t } = useLocale();
  const known = Object.hasOwn(stateTone, value);
  return <Badge tone={known ? stateTone[value] : 'neutral'}>{known ? t('reward.state.' + value) : value}</Badge>;
}

function ResourceLink({ view, id, allowed, navigate }) {
  if (!allowed) return <span className="mono identifier">{id}</span>;
  return <a className="mono identifier text-button" href={consoleHref(view, id)}
    onClick={(event) => followConsoleLink(event, () => navigate(view, id))}>{id}</a>;
}

function RewardDetails({ id, api, revision, can, action, navigate, onAccepted, focusRef, close }) {
  const { t, time, number } = useLocale();
  const path = deliveriesPath + '/' + encodeURIComponent(id);
  const page = usePage(api, path, revision);
  const [reason, setReason] = useState('');
  const [accepted, setAccepted] = useState(false);
  const delivery = page.data;
  const reasonText = reason.trim();
  const validReason = reasonText.length > 0 && Array.from(reasonText).length <= 160 && !reasonText.includes('\0');

  function requestRetry(event) {
    event.preventDefault();
    if (!validReason) return;
    action({
      title: { key: 'reward.retry' },
      target: { key: 'reward.retryTarget', values: { id } },
      path: path + '/retry',
      method: 'POST',
      body: { reason: reasonText },
      requestKey: crypto.randomUUID(),
      refreshGlobal: false,
      onSuccess: () => {
        setAccepted(true);
        setReason('');
        onAccepted();
        return { key: 'reward.requestAccepted' };
      },
    });
  }

  const leftQueue = page.failure?.status === 404;
  return <Card title={t('reward.details')} className="reward-detail" focusRef={focusRef} accessibleName={t('reward.details')}
    action={<button className="icon-button" onClick={close} aria-label={t('reward.closeDetails')}><X size={19} /></button>}>
    {leftQueue ? <div className="details">
      <b className="mono identifier">{id}</b>
      <p role="status">{t(accepted ? 'reward.retryLeftQueue' : 'reward.leftQueue')}</p>
      <button className="secondary" onClick={page.refresh}>{t('app.reload')}</button>
    </div> : <PageStatus page={page} />}
    {delivery && <div className="details">
      <b className="mono identifier">{delivery.id}</b>
      <DeliveryState value={delivery.state} />
      <dl className="key-values">
        <div><dt>{t('reward.mode')}</dt><dd>{delivery.mode}</dd></div>
        {delivery.room_id && <div><dt>{t('reward.room')}</dt><dd>
          <ResourceLink view="rooms" id={delivery.room_id} allowed={can('rooms.read')} navigate={navigate} />
        </dd></div>}
        {delivery.tournament_id && <div><dt>{t('reward.tournament')}</dt><dd>
          <ResourceLink view="tournaments" id={delivery.tournament_id} allowed={can('tournaments.read')} navigate={navigate} />
        </dd></div>}
        <div><dt>{t('reward.scoring')}</dt><dd>{t(delivery.score_committed ? 'reward.scoringCommitted'
          : delivery.count_win ? 'reward.scoringPending' : 'reward.scoringNone')}</dd></div>
        <div><dt>{t('reward.attempts')}</dt><dd>{number(delivery.attempts)}</dd></div>
        <div><dt>{t('reward.failure')}</dt><dd>{failureCodes.has(delivery.failure_code) ? t('reward.failure.' + delivery.failure_code)
          : delivery.failure_code || '—'}</dd></div>
        <div><dt>{t('reward.occurred')}</dt><dd>{time(delivery.occurred_at)}</dd></div>
        <div><dt>{t('reward.attempted')}</dt><dd>{time(delivery.attempted_at)}</dd></div>
        <div><dt>{t('reward.retryAt')}</dt><dd>{time(delivery.retry_at)}</dd></div>
      </dl>
      {can('rewards.retry') && delivery.attempts > 0 && <form className="reward-retry" onSubmit={requestRetry}>
        <p>{t('reward.retryHint')}</p>
        <label>{t('reward.reason')}<textarea rows={2} value={reason} required onChange={(event) => setReason(event.target.value)} /></label>
        <div className="button-row"><button className="secondary" disabled={!validReason}>{t('reward.retry')}</button></div>
      </form>}
    </div>}
  </Card>;
}

export function RewardDeliveries({ api, refreshKey, can, action, activeId, navigate }) {
  const { t, time, number } = useLocale();
  const pager = usePager();
  const detailFocus = useDetailFocus(activeId);
  const [draft, setDraft] = useState(filters);
  const [applied, setApplied] = useState(filters);
  const [changes, setChanges] = useState(0);
  const revision = refreshKey + ':' + changes;
  const page = usePage(api, queryPath(deliveriesPath, { ...applied, after: pager.cursor }), revision);

  function apply(event) {
    event.preventDefault();
    setApplied({ ...draft, mode: draft.mode.trim() });
    pager.reset();
  }

  return <div className={activeId ? 'split reward-workspace' : 'reward-workspace'}>
    <Card title={t('reward.queue')} focusRef={detailFocus.directory} accessibleName={t('reward.queue')}>
      <form className="reward-filters" onSubmit={apply}>
        <label>{t('reward.state')}<select value={draft.state} onChange={(event) => setDraft({ ...draft, state: event.target.value })}>
          <option value="">{t('reward.anyState')}</option>
          {Object.keys(stateTone).map((state) => <option key={state} value={state}>{t('reward.state.' + state)}</option>)}
        </select></label>
        <label>{t('reward.mode')}<input value={draft.mode} maxLength={64} pattern="[A-Za-z0-9_.\-]{1,64}"
          placeholder={t('reward.anyMode')} onChange={(event) => setDraft({ ...draft, mode: event.target.value })} /></label>
        <button className="secondary">{t('room.applyFilters')}</button>
      </form>
      <PageStatus page={page} />
      {page.data && <>
        <Table headers={['reward.id', 'reward.mode', 'reward.state', 'reward.attempts', 'reward.retryAt', 'reward.action'].map((key) => t(key))}
          empty={t('reward.empty')} rows={page.data.deliveries.map((entry) => <tr key={entry.id} className={entry.id === activeId ? 'selected' : undefined}>
            <td className="mono identifier">{entry.id}</td><td>{entry.mode}</td><td><DeliveryState value={entry.state} /></td>
            <td>{number(entry.attempts)}</td><td>{time(entry.retry_at)}</td><td><a className="secondary" href={consoleHref('rewards', entry.id)}
              aria-label={t('reward.openDelivery', { id: entry.id })} aria-current={entry.id === activeId ? 'location' : undefined}
              onClick={(event) => followConsoleLink(event, () => {
                detailFocus.remember(event.currentTarget, entry.id);
                navigate('rewards', entry.id);
              })}>{t('reward.open')}</a></td>
          </tr>)} />
        {(pager.previous || page.data.next) && <div className="details account-pages"><Pagination pager={pager} next={page.data.next} /></div>}
      </>}
    </Card>
    {activeId && <RewardDetails key={activeId} id={activeId} api={api} revision={revision} can={can} action={action}
      focusRef={detailFocus.panel} navigate={navigate} close={() => { navigate('rewards'); detailFocus.restore(); }}
      onAccepted={() => setChanges((value) => value + 1)} />}
  </div>;
}
