import React, { useRef, useState } from 'react';
import { utcInstant } from './i18n/catalog.js';
import english from './i18n/messages/en.json';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { AdvancedFilters, Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { UtcDateTimeInput } from './UtcDateTimeInput.jsx';

const auditPath = '/v1/admin/audit';
const pageSize = 20;
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const actionPrefix = 'audit.action.';
const actionKeys = new Set(Object.keys(english)
  .filter((key) => key.startsWith(actionPrefix))
  .map((key) => key.slice(actionPrefix.length)));
const outcomeTone = { success: 'green', failed: 'red', pending: 'amber' };
const emptyFilter = { actor_id: '', action: '', target: '', from: '', until: '' };

function AuditActors({ api, refreshKey, choose, close }) {
  const { t } = useLocale();
  const [search, setSearch] = useState('');
  const pager = usePager();
  const page = usePage(api, queryPath(auditPath + '/actors', { search, after: pager.cursor }), refreshKey);

  return <Card title={t('audit.historicalActors')} action={<button className="secondary" onClick={close}>{t('audit.closeActors')}</button>}>
    <form className="details audit-actor-search" onSubmit={(event) => {
      event.preventDefault();
      setSearch(String(new FormData(event.currentTarget).get('search')).trim());
      pager.reset();
    }}>
      <label>{t('audit.actorSearch')}<input name="search" maxLength={128} autoFocus /></label>
      <button className="primary">{t('audit.search')}</button>
    </form>
    <PageStatus page={page} />
    {page.data && <Table headers={['audit.actor', 'audit.actorId', 'audit.actions'].map((key) => t(key))}
      empty={t('audit.noActors')} rows={page.data.actors.map((actor) => <tr key={actor.id}>
        <td>{actor.display_name || t('audit.actorUnavailable')}</td><td><span className="mono identifier">{actor.id}</span></td>
        <td><button className="secondary" onClick={() => choose(actor.id)}
          aria-label={t('audit.pickActor', { actor: actor.display_name || actor.id })}>{t('audit.pick')}</button></td>
      </tr>)} />}
    {(pager.previous || page.data?.next) && <div className="details audit-pages">
      <Pagination pager={pager} next={page.data?.next} />
    </div>}
  </Card>;
}

export function OperatorAudit({ api, refreshKey, open }) {
  const { t, time } = useLocale();
  const actionName = (key) => actionKeys.has(key) ? t(actionPrefix + key) : key;
  const [draft, setDraft] = useState(emptyFilter);
  const [filters, setFilters] = useState(emptyFilter);
  const [error, setError] = useState('');
  const [showActors, setShowActors] = useState(false);
  const actorInput = useRef(null);
  const pager = usePager();
  const page = usePage(api, queryPath(auditPath, { ...filters, before: pager.cursor, limit: pageSize + 1 }), refreshKey);
  const entries = page.data?.slice(0, pageSize) ?? [];
  const next = page.data?.length > pageSize ? entries.at(-1).id : undefined;

  function update(event) {
    const { name, value } = event.target;
    setDraft((current) => ({ ...current, [name]: value }));
  }

  function apply(event) {
    event.preventDefault();
    let from, until;
    try {
      from = utcInstant(draft.from);
      until = utcInstant(draft.until);
    } catch {
      setError('audit.invalidDate');
      return;
    }
    if (from && until && from >= until) {
      setError('audit.dateOrder');
      return;
    }
    setFilters({ actor_id: draft.actor_id.trim(), action: draft.action.trim(), target: draft.target.trim(), from, until });
    setError('');
    pager.reset();
  }

  function clear() {
    setDraft(emptyFilter);
    setFilters(emptyFilter);
    setError('');
    pager.reset();
  }

  function closeActorSearch() {
    setShowActors(false);
    actorInput.current?.focus();
  }

  return <>
    <Card title={t('audit.filters')} action={<button className="secondary" type="button" aria-expanded={showActors}
      onClick={() => setShowActors(!showActors)}>{t('audit.findActor')}</button>}>
      <form className="details" onSubmit={apply}>
        <div className="filter-row">
          <label>{t('audit.actorId')}<input ref={actorInput} name="actor_id" value={draft.actor_id} maxLength={64} pattern={keyPattern} onChange={update} /></label>
          <button className="secondary">{t('room.applyFilters')}</button>
          <button className="secondary" type="button" onClick={clear}>{t('audit.clear')}</button>
        </div>
        <AdvancedFilters activeCount={[filters.action, filters.target, filters.from, filters.until].filter(Boolean).length}><div className="audit-fields">
          <label>{t('audit.action')}<input name="action" value={draft.action} maxLength={64} pattern={keyPattern} list="audit-actions" onChange={update} /></label>
          <datalist id="audit-actions">{[...actionKeys].map((key) => <option key={key} value={key} label={actionName(key)} />)}</datalist>
          <label>{t('audit.target')}<input name="target" value={draft.target} maxLength={160} onChange={update} /></label>
          <UtcDateTimeInput name="from" label={t('audit.from')} seconds value={draft.from}
            onValueChange={(from) => setDraft((current) => ({ ...current, from }))} />
          <UtcDateTimeInput name="until" label={t('audit.until')} seconds value={draft.until}
            onValueChange={(until) => setDraft((current) => ({ ...current, until }))} />
        </div></AdvancedFilters>
        {error && <p className="notice error" role="alert">{t(error)}</p>}
      </form>
    </Card>
    {showActors && <AuditActors api={api} refreshKey={refreshKey} close={closeActorSearch} choose={(actorId) => {
      setDraft((current) => ({ ...current, actor_id: actorId }));
      closeActorSearch();
    }} />}
    <Card title={t('audit.history')}>
      <PageStatus page={page} />
      {page.data && <Table headers={['audit.when', 'audit.actor', 'audit.action', 'audit.target', 'audit.outcome', 'app.details'].map((key) => t(key))}
        empty={t('audit.empty')} rows={entries.map((event) => {
          const knownOutcome = Object.hasOwn(outcomeTone, event.outcome);
          return <tr key={event.id}>
            <td>{time(event.created_at, true)}</td><td>{event.actor || t('audit.actorUnavailable')}<small className="mono identifier">{event.actor_id}</small></td>
            <td>{actionName(event.action)}</td><td><span className="mono identifier">{event.target}</span></td>
            <td><Badge tone={knownOutcome ? outcomeTone[event.outcome] : 'neutral'}>
              {knownOutcome ? t('audit.outcome.' + event.outcome) : event.outcome}
            </Badge></td>
            <td><button className="secondary" onClick={() => open(event)}
              aria-label={t('audit.inspectAction', { action: actionName(event.action) })}>{t('notice.view')}</button></td>
          </tr>;
        })} />}
      {(pager.previous || next) && <div className="details audit-pages">
        <Pagination pager={pager} next={next} label={t('audit.older')} previousLabel={t('audit.newer')} />
      </div>}
    </Card>
  </>;
}
