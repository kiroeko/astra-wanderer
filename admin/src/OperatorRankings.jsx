import React, { useState } from 'react';
import { consoleHref } from './consoleLocation.js';
import { formatMessage, modeLabel } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { Badge, Card, PageStatus, Pagination, queryPath, SectionLinks, Table, usePage, usePager } from './OperatorUI.jsx';

const boardsPath = '/v1/admin/scoreboards';
const tournamentsPath = '/v1/admin/tournaments';
const tournamentCatalogPath = '/v1/admin/rankings/tournaments';
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const orders = new Set(['descending', 'ascending']);
const rules = new Set(['best', 'replace', 'increment', 'decrement']);
const knownLabel = (t, keys, family, key) => keys.has(key) ? t('ranking.' + family + '.' + key) : key;
const decimal = (value) => typeof value === 'string' && /^-?\d+$/.test(value) ? BigInt(value) : value;

function writeReason(value) {
  const reason = String(value ?? '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
  if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) throw new Error('account.invalidReason');
  return reason;
}

function exactScore(value) {
  const text = String(value).trim();
  const score = Number(text);
  if (!/^-?\d+$/.test(text) || !Number.isSafeInteger(score)) throw new Error('ranking.invalidScore');
  return score;
}

function exactWins(value) {
  const wins = String(value).trim();
  if (!/^\d{1,20}$/.test(wins) || BigInt(wins) > (1n << 64n) - 1n) throw new Error('ranking.invalidWins');
  return BigInt(wins).toString();
}

function CreateBoard({ action, close, created }) {
  const { t } = useLocale();
  const [schedule, setSchedule] = useState('none');
  const [error, setError] = useState('');
  function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    try {
      const reason = writeReason(form.get('reason'));
      const name = String(form.get('name')).trim();
      if (!name || [...name].length > 32) throw new Error('ranking.invalidName');
      const resetSeconds = Number(form.get('reset_seconds'));
      const offset = Number(form.get('reset_offset_seconds'));
      if (offset > 0 && offset >= resetSeconds) throw new Error('ranking.invalidOffset');
      setError('');
      action({
        title: { key: 'ranking.create' }, target: { key: 'ranking.namedId', values: { name, id: form.get('key') } }, path: boardsPath, method: 'POST', requestKey: crypto.randomUUID(),
        body: { key: form.get('key'), name, order: form.get('order'), rule: form.get('rule'), reason,
          reset_seconds: resetSeconds, reset_offset_seconds: offset, reset_cron: String(form.get('reset_cron') ?? '').trim(),
          max_submissions: Number(form.get('max_submissions')) },
        onSuccess: (board) => { created(board); return { key: 'ranking.created', values: { name: board.name } }; },
      });
    } catch (failure) { setError(failure.message); }
  }
  return <Card title={t('ranking.create')}><form className="ranking-form details" onSubmit={submit}>
    <div className="ranking-fields">
      <label>{t('ranking.key')}<input name="key" pattern={keyPattern} maxLength={64} required autoFocus /></label>
      <label>{t('ranking.name')}<input name="name" maxLength={64} required /></label>
      <label>{t('ranking.order')}<select aria-label={t('ranking.order')} name="order">
        {[...orders].map((key) => <option key={key} value={key}>{t('ranking.order.' + key)}</option>)}
      </select></label>
      <label>{t('ranking.rule')}<select aria-label={t('ranking.rule')} name="rule">
        {[...rules].map((key) => <option key={key} value={key}>{t('ranking.rule.' + key)}</option>)}
      </select></label>
      <label>{t('ranking.submissionLimit')}<input name="max_submissions" type="number" min="0" max="4294967295" defaultValue="0" required /></label>
      <label>{t('ranking.schedule')}<select aria-label={t('ranking.schedule')} value={schedule} onChange={(event) => setSchedule(event.target.value)}>
        <option value="none">{t('ranking.permanent')}</option><option value="interval">{t('ranking.interval')}</option><option value="cron">{t('ranking.cron')}</option>
      </select></label>
      {schedule === 'interval' && <><label>{t('ranking.resetSeconds')}<input name="reset_seconds" type="number" min="1" max="4294967295" required /></label>
        <label>{t('ranking.resetOffset')}<input name="reset_offset_seconds" type="number" min="0" max="4294967295" defaultValue="0" required /></label></>}
      {schedule === 'cron' && <label>{t('ranking.cronField')}<input name="reset_cron" placeholder="0 0 * * *" maxLength={128} required /></label>}
    </div>
    <label>{t('ranking.reason')}<input name="reason" maxLength={320} required /></label>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row"><button className="primary">{t('ranking.reviewCreate')}</button>
      <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button></div>
  </form></Card>;
}

function ScoreboardDirectory({ page, pager, selected, choose }) {
  const { t, number } = useLocale();
  return <><PageStatus page={page} />{page.data && <>
    <Table headers={['ranking.boards', 'ranking.order', 'ranking.rule', 'ranking.schedule', 'ranking.actions'].map((key) => t(key))} empty={t('ranking.noBoards')} rows={(page.data.boards ?? []).map((board) => <tr
      key={board.id} className={board.id === selected?.id ? 'selected' : undefined}>
      <td><b>{board.name}</b><small className="mono">{board.key}</small></td><td>{knownLabel(t, orders, 'order', board.order)}</td><td>{knownLabel(t, rules, 'rule', board.rule)}</td>
      <td>{board.reset_cron ? t('ranking.cronValue', { value: board.reset_cron })
        : board.reset_seconds ? t('ranking.intervalValue', { seconds: number(board.reset_seconds) }) : t('ranking.permanent')}</td>
      <td><button className="secondary" onClick={() => choose(board)} aria-label={t('ranking.viewBoard', { name: board.name })}>{t('ranking.view')}</button></td>
    </tr>)} />
    {(pager.previous || page.data.next_key) && <div className="ranking-pagination details"><Pagination pager={pager} next={page.data.next_key} /></div>}
  </>}</>;
}

function TournamentDirectory({ page, pager, selected, choose }) {
  const { t, time, number } = useLocale();
  return <><PageStatus page={page} />{page.data && <>
    <Table headers={['ranking.event', 'tournament.startsUTC', 'tournament.endsUTC', 'ranking.entries', 'ranking.actions'].map((key) => t(key))} empty={t('ranking.noEvents')} rows={(page.data.tournaments ?? []).map((tournament) => <tr
      key={tournament.id} className={tournament.id === selected?.id ? 'selected' : undefined}>
      <td><b>{tournament.name}</b><small className="mono">{tournament.canceled_at ? t('ranking.eventCanceled', { mode: tournament.mode }) : tournament.mode}</small></td><td>{time(tournament.starts_at, true)}</td>
      <td>{time(tournament.ends_at, true)}</td><td>{number(decimal(tournament.entrant_count))}</td>
      <td><button className="secondary" onClick={() => choose(tournament)} aria-label={t('ranking.viewEvent', { name: tournament.name })}>{t('ranking.view')}</button></td>
    </tr>)} />
    {(pager.previous || page.data.next_cursor) && <div className="ranking-pagination details"><Pagination pager={pager} next={page.data.next_cursor} /></div>}
  </>}</>;
}

function ScoreWindows({ page, pager, selected, choose }) {
  const { t, time } = useLocale();
  const closed = page.data?.closed ?? [];
  const options = selected && !closed.some((window) => window.id === selected.id) ? [selected, ...closed] : closed;
  return <><PageStatus page={page} />{page.data && <div className="ranking-window-picker">
    <label>{t('ranking.window')}<select aria-label={t('ranking.window')} value={selected?.id ?? ''} onChange={(event) =>
      choose(options.find((window) => String(window.id) === event.target.value) ?? null)}>
      <option value="">{t('ranking.currentWindow')}</option>{options.map((window) => <option key={window.id} value={window.id}>
        {t('ranking.windowOption', { from: time(window.starts_at, true), until: time(window.ends_at, true), id: window.id })}
      </option>)}
    </select></label>
    <Pagination pager={pager} next={page.data.next_before} label={t('ranking.olderWindow')} previousLabel={t('ranking.newerWindow')} />
  </div>}</>;
}

function RankingFilter({ selected, filter, participant = false }) {
  const { t } = useLocale();
  const [value, setValue] = useState(selected);
  return <form className="inline-form ranking-filter" onSubmit={(event) => { event.preventDefault(); filter(value.trim()); }}>
    <label>{t(participant ? 'ranking.participantId' : 'ranking.characterId')}<input value={value} placeholder={t('ranking.characterPlaceholder')} maxLength={64} pattern={keyPattern}
      onChange={(event) => setValue(event.target.value)} /></label>
    <button className="secondary">{t('ranking.search')}</button>
    {selected && <button className="secondary" type="button" onClick={() => { setValue(''); filter(''); }}>{t('ranking.clearFilter')}</button>}
  </form>;
}

const destructiveEffects = {
  remove: 'ranking.effect.remove', disqualify: 'ranking.effect.disqualify', retire: 'ranking.effect.retire',
};

function editableEntry(row) {
  return row?.revision && !row.disqualified && !row.historical_hidden;
}

function RankingEditor({ draft, action, close, changed, conflict }) {
  const { t, number } = useLocale();
  const [error, setError] = useState('');
  const { kind, target, path, revision, windowID, row, historical } = draft;
  const destructive = Boolean(destructiveEffects[kind]);
  const editScores = kind === 'score' || kind === 'tournament-score';
  const title = { key: 'ranking.edit.' + (historical ? 'historical.' : '') + kind };
  const effect = historical ? (destructive ? 'ranking.effect.hide' : 'ranking.effect.display') : destructiveEffects[kind];
  function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    try {
      const body = { reason: writeReason(form.get('reason')) };
      if (revision !== undefined) body.revision = revision;
      if (windowID !== undefined) body.window_id = windowID;
      if (historical) body.historical = true;
      if (editScores) {
        body.score = exactScore(form.get('score'));
        body.secondary_score = exactScore(form.get('secondary_score'));
      }
      if (kind === 'wins') {
        body.wins = exactWins(form.get('wins'));
        if (BigInt(body.wins) > BigInt(row.attempts_used)) throw new Error('ranking.winsExceedAttempts');
      }
      let summary = effect ? { key: 'ranking.effect.target', values: { target, effect: { key: effect } } } : target;
      if (editScores) summary = { key: 'ranking.effect.scores', values: {
        target: summary, score: number(body.score), secondary: number(body.secondary_score),
      } };
      if (kind === 'wins') summary = { key: 'ranking.effect.wins', values: { target: summary, wins: number(decimal(body.wins)) } };
      setError('');
      action({
        title, target: summary,
        path, body, method: destructive ? 'DELETE' : 'PUT', destructive,
        requestKey: crypto.randomUUID(),
        onSuccess: () => { changed(kind); return { key: 'ranking.actionSaved' }; },
        onError: (failure) => {
          if (failure.status !== 404 && failure.status !== 409) return false;
          conflict();
          return true;
        },
      });
    } catch (failure) { setError(failure.message); }
  }
  return <Card title={t(title.key)}><form className="ranking-form details" onSubmit={submit}>
    <p className="ranking-identifier">{formatMessage(t, target)}</p>
    {editScores && <div className="ranking-fields"><label>{t('ranking.score')}<input name="score" defaultValue={row.score} required autoFocus /></label>
      <label>{t('ranking.secondaryScore')}<input name="secondary_score" defaultValue={row.secondary_score} required /></label></div>}
    {kind === 'wins' && <label>{t('ranking.wins')}<input name="wins" inputMode="numeric" defaultValue={row.wins} required autoFocus /></label>}
    <label>{t('ranking.reason')}<input name="reason" maxLength={320} required autoFocus={destructive} /></label>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row"><button className={destructive ? 'danger' : 'primary'}>{t('ranking.review')}</button>
      <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button></div>
  </form></Card>;
}

function Results({ api, action, writable, deletable, refreshKey, selection, tournament, retired }) {
  const { t, number } = useLocale();
  const [character, setCharacter] = useState('');
  const [window, setWindow] = useState(null);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState('');
  const pager = usePager();
  const windowsPager = usePager();
  const readPath = tournament ? `${tournamentsPath}/${encodeURIComponent(selection.id)}/rankings` : `${boardsPath}/${encodeURIComponent(selection.key)}`;
  const idField = tournament ? 'character_id' : 'participant_id';
  const page = usePage(api, queryPath(readPath, { [idField]: character, after: pager.cursor, window: window?.id }), refreshKey);
  const windowsPath = tournament ? null : queryPath(`${readPath}/windows`, { before: windowsPager.cursor });
  const windowsPage = usePage(api, windowsPath, refreshKey);
  const scoreTournament = tournament && (page.data?.tournament ?? selection).scoring === 'score';
  const sameBoard = !tournament && page.data?.board?.id === selection.id;
  const activeEditable = tournament ? page.data?.editable : sameBoard && !page.data.window.closed;
  const historical = !activeEditable && (tournament ? page.data?.historical_editable : sameBoard && page.data.window.closed);
  const showActions = (activeEditable || historical) && (writable || deletable);
  const historicalEntry = draft?.historical && page.data?.entries?.find((row) => row[idField] === draft.row[idField]);
  const showEditor = draft && (draft.historical ? historical && editableEntry(historicalEntry) && (!tournament || historicalEntry.ranked) : activeEditable) &&
    (tournament || !draft.row || page.data?.window.id === draft.windowID) &&
    (destructiveEffects[draft.kind] ? deletable : writable);
  const writePath = tournament ? readPath : `${boardsPath}/${encodeURIComponent(selection.id)}`;
  const context = tournament ? selection.name : { key: 'ranking.namedId', values: { name: selection.name, id: selection.key } };
  function clear() { setDraft(null); setMessage(''); }
  function selectContext(update) { update(); pager.reset(); clear(); }
  function start(kind, row) {
    clear();
    const path = row ? `${writePath}${tournament ? '' : '/entries'}/${encodeURIComponent(row[idField])}` : writePath;
    const windowID = row && !tournament ? page.data.window.id : undefined;
    const scope = historical && windowID !== undefined ? { key: 'ranking.historicalContext', values: { board: context, id: windowID } } : context;
    const player = row && (row.name ? { key: 'ranking.namedId', values: { name: row.name, id: row[idField] } } : row[idField]);
    setDraft({ kind, row, target: row ? { key: 'ranking.rowContext', values: { board: scope, player } } : scope,
      path, revision: row?.revision, windowID, historical: Boolean(row && historical) });
  }
  function updated(kind) {
    clear();
    pager.reset();
    if (kind === 'retire') retired();
  }
  const headers = tournament ? ['rank', 'character', ...(scoreTournament ? ['score', 'secondaryScore'] : ['wins']),
    'attemptsUsed', 'extraAttempts', 'entryStatus'] : ['rank', 'participant', 'score', 'secondaryScore', 'submissionCount'];
  const isWins = tournament && !scoreTournament;
  const editKind = isWins ? 'wins' : scoreTournament ? 'tournament-score' : 'score';
  const editLabel = historical ? (isWins ? 'ranking.correctDisplayWins' : 'ranking.correctDisplayScore')
    : (isWins ? 'ranking.correctWins' : 'ranking.correctScore');
  const deleteLabel = historical ? 'ranking.hide' : (tournament ? 'ranking.edit.disqualify' : 'ranking.remove');
  return <>
    <Card title={formatMessage(t, context)} action={page.data && <Badge tone={activeEditable ? 'green' : 'neutral'}>
      {t(activeEditable ? 'ranking.current' : historical ? 'ranking.historical' : 'ranking.readOnly')}
    </Badge>}>
      <div className="details ranking-controls">
        {!tournament && <ScoreWindows page={windowsPage} pager={windowsPager} selected={window}
          choose={(selected) => selectContext(() => setWindow(selected))} />}
        <RankingFilter participant={!tournament} selected={character} filter={(value) => selectContext(() => setCharacter(value))} />
        <div className="button-row">
          <button className="secondary" onClick={() => { pager.reset(); windowsPager.reset(); page.refresh(); if (!tournament) windowsPage.refresh(); clear(); }}>{t('ranking.refresh')}</button>
          {!tournament && activeEditable && deletable && <button className="danger" onClick={() => start('retire')}>{t('ranking.edit.retire')}</button>}
        </div>
        {message && <p className="notice error" role="alert">{t(message)}</p>}
      </div>
      <PageStatus page={page} />{page.data && <>
        <Table headers={(showActions ? [...headers, 'actions'] : headers).map((key) => t('ranking.' + key))} rows={(page.data.entries ?? []).map((row) => <tr key={row[idField]}>
          <td>{row.rank ? number(decimal(row.rank)) : '—'}</td><td><b>{row.name}</b><small className="mono">{row[idField]}</small></td>
          {tournament ? <>{scoreTournament ? <><td>{number(decimal(row.score))}</td><td>{number(decimal(row.secondary_score))}</td></> : <td>{number(decimal(row.wins))}</td>}<td>{number(decimal(row.attempts_used))}</td><td>{number(decimal(row.extra_attempts))}</td>
            <td>{row.disqualified ? <Badge tone="red">{t('ranking.entry.disqualified')}</Badge> :
              row.historical_hidden ? <Badge>{t('ranking.entry.hidden')}</Badge> : row.ranked ? t('ranking.entry.rank') : t('ranking.entry.unranked')}</td></> :
            <><td>{number(decimal(row.score))}</td><td>{number(decimal(row.secondary_score))}</td><td>{number(decimal(row.submissions))}</td></>}
          {showActions && <td>{editableEntry(row) && <div className="button-row">
            {writable && (!tournament || row.ranked) && <button className="secondary" onClick={() => start(editKind, row)}>{t(editLabel)}</button>}
            {deletable && (!historical || !tournament || row.ranked) && <button className="danger" onClick={() => start(tournament ? 'disqualify' : 'remove', row)}>{t(deleteLabel)}</button>}
          </div>}</td>}
        </tr>)} empty={t(character ? (tournament ? 'ranking.noCharacterScore' : 'ranking.noParticipantScore') : 'ranking.noScores')} />
        {(pager.previous || page.data.next_cursor) && <div className="ranking-pagination details"><Pagination pager={pager} next={page.data.next_cursor} onMove={clear} /></div>}
      </>}
    </Card>
    {showEditor && <RankingEditor key={`${draft.kind}:${draft.row?.[idField] ?? ''}`} draft={draft} action={action}
      close={clear} changed={updated} conflict={() => { setDraft(null); setMessage('ranking.conflict'); pager.reset(); page.refresh(); if (!tournament) windowsPage.refresh(); }} />}
  </>;
}

function RankingCatalog({ tournament, api, action, writable, deletable, refreshKey }) {
  const { t } = useLocale();
  const [selected, setSelected] = useState(null);
  const [creating, setCreating] = useState(false);
  const pager = usePager();
  const page = usePage(api, queryPath(tournament ? tournamentCatalogPath : boardsPath, { after: pager.cursor }), refreshKey);
  const showCreate = creating && writable;
  const directory = { page, pager, selected, choose: (item) => { setCreating(false); setSelected(item); } };
  return <>
    <Card title={t(tournament ? 'ranking.eventsDirectory' : 'ranking.boardsDirectory')} action={!tournament && writable && !showCreate &&
      <button className="primary" onClick={() => setCreating(true)}>{t('ranking.create')}</button>}>
      {tournament ? <TournamentDirectory {...directory} /> : <ScoreboardDirectory {...directory} />}
    </Card>
    {showCreate && <CreateBoard action={action} close={() => setCreating(false)} created={(board) => {
      setCreating(false); setSelected(board); pager.reset();
    }} />}
    {!showCreate && selected && <Results key={selected.id} api={api} action={action} writable={writable} deletable={deletable}
      refreshKey={refreshKey} selection={selected} tournament={tournament} retired={() => { setSelected(null); pager.reset(); }} />}
  </>;
}

function ModeWinResults({ mode, api, refreshKey, seasonId, chooseSeason }) {
  const { t, time, number } = useLocale();
  const [remembered, setRemembered] = useState(null);
  const [character, setCharacter] = useState('');
  const pager = usePager(seasonId);
  const seasonsPager = usePager();
  const path = `/v1/admin/rankings/modes/${encodeURIComponent(mode.key)}`;
  const seasons = usePage(api, queryPath(`${path}/seasons`, { after: seasonsPager.cursor }), refreshKey);
  const wins = usePage(api, queryPath(`${path}/wins`, {
    season: seasonId, character_id: character, after: pager.cursor,
  }), refreshKey);
  const listed = seasons.data?.seasons ?? [];
  const options = seasonId && !listed.some((item) => String(item.id) === seasonId)
    ? [String(remembered?.id) === seasonId ? remembered : { id: seasonId }, ...listed] : listed;

  return <>
    <div className="details ranking-controls">
      <div className="ranking-window-picker">
        <label>{t('ranking.seasonScope')}<select aria-label={t('ranking.seasonScope')} value={seasonId} onChange={(event) => {
          const next = event.target.value;
          setRemembered(options.find((item) => String(item.id) === next) ?? null);
          chooseSeason(next);
        }}>
          <option value="">{t('ranking.lifetimeWins')}</option>
          {options.map((item) => <option key={item.id} value={item.id}>
            {item.name ? t('ranking.seasonOption', { name: item.name, from: time(item.starts_at, true), until: time(item.ends_at, true) })
              : t('ranking.selectedSeason', { id: item.id })}
          </option>)}
        </select></label>
        <Pagination pager={seasonsPager} next={seasons.data?.next_cursor} label={t('ranking.olderSeason')} previousLabel={t('ranking.newerSeason')} />
      </div>
      <PageStatus page={seasons} />
      <RankingFilter selected={character} filter={(value) => { setCharacter(value); pager.reset(); wins.refresh(); }} />
      <div className="button-row">
        <button className="secondary" onClick={() => { pager.reset(); wins.refresh(); }}>{t('ranking.refreshWins')}</button>
      </div>
    </div>
    <PageStatus page={wins} />
    {wins.data && <>
      <Table headers={['rank', 'character', 'wins'].map((key) => t('ranking.' + key))} empty={t(character ? 'ranking.noCharacterScore' : 'ranking.noWins')}
        rows={wins.data.entries.map((row) => <tr key={row.character_id}>
          <td>{number(decimal(row.rank))}</td>
          <td><b>{row.name}</b><small className="mono identifier">{row.character_id}</small></td>
          <td>{number(decimal(row.wins))}</td>
        </tr>)} />
      {!character && (pager.previous || wins.data.next_cursor) &&
        <div className="ranking-pagination details"><Pagination pager={pager} next={wins.data.next_cursor} /></div>}
    </>}
  </>;
}

function ModeWins({ api, refreshKey, params, open }) {
  const { t } = useLocale();
  const page = usePage(api, '/v1/admin/modes', refreshKey);
  const ranked = page.data?.filter((mode) => mode.ranked);
  const selected = ranked?.find((mode) => mode.key === params.mode) ?? ranked?.[0];

  return <Card title={t('ranking.modeWins')} action={selected && <label>{t('ranking.rankedMode')}<select aria-label={t('ranking.rankedMode')} value={selected.key}
    onChange={(event) => open({ section: 'wins', mode: event.target.value })}>
    {ranked.map((mode) => <option key={mode.key} value={mode.key}>{modeLabel(t, mode.key, mode.name)}</option>)}
  </select></label>}>
    <PageStatus page={page} />
    {selected ? <ModeWinResults key={selected.key} mode={selected} api={api} refreshKey={refreshKey}
      seasonId={(!params.mode || params.mode === selected.key) ? params.season || '' : ''}
      chooseSeason={(season) => open({ section: 'wins', mode: selected.key, season })} />
      : ranked && <p className="details">{t('ranking.noRankedModes')}</p>}
  </Card>;
}

export function OperatorRankings({ params, open, ...props }) {
  const { t } = useLocale();
  const sections = [['boards', t('ranking.boards')], ['tournaments', t('ranking.events')], ['wins', t('ranking.modeWins')]];
  const tab = sections.some(([key]) => key === params.section) ? params.section : 'boards';
  const destination = (section) => section === tab ? params : { section };
  return <><SectionLinks label={t('ranking.views')} sections={sections} selected={tab}
    href={(section) => consoleHref('rankings', '', destination(section))} open={(section) => open(destination(section))} />
    {tab === 'wins' ? <ModeWins api={props.api} refreshKey={props.refreshKey} params={params} open={open} /> :
    <RankingCatalog key={tab} tournament={tab === 'tournaments'} {...props} />}</>;
}
