import React, { useEffect, useId, useRef, useState } from 'react';
import { AdvancedFilters, Badge, Card, PageStatus, Pagination, queryPath, Table, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { modeLabel, utcInstant } from './i18n/catalog.js';
import { UtcDateTimeInput } from './UtcDateTimeInput.jsx';

const tournamentsPath = '/v1/admin/tournaments';
const seriesPath = tournamentsPath + '/series';
const maxCount = '4294967295';
const seriesPageSize = 20;

function tournamentPath(id) {
  return tournamentsPath + '/' + encodeURIComponent(id);
}

function phase(tournament, now = Date.now()) {
  if (tournament.canceled_at) return 'canceled';
  if (tournament.settled_at) return 'settled';
  if (Date.parse(tournament.starts_at) > now) return 'scheduled';
  if (Date.parse(tournament.ends_at) <= now) return 'pending';
  return 'running';
}

function TournamentStatus({ tournament }) {
  const { t, time } = useLocale();
  const status = phase(tournament);
  return <><Badge tone={status === 'running' ? 'green' : status === 'pending' ? 'amber' : 'neutral'}>
    {t('tournament.phase.' + status)}</Badge>
    {(tournament.canceled_at || tournament.settled_at) && <small>{time(tournament.canceled_at || tournament.settled_at)}</small>}</>;
}

function TournamentTable({ items, activeId, open }) {
  const { t, time, number } = useLocale();
  const cap = (value) => value > 0 ? number(value) : t('tournament.unlimited');
  return <Table headers={['name', 'mode', 'starts', 'ends', 'entrants', 'attemptLimit', 'status', 'winner'].map((key) => t('tournament.' + key))}
    rows={items.map((item) => <tr key={item.id} className={item.id === activeId ? 'selected' : undefined}>
      <td><button className="text-button" onClick={(event) => open(item.id, event.currentTarget)}>{item.name}</button>
        {item.series_id && <small>{t('tournament.seriesTag')}</small>}</td><td>{item.mode}</td>
      <td>{time(item.starts_at)}</td><td>{time(item.ends_at)}</td><td>{number(item.entrant_count)} / {cap(item.max_entrants)}</td>
      <td>{cap(item.max_attempts)}</td><td><TournamentStatus tournament={item} /></td><td className="mono">{item.winner || '—'}</td>
    </tr>)} />;
}

function TournamentFilters({ modes, filters, apply }) {
  const { t } = useLocale();
  return <form className="details" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    apply({
      name: fields.get('name').trim(), id: fields.get('id').trim(), mode: fields.get('mode'),
      starts_before: utcInstant(fields.get('starts_before')), ends_after: utcInstant(fields.get('ends_after')),
    });
  }} onReset={() => apply({})}>
    <div className="filter-row">
      <label>{t('tournament.name')}<input type="search" name="name" maxLength="32" /></label>
      <button className="secondary">{t('tournament.search')}</button>
      <button type="reset" className="secondary">{t('tournament.clearFilters')}</button></div>
    <AdvancedFilters activeCount={[filters.id, filters.mode, filters.starts_before, filters.ends_after].filter(Boolean).length}>
      <div className="tournament-filters">
        <label>{t('tournament.id')}<input type="search" name="id" maxLength="64" pattern="[A-Za-z0-9_.\u002d]+" /></label>
        <label>{t('tournament.mode')}<select name="mode"><option value="">{t('tournament.allModes')}</option>
          {modes.map((item) => <option key={item.key} value={item.key}>{modeLabel(t, item.key, item.name)}</option>)}
        </select></label>
        <UtcDateTimeInput name="starts_before" label={t('tournament.startsBefore')} />
        <UtcDateTimeInput name="ends_after" label={t('tournament.endsAfter')} />
      </div>
    </AdvancedFilters>
  </form>;
}

function TournamentForm({ modes, action, formId, onSaved, close, series = false }) {
  const { t } = useLocale();
  const hasRanked = modes.some((mode) => mode.ranked);
  const [scoring, setScoring] = useState(hasRanked ? 'wins' : 'score');
  const [schedule, setSchedule] = useState('fixed');
  const candidates = scoring === 'wins' ? modes.filter((mode) => mode.ranked) : modes;
  const titleKey = series ? 'tournament.createSeries' : 'tournament.create';
  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const name = fields.get('name').trim();
    const body = {
      name, mode: fields.get('mode'), scoring, reward_gold: Number(fields.get('gold')),
      starts_at: utcInstant(fields.get('starts_at')), ends_at: utcInstant(fields.get('ends_at')) || undefined,
      sort_order: fields.get('sort_order') ?? undefined, score_rule: fields.get('score_rule') ?? undefined,
      max_entrants: Number(fields.get('max_entrants')), max_attempts: Number(fields.get('max_attempts')),
    };
    if (series) {
      const item = fields.get('item').trim();
      Object.assign(body, {
        key: fields.get('key').trim(), duration_seconds: Number(fields.get('duration_seconds')),
        reset_seconds: schedule === 'fixed' ? Number(fields.get('reset_seconds')) : undefined,
        reset_offset_seconds: schedule === 'fixed' ? Number(fields.get('offset')) : undefined,
        reset_cron: schedule === 'calendar' ? fields.get('reset_cron').trim() : undefined,
        reward_item: item ? { key: item, quantity: Number(fields.get('quantity')) } : undefined,
      });
    }
    action({ title: { key: titleKey }, target: name, path: series ? seriesPath : tournamentsPath, method: 'POST', body, refreshGlobal: false,
      onSuccess: onSaved });
  }
  return <form id={formId} aria-label={t(titleKey)} className="season-form inline-create" onSubmit={submit}>
    {series && <label>{t('tournament.seriesKey')}<input name="key" maxLength="48" pattern="[A-Za-z0-9_.\u002d]+" required autoFocus /></label>}
    <label>{t('tournament.name')}<input name="name" maxLength="32" required autoFocus={!series} /></label>
    <label>{t('tournament.scoring')}<select name="scoring" value={scoring} onChange={(event) => setScoring(event.target.value)}>
      <option value="wins" disabled={!hasRanked}>{t('tournament.scoring.wins')}</option><option value="score">{t('tournament.scoring.score')}</option>
    </select></label>
    <label>{t('tournament.mode')}<select name="mode" required>
      {candidates.map((mode) => <option key={mode.key} value={mode.key}>{modeLabel(t, mode.key, mode.name)}</option>)}
    </select></label>
    {scoring === 'score' && <>
      <label>{t('tournament.order')}<select name="sort_order" defaultValue="descending">
        {['descending', 'ascending'].map((order) => <option key={order} value={order}>{t('tournament.order.' + order)}</option>)}
      </select></label>
      <label>{t('tournament.scoreRule')}<select name="score_rule" defaultValue="best">
        {['best', 'replace', 'increment', 'decrement'].map((rule) => <option key={rule} value={rule}>{t('tournament.rule.' + rule)}</option>)}
      </select></label>
    </>}
    <UtcDateTimeInput name="starts_at" label={t(series ? 'tournament.firstStartUTC' : 'tournament.startsUTC')} required />
    <UtcDateTimeInput name="ends_at" label={t(series ? 'tournament.plannedEndUTC' : 'tournament.endsUTC')} required={!series} />
    {series && <>
      <label>{t('tournament.duration')}<input name="duration_seconds" type="number" min="1" required /></label>
      <label>{t('tournament.schedule')}<select value={schedule} onChange={(event) => setSchedule(event.target.value)}>
        <option value="fixed">{t('tournament.fixed')}</option><option value="calendar">{t('tournament.calendar')}</option>
      </select></label>
      {schedule === 'fixed' ? <>
        <label>{t('tournament.period')}<input name="reset_seconds" type="number" min="1" required /></label>
        <label>{t('tournament.offset')}<input name="offset" type="number" min="0" defaultValue="0" required /></label>
      </> : <label>{t('tournament.cron')}<input name="reset_cron" maxLength="128" placeholder="0 0 1 * *" required /></label>}
    </>}
    <label>{t('tournament.championGold')}<input name="gold" type="number" min={series ? '0' : '1'} max="1000000" defaultValue="100" required /></label>
    {series && <>
      <label>{t('tournament.championItem')}<input name="item" maxLength="64" /></label>
      <label>{t('tournament.itemCount')}<input name="quantity" type="number" min="1" max="1000000" defaultValue="1" /></label>
    </>}
    <label>{t('tournament.entrantLimit')}<input name="max_entrants" type="number" min="0" max={maxCount} defaultValue="0" /></label>
    <label>{t('tournament.attemptLimit')}<input name="max_attempts" type="number" min="0" max={maxCount} defaultValue="0" /></label>
    <small>{t('tournament.noLimitHint')}</small>
    <button className="primary">{t(titleKey)}</button>
    <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button>
  </form>;
}

function TournamentDirectoryCard({ title, modes, writable, action, onSaved, focusRef, series, children }) {
  const { t } = useLocale();
  const [creating, setCreating] = useState(false);
  const trigger = useRef(null);
  const formId = useId();
  const close = () => {
    setCreating(false);
    trigger.current?.focus();
  };
  const canCreate = writable && modes.length > 0;

  return <Card title={title} focusRef={focusRef} accessibleName={title} action={canCreate &&
    <button className={creating ? 'secondary' : 'primary'} ref={trigger} type="button" aria-expanded={creating}
      aria-controls={creating ? formId : undefined} onClick={() => creating ? close() : setCreating(true)}>
      {t(creating ? 'common.closeForm' : series ? 'tournament.createSeries' : 'tournament.create')}</button>}>
    {canCreate && creating && <TournamentForm formId={formId} modes={modes}
      action={(operation) => action({ ...operation, focusAfterSuccess: trigger })} series={series} close={close}
      onSaved={() => { close(); onSaved(); }} />}
    {children}
  </Card>;
}

function TournamentDetail({ id, api, refreshKey, writable, action, onChange, close, focusRef }) {
  const { t, time, number } = useLocale();
  const page = usePage(api, tournamentPath(id), refreshKey);
  const item = page.data;
  const [canceling, setCanceling] = useState(false);
  const focus = useRef(null);
  useEffect(() => {
    if (canceling) focus.current?.focus();
  }, [canceling]);
  const status = item && phase(item);
  const canCancel = writable && item && (status === 'scheduled' || status === 'running' || status === 'pending');
  function cancel(event) {
    event.preventDefault();
    const reason = new FormData(event.currentTarget).get('reason').trim();
    if (!reason) return;
    action({ title: { key: 'tournament.cancel' }, target: item.name + ' · ' + item.id,
      path: tournamentPath(id) + '/cancel', method: 'POST', body: { reason },
      requestKey: crypto.randomUUID(), destructive: true, refreshGlobal: false,
      onSuccess: () => { setCanceling(false); onChange(); return { key: 'tournament.canceled' }; } });
  }
  function grant(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const character = fields.get('character_id').trim();
    const target = item.name + ' · ' + character;
    action({ title: { key: 'tournament.grant' }, target, path: tournamentPath(id) + '/attempts', method: 'POST',
      body: { character_id: character, amount: Number(fields.get('amount')), request_id: crypto.randomUUID() }, refreshGlobal: false,
      onSuccess: (receipt) => ({ key: 'tournament.grantReceipt', values: { used: receipt.attempts_used, limit: receipt.max_attempts } }) });
  }
  return <Card title={item?.name ?? t('tournament.details')} focusRef={focusRef} accessibleName={t('tournament.details')}
    action={<button className="secondary" onClick={close}>{t('common.close')}</button>}>
    <PageStatus page={page} />
    {item && <div className="details tournament-detail">
      <dl className="key-values">
        <div><dt>{t('tournament.id')}</dt><dd className="mono identifier">{id}</dd></div>
        <div><dt>{t('tournament.mode')}</dt><dd>{item.mode}</dd></div>
        <div><dt>{t('tournament.starts')}</dt><dd>{time(item.starts_at)}</dd></div>
        <div><dt>{t('tournament.ends')}</dt><dd>{time(item.ends_at)}</dd></div>
        <div><dt>{t('tournament.status')}</dt><dd><TournamentStatus tournament={item} /></dd></div>
        <div><dt>{t('tournament.scoring')}</dt><dd>{t('tournament.scoring.' + item.scoring)}</dd></div>
        <div><dt>{t('tournament.championGold')}</dt><dd>{number(item.reward_gold)}</dd></div>
        <div><dt>{t('tournament.winner')}</dt><dd className="mono">{item.winner || '—'}</dd></div>
      </dl>
      {canCancel && (canceling ? <>
        <p>{t('tournament.cancelEffect')}</p>
        <form className="inline-form" onSubmit={cancel}>
          <label>{t('tournament.cancelReason')}<input ref={focus} name="reason" maxLength="160" required /></label>
          <button className="danger">{t('tournament.reviewCancel')}</button>
          <button type="button" className="secondary" onClick={() => setCanceling(false)}>{t('common.back')}</button>
        </form>
      </> : <button className="danger" onClick={() => setCanceling(true)}>{t('tournament.cancel')}</button>)}
      {writable && status === 'running' && item.max_attempts > 0 && <form className="inline-form" onSubmit={grant}>
        <label>{t('tournament.character')}<input name="character_id" maxLength="64" required /></label>
        <label>{t('tournament.grantCount')}<input name="amount" type="number" min="1" max={maxCount} required /></label>
        <button className="secondary">{t('tournament.grant')}</button>
      </form>}
    </div>}
  </Card>;
}

function SeriesInstances({ series, api, refreshKey, activeId, open, close }) {
  const { t } = useLocale();
  const pager = usePager();
  const page = usePage(api, queryPath(seriesPath + '/' + encodeURIComponent(series.key) + '/instances', { before: pager.cursor }), refreshKey);
  return <Card title={t('tournament.seriesInstances', { name: series.name })}
    action={<button className="secondary" onClick={close}>{t('common.close')}</button>}>
    <PageStatus page={page} />
    {page.data && <>
      <TournamentTable items={page.data.instances} activeId={activeId} open={open} />
      <div className="details"><Pagination pager={pager} next={page.data.next_before} /></div>
    </>}
  </Card>;
}

function TournamentSeries({ api, refreshKey, activeId, open, modes, writable, action, onSaved }) {
  const { t, time, number } = useLocale();
  const [selected, setSelected] = useState(null);
  const pager = usePager();
  const page = usePage(api, queryPath(seriesPath, { after: pager.cursor, limit: seriesPageSize + 1 }), refreshKey);
  const displayed = page.data?.slice(0, seriesPageSize);
  const next = page.data?.length > seriesPageSize ? displayed.at(-1).key : '';
  return <>
    <TournamentDirectoryCard title={t('tournament.series')} modes={modes} writable={writable} action={action} onSaved={onSaved} series>
      <PageStatus page={page} />
      {displayed && <>
        <Table headers={['series', 'mode', 'firstStart', 'schedule', 'duration', 'plannedEnd', 'instances'].map((key) => t('tournament.' + key))}
          rows={displayed.map((item) => <tr key={item.id}>
            <td><b>{item.name}</b><small>{item.key}</small></td><td>{item.mode}</td><td>{time(item.starts_at)}</td>
            <td>{item.reset_cron || t('tournament.seconds', { count: number(item.reset_seconds) })}
              {item.reset_offset_seconds > 0 && <small>{t('tournament.offsetValue', { count: number(item.reset_offset_seconds) })}</small>}</td>
            <td>{t('tournament.seconds', { count: number(item.duration_seconds) })}</td><td>{time(item.ends_at)}</td>
            <td><button className="secondary" onClick={() => setSelected(item)}>{t('tournament.viewInstances')}</button></td>
          </tr>)} />
        <div className="details"><Pagination pager={pager} next={next} onMove={() => setSelected(null)} /></div>
      </>}
    </TournamentDirectoryCard>
    {selected && <SeriesInstances key={selected.key} series={selected} api={api} refreshKey={refreshKey} activeId={activeId} open={open}
      close={() => setSelected(null)} />}
  </>;
}

export function Tournaments({ modes, writable, action, api, refreshKey, activeId, open }) {
  const { t } = useLocale();
  const [filters, setFilters] = useState({});
  const [revision, setRevision] = useState(0);
  const pager = usePager();
  const detailFocus = useDetailFocus(activeId);
  const current = String(refreshKey) + '/' + revision;
  const page = usePage(api, queryPath(tournamentsPath, { ...filters, after: pager.cursor }), current);
  const changed = () => setRevision((value) => value + 1);
  function show(id, trigger) {
    detailFocus.remember(trigger, id);
    open(id);
  }
  return <>
    {activeId && <TournamentDetail key={activeId} id={activeId} api={api} refreshKey={current} writable={writable} action={action}
      focusRef={detailFocus.panel} onChange={changed} close={() => { open(''); detailFocus.restore(); }} />}
    <TournamentDirectoryCard title={t('tournament.directory')} focusRef={detailFocus.directory} modes={modes}
      writable={writable} action={action} onSaved={changed}>
      <TournamentFilters modes={modes} filters={filters} apply={(next) => { setFilters(next); pager.reset(); page.refresh(); }} />
      <PageStatus page={page} />
      {page.data && <>
        <TournamentTable items={page.data.tournaments} activeId={activeId} open={show} />
        <div className="details"><Pagination pager={pager} next={page.data.next_cursor} /></div>
      </>}
    </TournamentDirectoryCard>
    <TournamentSeries api={api} refreshKey={current} activeId={activeId} open={show} modes={modes} writable={writable} action={action} onSaved={changed} />
  </>;
}
