import React, { useRef, useState } from 'react';
import { Badge, Card, PageStatus, Table, usePage } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { modeLabel, utcInstant } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { UtcDateTimeInput } from './UtcDateTimeInput.jsx';

export function OperatorSeasons({ api, refreshKey, mode, chooseMode, openRankings, writable, action }) {
  const { t, time } = useLocale();
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState('');
  const createButton = useRef(null);
  const modes = usePage(api, '/v1/admin/modes', refreshKey);
  const ranked = modes.data?.filter((item) => item.ranked) ?? [];
  const selected = ranked.find((item) => item.key === mode) ?? ranked[0];
  const seasons = usePage(api, selected ? '/v1/admin/seasons/' + encodeURIComponent(selected.key) : null, refreshKey);
  const label = selected ? modeLabel(t, selected.key, selected.name) : '';

  function closeForm() {
    setCreating(false);
    setError('');
    createButton.current?.focus();
  }

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const name = String(fields.get('name')).trim();
    const starts_at = utcInstant(fields.get('starts'));
    const ends_at = utcInstant(fields.get('ends'));
    if (ends_at <= starts_at) {
      setError('audit.dateOrder');
      return;
    }
    setError('');
    action({ title: { key: 'season.create' }, target: {
      key: 'season.review', values: { name, mode: label, start: time(starts_at), end: time(ends_at) },
    }, path: '/v1/admin/seasons', method: 'POST', body: { mode: selected.key, name, starts_at, ends_at },
    focusAfterSuccess: createButton, refreshGlobal: false, onSuccess: () => { closeForm(); seasons.refresh(); } });
  }

  function rankingLink(season) {
    const params = { section: 'wins', mode: selected.key, season };
    return <a className="secondary" href={consoleHref('rankings', '', params)}
      onClick={(event) => followConsoleLink(event, () => openRankings(params))}>
      {t(season ? 'season.viewSeasonWins' : 'season.viewWins')}</a>;
  }

  return <Card title={t('season.directory')} action={selected && <div className="button-row">
    <label className="labeled-control">{t('ranking.rankedMode')}<select value={selected.key} disabled={creating}
      onChange={(event) => chooseMode(event.target.value)}>
      {ranked.map((item) => <option key={item.key} value={item.key}>{modeLabel(t, item.key, item.name)}</option>)}
    </select></label>
    {openRankings && rankingLink('')}
    {writable && <button type="button" className={creating ? 'secondary' : 'primary'} ref={createButton} aria-expanded={creating}
      aria-controls={creating ? 'season-create' : undefined}
      onClick={() => creating ? closeForm() : setCreating(true)}>{t(creating ? 'common.closeForm' : 'season.create')}</button>}
  </div>}>
    <PageStatus page={modes} />
    {modes.data && !selected && <p className="details">{t('ranking.noRankedModes')}</p>}
    {writable && selected && creating && <form id="season-create" className="season-form inline-create"
      aria-label={t('season.create')} onSubmit={submit}>
      <label>{t('season.name')}<input name="name" maxLength="32" required autoFocus /></label>
      <UtcDateTimeInput name="starts" label={t('tournament.startsUTC')} required />
      <UtcDateTimeInput name="ends" label={t('tournament.endsUTC')} required />
      {error && <p className="notice error" role="alert">{t(error)}</p>}
      <button className="primary">{t('season.create')}</button>
      <button className="secondary" type="button" onClick={closeForm}>{t('common.cancel')}</button>
    </form>}
    <PageStatus page={seasons} />
    {seasons.data && <Table headers={[t('season.name'), t('tournament.startsUTC'), t('tournament.endsUTC'),
      t('tournament.status'), ...(openRankings ? [t('season.standings')] : [])]}
      empty={t('season.noneForMode', { mode: label })} rows={seasons.data.map((season) => {
        const ended = Date.parse(season.ends_at) <= Date.now();
        const scheduled = Date.parse(season.starts_at) > Date.now();
        return <tr key={season.id}><td><b>{season.name}</b></td><td>{time(season.starts_at)}</td><td>{time(season.ends_at)}</td>
          <td><Badge tone={ended ? 'neutral' : scheduled ? 'amber' : 'green'}>
            {t(ended ? 'season.ended' : scheduled ? 'tournament.phase.scheduled' : 'tournament.phase.running')}</Badge></td>
          {openRankings && <td>{rankingLink(season.id)}</td>}</tr>;
      })} />}
  </Card>;
}
