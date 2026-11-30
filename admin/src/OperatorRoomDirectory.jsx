import React, { lazy, Suspense, useState } from 'react';
import { X } from 'lucide-react';
import { AdvancedFilters, Badge, Card, PageStatus, Pagination, queryPath, Table, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { RoomInspection } from './RoomInspection.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { modeAdmissionPath } from './RuntimeSettings.jsx';
import { modeLabel } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const path = '/v1/admin/rooms';
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const roomLabel = /^([a-z0-9_.-]{1,24})=([A-Za-z0-9_.-]{1,48})$/;
const seatStates = ['reserved', 'connected', 'reconnecting'];
const RoomPolicyControls = lazy(() => import('./RoomPolicyControls.jsx').then((module) => ({ default: module.RoomPolicyControls })));

export function RoomStatus({ room }) {
  const { t } = useLocale();
  if (room.failure) return <Badge tone="red">{t('room.unavailable')}</Badge>;
  if (room.draining) return <Badge tone="amber">{t('room.draining')}</Badge>;
  return room.accepting ? <Badge tone="green">{t('room.open')}</Badge> : <Badge tone="amber">{t('room.locked')}</Badge>;
}

export function SeatMeter({ room }) {
  const { t, number } = useLocale();
  const used = room.connected + room.reserved + room.reconnecting;
  return <div className="seat-meter"><progress max={room.capacity} value={used} aria-label={t('room.seats')} /><span>{number(used)} / {number(room.capacity)}</span></div>;
}

function RoomVisibility({ room }) {
  const { t } = useLocale();
  if (room.parent_room_id) return <Badge>{t('room.visibility.child')}</Badge>;
  if (room.unlisted) return <Badge>{t('room.visibility.unlisted')}</Badge>;
  if (!room.listed) return <Badge tone="amber">{t('room.visibility.pending')}</Badge>;
  return <Badge tone="green">{t('room.visibility.public')}</Badge>;
}

function RegionHotspots({ region }) {
  const [ranking, setRanking] = useState('subscribed_hot_cells');
  const { t, number } = useLocale();
  return <section aria-label={t('room.hotspots')}>
    <div className="card-heading"><h2>{t('room.hotspots')}</h2>
      <select aria-label={t('room.hotspotOrder')} value={ranking} onChange={(event) => setRanking(event.target.value)}>
        <option value="subscribed_hot_cells">{t('room.bySubscribers')}</option>
        <option value="hot_cells">{t('room.byPlayers')}</option>
      </select>
    </div>
    <div className="details">
      <dl className="key-values"><div><dt>{t('room.sampleTick')}</dt><dd>{number(region.tick)}</dd></div>
        <div><dt>{t('room.activeCells')}</dt><dd>{number(region.active_chunks)}</dd></div>
        <div><dt>{t('room.transferSeats')}</dt><dd>{number(region.transferring_seats)} / {number(region.connected_seats)}</dd></div>
        <div><dt>{t('room.patchQueued', { ticks: number(region.window_ticks) })}</dt><dd>{number(Number((region.patch_bytes / 1024).toFixed(1)))} KiB</dd></div>
        <div><dt>{t('room.backpressure')}</dt><dd>{number(region.backpressured_seat_ticks)}</dd></div></dl>
    </div>
    <Table headers={['cell', 'players', 'subscriptions', 'records', 'events'].map((key) => t('room.' + key))} empty={t('room.noHotspots')}
      rows={(region[ranking] ?? []).map((cell) => <tr key={[cell.space, cell.x, cell.z].join('/')}>
        <td className="mono">{cell.space} / ({cell.x}, {cell.z})</td><td>{number(cell.players)}</td>
        <td>{number(cell.subscribers)}</td><td>{number(cell.records)}</td><td>{number(cell.events)}</td></tr>)} />
  </section>;
}

function RoomDetails({ id, api, can, action, refreshKey, open, close, focusRef }) {
  const { t, number } = useLocale();
  const roomPath = path + '/' + encodeURIComponent(id);
  const page = usePage(api, roomPath, refreshKey);
  const room = page.data;
  const canKick = can('rooms.kick');
  return <Card title={room?.name ?? t('room.details')} focusRef={focusRef} accessibleName={t('room.details')} action={<div className="button-row">
    <button className="secondary" disabled={page.loading} onClick={page.refresh}>{t('room.refreshDetails')}</button>
    <button className="icon-button" onClick={close} aria-label={t('room.closeDetails')}><X size={18} /></button>
  </div>}>
    <PageStatus page={page} />
    {room && <>
      <div className="details"><span className="mono identifier">{room.id}</span><span>{room.node.id}</span><RoomStatus room={room} />
        {room.parent_room_id && <p>{t('room.parent')} <a className="mono identifier" href={consoleHref('rooms', room.parent_room_id)}
          onClick={(event) => followConsoleLink(event, () => open(room.parent_room_id))}>{room.parent_room_id}</a></p>}
        <dl className="key-values"><div><dt>{t('room.authoritativeTick')}</dt><dd>{number(room.metrics.tick)}</dd></div>
          <div><dt>{t('room.peakTime')}</dt><dd>{number(Number(room.metrics.peak_step_ms.toFixed(2)))} ms</dd></div>
          <div><dt>{t('room.inputQueue')}</dt><dd>{number(room.metrics.input_queue)}</dd></div>
          <div><dt>{t('room.slowSteps')}</dt><dd>{number(room.metrics.slow_steps)}</dd></div></dl>
        {can('rooms.close') && <div className="button-row"><button className="danger" onClick={() => action({
            title: { key: 'room.closeRoom' }, target: room.name, path: roomPath, method: 'DELETE', destructive: true,
          }, true)}>{t('room.closeRoom')}</button></div>}
      </div>
    </>}
    {(can('rooms.admission') || can('rooms.listing')) &&
      <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
        <RoomPolicyControls roomPath={roomPath} room={room} can={can} action={action} api={api} refreshRoom={page.refresh} />
      </Suspense>}
    {room && <>
      <Table headers={['room.character', 'overview.seats', ...(canKick ? ['staff.actions'] : [])].map((key) => t(key))} empty={t('room.noSeats')}
        rows={room.members.map((member) => <tr key={member.character_id}>
          <td><span className="mono identifier">{member.character_id}</span><small>
            {member.actor_id ? t('room.actor', { id: member.actor_id }) : t('room.notEntered')}</small></td>
          <td>{seatStates.includes(member.state) ? t('room.seat.' + member.state) : member.state}</td>
          {canKick && <td><button className="danger" onClick={() => action({
            title: { key: 'room.removeSeat' }, target: member.character_id, path: roomPath + '/kick',
            method: 'POST', body: { character_id: member.character_id },
          })}>{t('room.kick')}</button></td>}
        </tr>)} />
      {room.metrics.region && <RegionHotspots region={room.metrics.region} />}
      <RoomInspection roomId={room.id} canReadState={can('rooms.inspect')} api={api} />
    </>}
  </Card>;
}

function RoomAdmission({ host, policies, mode, hostId, openPolicies }) {
  const { t, number } = useLocale();
  const node = host.data?.node;
  const matchmaker = node?.role === 'matchmaker';
  const items = policies.data?.filter((entry) => !mode || entry.mode === mode);
  const summarized = mode ? items : items?.filter((entry) => entry.paused);
  return <Card title={t('room.admissionContext')} action={openPolicies &&
    <a className="secondary" href={consoleHref('configs')} onClick={(event) => followConsoleLink(event, openPolicies)}>
      {t('room.configureAdmission')}</a>}>
    <div className="details room-admission">
      <div>
        <h3>{t(hostId ? 'room.hostAdmission' : 'room.entryAdmission')}</h3>
        <PageStatus page={host} />
        {node && <>
          <div className="button-row"><strong>{node.id}</strong>
            <Badge tone={host.data.draining ? 'amber' : 'neutral'}>{t(host.data.draining ? 'app.nodeDraining' : 'room.notDraining')}</Badge></div>
          {host.data.draining && <p>{t(matchmaker ? 'room.matchmakerDraining' : 'room.hostDraining')}</p>}
        </>}
      </div>
      {openPolicies && <div>
        <h3>{t('runtime.admission.title')}</h3>
        <PageStatus page={policies} />
        {items?.length ? <div className="button-row">
          {!mode && <Badge tone={items.length === summarized.length ? 'neutral' : 'green'}>
            {t('room.openModes', { count: number(items.length - summarized.length) })}</Badge>}
          {summarized.map((entry) => <Badge key={entry.mode} tone={entry.paused ? 'amber' : 'green'}>
            {modeLabel(t, entry.mode)} · {t(entry.paused ? 'runtime.paused' : 'runtime.open')}</Badge>)}
        </div> : items && <p>{t('room.unknownAdmission')}</p>}
      </div>}
    </div>
  </Card>;
}

export function OperatorRoomDirectory({ nodes, can, action, api, refreshKey, activeId, open, openPolicies }) {
  const { t, number } = useLocale();
  const [filter, setFilter] = useState({});
  const [error, setError] = useState('');
  const [detailRefresh, setDetailRefresh] = useState(0);
  const pager = usePager();
  const detailFocus = useDetailFocus(activeId);
  const page = usePage(api, queryPath(path, { ...filter, after: pager.cursor }), refreshKey);
  const hosts = nodes.filter(({ role }) => role !== 'matchmaker');
  const hostId = filter.node || (hosts.length === 1 ? hosts[0].id : '');
  const host = usePage(api, '/v1/admin/dashboard/summary' + (hostId ? '?node=' + encodeURIComponent(hostId) : ''), refreshKey);
  const policies = usePage(api, openPolicies ? modeAdmissionPath : null, refreshKey);
  const pausedMode = filter.mode && policies.data?.some((entry) => entry.mode === filter.mode && entry.paused);
  const pausedHost = hostId && host.data?.draining && host.data.node.role !== 'matchmaker';
  const empty = pausedMode ? t('room.emptyModePaused', { mode: modeLabel(t, filter.mode) }) : pausedHost
    ? t('room.emptyHostDraining', { host: hostId }) : t(Object.values(filter).some(Boolean) ? 'room.empty' : 'room.noRunningRooms');
  const advancedCount = Object.entries(filter).filter(([key, value]) => key !== 'name' && key !== 'node' && value).length;

  function setSearch(next) {
    setFilter(next);
    setError('');
    pager.reset();
    page.refresh();
  }

  function apply(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const filters = {};
    for (const field of ['id', 'node', 'mode', 'name', 'visibility', 'min_connected', 'max_connected']) {
      filters[field] = String(fields.get(field)).trim();
    }
    if (filters.min_connected !== '' && filters.max_connected !== '' && Number(filters.min_connected) > Number(filters.max_connected)) {
      setError('room.invalidSeatRange');
      return;
    }
    const labels = String(fields.get('labels')).trim();
    if (labels) {
      const terms = labels.split(',');
      if (terms.length > 8) {
        setError('room.tooManyLabels');
        return;
      }
      for (const term of terms) {
        const match = roomLabel.exec(term.trim());
        if (!match || Object.hasOwn(filters, 'label.' + match[1])) {
          setError('room.invalidLabels');
          return;
        }
        filters['label.' + match[1]] = match[2];
      }
    }
    setSearch(filters);
  }

  function closeDetails() {
    open('');
    detailFocus.restore();
  }

  function roomAction(operation, closesRoom = false) {
    action({ ...operation, onSuccess: (receipt) => {
      page.refresh();
      if (closesRoom) closeDetails();
      else setDetailRefresh((previous) => previous + 1);
      return operation.onSuccess?.(receipt);
    } });
  }

  return <>
    <RoomAdmission host={host} policies={policies} mode={filter.mode} hostId={hostId} openPolicies={openPolicies} />
    <div className={activeId ? 'split room-workspace' : undefined}>
      <Card title={t('room.directory')} focusRef={detailFocus.directory} accessibleName={t('room.directory')}>
      <form className="room-filter-form" aria-label={t('room.filters')} onSubmit={apply} onReset={() => setSearch({})}>
        <div className="filter-row">
          <label>{t('room.name')}<input name="name" maxLength={64} /></label>
          <label>{t('room.hostId')}<input name="node" maxLength={64} list="room-host-ids" pattern={keyPattern} /></label>
          <datalist id="room-host-ids">{hosts.map(({ id }) => <option key={id} value={id} />)}</datalist>
          <button className="secondary">{t('room.applyFilters')}</button>
          <button className="secondary" type="reset">{t('tournament.clearFilters')}</button>
        </div>
        <AdvancedFilters activeCount={advancedCount}><div className="room-filter-fields">
          <label>{t('room.id')}<input name="id" maxLength={64} pattern={keyPattern} /></label>
          <label>{t('tournament.mode')}<input name="mode" maxLength={64} list="room-mode-keys" pattern={keyPattern} /></label>
          <datalist id="room-mode-keys">{policies.data?.map(({ mode }) => <option key={mode} value={mode} label={modeLabel(t, mode)} />)}</datalist>
          <label>{t('room.visibility')}<select name="visibility">
            <option value="">{t('room.visibility.all')}</option><option value="public">{t('room.visibility.rootPublic')}</option>
            <option value="unlisted">{t('room.visibility.rootUnlisted')}</option><option value="child">{t('room.visibility.child')}</option>
          </select></label>
          <label>{t('room.minConnected')}<input type="number" name="min_connected" min="0" max="64" step="1" /></label>
          <label>{t('room.maxConnected')}<input type="number" name="max_connected" min="0" max="64" step="1" /></label>
          <label>{t('room.labels')}<input name="labels" maxLength={600} placeholder="language=zh,purpose=practice" /></label>
        </div></AdvancedFilters>
        {error && <p className="notice error" role="alert">{t(error)}</p>}
      </form>
        <PageStatus page={page} />
        {page.data && <Table headers={['nav.rooms', 'room.host', 'room.visibility', 'overview.status', 'overview.seats', 'room.details'].map((key) => t(key))}
          empty={empty} rows={page.data.rooms.map((room) => <tr key={room.id} className={room.id === activeId ? 'selected' : undefined}>
            <td><b>{room.name}</b><small>{modeLabel(t, room.mode)}</small><small className="mono identifier">{room.id}</small>
              <small>{Object.entries(room.labels ?? {}).map(([key, value]) => key + '=' + value).join(' · ')}</small></td>
            <td className="mono identifier">{room.node.id}</td><td><RoomVisibility room={room} /></td>
            <td><RoomStatus room={room} /></td><td><SeatMeter room={room} />
              <small>{t('room.seatSummary', { online: number(room.connected), reserved: number(room.reserved), reconnecting: number(room.reconnecting) })}</small></td>
            <td><a className="secondary" href={consoleHref('rooms', room.id)} aria-label={t('room.openLink', { id: room.id })}
              aria-current={room.id === activeId ? 'location' : undefined}
              onClick={(event) => followConsoleLink(event, () => {
                detailFocus.remember(event.currentTarget, room.id);
                open(room.id);
              })}>{t('room.openDetails')}</a></td>
          </tr>)} />}
        {(pager.previous || page.data?.next) && <div className="details storage-pagination"><Pagination pager={pager} next={page.data?.next} /></div>}
      </Card>
      {activeId && <RoomDetails key={activeId} id={activeId} api={api} can={can} action={roomAction} focusRef={detailFocus.panel}
        refreshKey={String(refreshKey) + '/' + detailRefresh} open={open} close={closeDetails} />}
    </div>
  </>;
}
