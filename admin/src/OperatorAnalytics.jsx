import React, { useCallback, useState } from 'react';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const empty = { kind: '', mode: '', room: '', source: '' };
const namePattern = '[A-Za-z0-9_.\\-]+';
const namedKinds = new Set(['room.created', 'room.removed', 'seat.joined', 'seat.resumed', 'seat.left',
  'movement.protected_region_denied', 'movement.pose_corrected']);

export function OperatorAnalytics({ api, refreshKey, showAccounts }) {
  const { t, time } = useLocale();
  const [filters, setFilters] = useState(empty);
  const pager = usePager();
  const read = useCallback(async (path) => {
    const raw = await api(path, { responseType: 'text' });
    return JSON.parse(raw, (_key, value, context) => typeof value === 'number' && typeof JSON.rawJSON === 'function'
      ? JSON.rawJSON(context.source) : value);
  }, [api]);
  const page = usePage(read, queryPath('/v1/admin/analytics', { ...filters, after: pager.cursor }), refreshKey);
  const headers = ['recordedAt', 'event', 'source', 'scope', ...(showAccounts ? ['account'] : []), 'properties'];

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    setFilters(Object.fromEntries(Object.keys(empty).map(key => [key, String(fields.get(key)).trim()])));
    pager.reset();
  }

  return <Card title={t('nav.analytics')} action={<button className="secondary" onClick={page.refresh}>{t('app.reload')}</button>}>
    <form className="details filter-grid" onSubmit={submit}>
      <label>{t('analytics.kind')}<input name="kind" maxLength={64} pattern={namePattern} list="analytics-event-kinds" /></label>
      <datalist id="analytics-event-kinds">{Array.from(namedKinds, (kind) =>
        <option key={kind} value={kind}>{t('analytics.kind.' + kind)}</option>)}</datalist>
      <label>{t('analytics.mode')}<input name="mode" maxLength={64} pattern={namePattern} /></label>
      <label>{t('analytics.room')}<input name="room" maxLength={64} pattern={namePattern} /></label>
      <label>{t('analytics.source')}<select name="source">
        <option value="">{t('analytics.allSources')}</option>
        <option value="server">{t('analytics.source.server')}</option>
        <option value="client">{t('analytics.source.client')}</option>
      </select></label>
      <div className="button-row"><button className="primary">{t('analytics.apply')}</button><button type="reset" className="secondary" onClick={() => {
        setFilters(empty);
        pager.reset();
      }}>{t('analytics.clear')}</button></div>
    </form>
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={headers.map((key) => t('analytics.' + key))} empty={t('analytics.empty')} rows={page.data.events.map(event => <tr key={event.sequence}>
        <td><time dateTime={event.recorded_at}>{time(event.recorded_at, true)}</time></td>
        <td><b>{namedKinds.has(event.kind) ? t('analytics.kind.' + event.kind) : event.kind}</b>
          {namedKinds.has(event.kind) && <small className="mono">{event.kind}</small>}</td>
        <td>{t('analytics.source.' + event.source)}</td>
        <td>{event.mode || '—'}{event.room && <small className="mono identifier">{event.room}</small>}</td>
        {showAccounts && <td className="mono identifier">{event.account_id || '—'}</td>}
        <td><details><summary>{t('analytics.showProperties')}</summary><pre>{JSON.stringify(event.properties, null, 2)}</pre></details></td>
      </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details">
        <Pagination pager={pager} next={page.data.next_cursor} />
      </div>}
    </>}
  </Card>;
}
