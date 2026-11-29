import React, { lazy, Suspense, useEffect, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import {
  Activity, BellRing, CircleAlert, LogOut, RefreshCw, Server, ShieldCheck, Users, X,
} from 'lucide-react';
import { useOperatorSession } from './api.js';
import { AccessTemplates, templatesPath } from './AccessTemplates.jsx';
import { LanguageSelect, LocaleProvider, useLocale } from './i18n/LocaleProvider.jsx';
import { formatMessage, operatorTimeInput, utcInstant } from './i18n/catalog.js';
import { Brand, Login } from './OperatorLogin.jsx';
import { Tournaments } from './OperatorTournaments.jsx';
import { invitationPath, staffPath, StaffPanel } from './OperatorStaff.jsx';
import { allowedTab, OperatorNavigation } from './OperatorNavigation.jsx';
import { useConsoleLocation } from './consoleLocation.js';
import { HostConfig, HostResources, MatchQueues } from './OperatorHosts.jsx';
import { Badge, Card, roleLevel, Table } from './OperatorUI.jsx';
import { OperatorRoomDirectory, RoomStatus, SeatMeter } from './OperatorRoomDirectory.jsx';
import { RuntimeSettings } from './RuntimeSettings.jsx';
import './style.css';

const OperatorRankings = lazy(() => import('./OperatorRankings.jsx').then((module) => ({ default: module.OperatorRankings })));
const OperatorConfigReleases = lazy(() => import('./ConfigReleaseEditor.jsx').then((module) => ({ default: module.OperatorConfigReleases })));
const OperatorSegments = lazy(() => import('./OperatorSegments.jsx').then((module) => ({ default: module.OperatorSegments })));
const OperatorGuilds = lazy(() => import('./OperatorGuilds.jsx').then((module) => ({ default: module.OperatorGuilds })));
const ChatReview = lazy(() => import('./ChatReview.jsx').then((module) => ({ default: module.ChatReview })));
const OperatorAudit = lazy(() => import('./OperatorAudit.jsx').then((module) => ({ default: module.OperatorAudit })));
const RewardDeliveries = lazy(() => import('./RewardDeliveries.jsx').then((module) => ({ default: module.RewardDeliveries })));
const AccountDirectory = lazy(() => import('./OperatorAccounts.jsx').then((module) => ({ default: module.AccountDirectory })));
const StoragePanel = lazy(() => import('./StoragePanel.jsx').then((module) => ({ default: module.StoragePanel })));
const OperatorAnalytics = lazy(() => import('./OperatorAnalytics.jsx').then((module) => ({ default: module.OperatorAnalytics })));
const OperatorOperations = lazy(() => import('./OperatorOperations.jsx').then((module) => ({ default: module.OperatorOperations })));
const OperatorPurchases = lazy(() => import('./OperatorPurchases.jsx').then((module) => ({ default: module.OperatorPurchases })));
const AnnouncementsPanel = lazy(() => import('./OperatorNotices.jsx').then((module) => ({ default: module.AnnouncementsPanel })));
const NotificationsPanel = lazy(() => import('./OperatorNotices.jsx').then((module) => ({ default: module.NotificationsPanel })));

const encoded = encodeURIComponent;

function Overview({ data, openRooms }) {
  const { t, number, time } = useLocale();
  const rooms = data?.rooms ?? [];
  const hasRooms = data?.node.role !== 'matchmaker';
  const stats = [
    ['overview.online', data?.online, t('overview.accountCount', { count: number(data?.accounts) }), Users, 'blue'],
    ...(hasRooms ? [['overview.rooms', data?.active_rooms, data?.node.id || '—', Server, 'teal']] : []),
    ['overview.waiting', data?.queued_groups, t('overview.groups'), Activity, 'violet'],
    ...(hasRooms ? [['overview.pending', data?.pending_rewards, t('overview.rewards'), BellRing, 'amber']] : []),
  ];
  return <>
    <div className={hasRooms ? 'stat-grid' : 'stat-grid matching-stats'}>{stats.map(([label, value, detail, Icon, tone]) => <article className="stat card" key={label}>
      <div className={'stat-icon ' + tone}><Icon size={21} /></div><div><p>{t(label)}</p><strong>{number(value)}</strong><small>{detail}</small></div>
    </article>)}</div>
    {hasRooms && <Card title={t('overview.roomStatus')} action={<button className="secondary" onClick={openRooms}>{t('overview.viewRooms')}</button>}>
      <Table headers={['nav.rooms', 'overview.status', 'overview.seats', 'overview.tickTime', 'overview.droppedInputs'].map((key) => t(key))}
        empty={t('overview.noRooms')}
        rows={rooms.map((room) => <tr key={room.id}><td><b>{room.name}</b><small>{room.mode}</small></td>
          <td><RoomStatus room={room} /></td><td><SeatMeter room={room} /></td>
          <td className="mono">{number(Number(room.metrics.mean_step_ms.toFixed(2)))} ms</td><td>{number(room.metrics.dropped_inputs)}</td></tr>)} />
    </Card>}
    {data && <div className="node-line"><Activity size={17} /><b>{data.node.id}</b><Badge>{t('app.node.' + data.node.role)}</Badge>
      {data.node.udp && <span className="mono">{data.node.udp}</span>}<span>{t('overview.goroutines', { count: number(data.goroutines) })}</span>
      <time dateTime={data.sampled_at}>{t('overview.sampled', { time: time(data.sampled_at) })}</time>
    </div>}
  </>;
}

function Seasons({ seasons, modes, mode, setMode, writable, action }) {
  const { t, time } = useLocale();
  return <><Card title={t('season.directory')} action={<select value={mode} onChange={(event) => setMode(event.target.value)}
    aria-label={t('tournament.mode')}>
    {modes.map((item) => <option key={item.key} value={item.key}>{item.name || item.key}</option>)}</select>}>
    <Table headers={['name', 'starts', 'ends', 'status'].map((key) => t('tournament.' + key))} rows={seasons.map((season) => {
      const previous = Date.parse(season.ends_at) <= Date.now();
      const future = Date.parse(season.starts_at) > Date.now();
      return <tr key={season.id}><td><b>{season.name}</b></td><td>{time(season.starts_at)}</td><td>{time(season.ends_at)}</td>
        <td><Badge tone={previous ? 'neutral' : future ? 'amber' : 'green'}>
          {t(previous ? 'season.ended' : future ? 'tournament.phase.scheduled' : 'tournament.phase.running')}</Badge></td></tr>;
    })} />
  </Card>{writable && <Card title={t('season.create')}><form className="season-form" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const name = String(fields.get('name')).trim();
    action({ title: { key: 'season.create' }, target: name, path: '/v1/admin/seasons', method: 'POST', body: {
      mode, name, starts_at: utcInstant(fields.get('starts')), ends_at: utcInstant(fields.get('ends')),
    } });
  }}><label>{t('season.name')}<input name="name" maxLength="32" required /></label>
    <label>{t('tournament.startsUTC')}<input name="starts" {...operatorTimeInput} required /></label>
    <label>{t('tournament.endsUTC')}<input name="ends" {...operatorTimeInput} required /></label>
    <button className="primary">{t('season.create')}</button></form></Card>}</>;
}

function Console({ session, logout, api }) {
  const { t, errorText, time } = useLocale();
  const [location, setTab] = useConsoleLocation();
  const selectedTab = location.view;
  const activeId = (view) => view === location.view ? location.id : '';
  const [permissions, setPermissions] = useState([]);
  const [accessLoaded, setAccessLoaded] = useState(false);
  const [templatePage, setTemplatePage] = useState({ templates: [], rules: [] });
  const [staff, setStaff] = useState({ staff: [] });
  const [invitations, setInvitations] = useState({ invitations: [] });
  const [dashboard, setDashboard] = useState(null);
  const [nodes, setNodes] = useState([]);
  const [node, setNode] = useState('');
  const [seasons, setSeasons] = useState(null);
  const [modes, setModes] = useState(null);
  const [mode, setMode] = useState('arena');
  const [notice, setNotice] = useState(null);
  const [confirmation, setConfirmation] = useState(null);
  const [confirmationError, setConfirmationError] = useState('');
  const confirmationReturnFocus = useRef(null);
  const [assetRefresh, setAssetRefresh] = useState(0);
  const [accountDeletionTracking, setAccountDeletionTracking] = useState(null);
  const [details, setDetails] = useState(null);
  const [operatorCode, setOperatorCode] = useState(null);
  const [busy, setBusy] = useState(false);
  const dashboardRequest = useRef(0);
  const pageRequest = useRef(0);
  const screenHeading = useRef(null);
  const focusHeading = useRef(false);
  const level = roleLevel[session.role] ?? 0;
  const can = (key) => permissions.includes(key);
  const tab = allowedTab(selectedTab, permissions);
  const dashboardPath = node ? `/v1/admin/dashboard/summary?node=${encoded(node)}` : '/v1/admin/dashboard/summary';

  useEffect(() => {
    if (!focusHeading.current) return;
    focusHeading.current = false;
    screenHeading.current?.focus({ preventScroll: true });
  }, [tab]);

  async function refreshRoomNavigation(active, request) {
    const hosts = await api('/v1/admin/nodes');
    if (request !== dashboardRequest.current) return;
    setNodes(hosts);
    if (active !== 'overview') {
      setDashboard(null);
      return;
    }
    if (node && !hosts.some((host) => host.id === node)) {
      selectNode('');
      return;
    }
    const snapshot = await api(dashboardPath);
    if (request === dashboardRequest.current) setDashboard(snapshot);
  }

  function selectNode(host) {
    dashboardRequest.current++;
    setDashboard(null);
    setNode(host);
  }

  async function refresh(overviewOnly = false) {
    const request = ++dashboardRequest.current;
    const view = overviewOnly ? null : ++pageRequest.current;
    const current = () => overviewOnly ? request === dashboardRequest.current : view === pageRequest.current;
    try {
      const profile = await api('/v1/admin/access');
      if (!current()) return;
      const granted = (key) => profile.permissions.includes(key);
      const active = allowedTab(selectedTab, profile.permissions);
      if (request === dashboardRequest.current) {
        setPermissions(profile.permissions);
        setAccessLoaded(true);
        if (granted('rooms.read') && (active === 'overview' || active === 'rooms')) {
          await refreshRoomNavigation(active, request);
        } else {
          setDashboard(null);
          setNodes([]);
        }
      }
      if (overviewOnly || !current()) return;
      if (active === 'seasons' || active === 'tournaments') {
        const data = await api('/v1/admin/modes');
        if (!current()) return;
        setModes(data);
      }
      if (active === 'seasons') {
        const data = await api('/v1/admin/seasons/' + encoded(mode));
        if (current()) setSeasons({ mode, data });
      }
      if (active === 'acl' || active === 'staff' || active === 'accounts' && granted('acl.manage')) {
        const data = await api(templatesPath);
        if (!current()) return;
        setTemplatePage(data);
      }
      if (active === 'staff') {
        const [members, pending] = await Promise.all([api(staffPath), api(invitationPath)]);
        if (!current()) return;
        setStaff(members);
        setInvitations(pending);
      }
    } catch (error) {
      if (current()) setNotice({ error });
    }
  }

  useEffect(() => {
    refresh();
    const interval = setInterval(() => refresh(true), 5500);
    return () => { clearInterval(interval); dashboardRequest.current++; pageRequest.current++; };
  }, [selectedTab, tab, mode, dashboardPath, api]);

  async function confirm() {
    if (!confirmation || busy) return;
    setBusy(true);
    setConfirmationError('');
    try {
      const receipt = await api(confirmation.path, {
        method: confirmation.method, body: confirmation.body, rawBody: confirmation.rawBody, requestKey: confirmation.requestKey,
        timeoutMs: confirmation.timeoutMs, responseType: confirmation.responseType,
      });
      if (confirmation.showResetCode) setOperatorCode({ ...receipt, title: { key: 'app.resetCode' } });
      if (confirmation.showInvitationCode) setOperatorCode({
        code: receipt.code, expires_at: receipt.invitation.expires_at, username: receipt.invitation.username, title: { key: 'app.invitationCode' },
      });
      setNotice({ text: confirmation.onSuccess?.(receipt) ?? { key: 'app.operationDone', values: { operation: confirmation.title } } });
      confirmationReturnFocus.current = confirmation.focusAfterSuccess?.current ?? null;
      if (confirmation.refreshGlobal !== false && confirmation.requestKey) setAssetRefresh((value) => value + 1);
      setConfirmation(null);
      if (confirmation.refreshGlobal !== false) await refresh();
    } catch (error) {
      if (confirmation.onError?.(error)) setConfirmation(null);
      else setConfirmationError(error);
    } finally { setBusy(false); }
  }

  function openConfirmation(value) {
    setConfirmationError('');
    setConfirmation(value);
  }

  async function moreTemplates() {
    const view = pageRequest.current;
    const cursor = templatePage.next;
    if (!cursor) return;
    try {
      const extra = await api(`${templatesPath}?after=${encoded(cursor)}`);
      if (view !== pageRequest.current) return;
      setTemplatePage((current) => current.next === cursor ? { ...extra, templates: [...current.templates, ...extra.templates] } : current);
    } catch (error) { if (view === pageRequest.current) setNotice({ error }); }
  }

  async function moreStaff(kind) {
    const view = pageRequest.current;
    try {
      const pending = kind === 'invitations';
      const page = pending ? invitations : staff;
      const extra = await api(`${pending ? invitationPath : staffPath}?after=${encoded(page.next)}`);
      if (view !== pageRequest.current) return;
      const update = pending ? setInvitations : setStaff;
      update((current) => ({ ...extra, [kind]: [...current[kind], ...extra[kind]] }));
    } catch (error) { setNotice({ error }); }
  }

  return <div className="console">
    <aside className="sidebar"><Brand /><OperatorNavigation tab={tab} can={can} open={(view, moveFocus) => {
      focusHeading.current = moveFocus;
      setTab(view);
    }} />
      <div className="sidebar-foot"><div className="avatar">{Array.from(session.display_name)[0] || 'A'}</div><div><b>{session.display_name}</b><span>{roleLevel[session.role] === undefined ? session.role : t('role.' + session.role)}</span></div>
        <button className="icon-button logout" aria-label={t('app.logout')} onClick={() => logout().catch(() => {})}><LogOut size={18} /></button></div>
    </aside>
    <main className="mainpane"><header className="topbar"><div><h1 ref={screenHeading} tabIndex={-1}>{t(tab ? 'nav.' + tab : 'app.console')}</h1>
      {tab === 'overview' && <Badge tone={dashboard?.draining ? 'amber' : dashboard ? 'green' : 'neutral'}>{t(dashboard?.draining ? 'app.nodeDraining' : dashboard ? 'app.nodeReady' : 'app.nodePending')}</Badge>}</div>
      <div className="button-row"><LanguageSelect />{tab === 'overview' && nodes.length > 1 && <select aria-label={t('app.nodeSelect')} value={node || dashboard?.node.id || ''}
        onChange={(event) => selectNode(event.target.value)}>
        {nodes.map((host) => <option key={host.id} value={host.id}>{host.id} · {t('app.node.' + host.role)}</option>)}
      </select>}<button className="secondary" onClick={() => { refresh(); setAssetRefresh((value) => value + 1); }}><RefreshCw size={16} />{t('app.reload')}</button>
        {tab === 'overview' && can('nodes.drain') && dashboard && !dashboard.draining && <button className="secondary" onClick={() => openConfirmation({ title: { key: 'app.drain' },
          target: { key: 'app.drainTarget', values: { node: dashboard.node.id, effect: { key: 'app.drain.' + dashboard.node.role } } },
          path: `/v1/admin/node/drain?node=${encoded(dashboard.node.id)}`, method: 'POST' })}>{t('app.drain')}</button>}</div></header>
      <div className="content">
        {notice && <div className={`notice ${notice.error ? 'error' : 'success'}`} role={notice.error ? 'alert' : 'status'}>
          {notice.error ? <CircleAlert size={18} /> : <ShieldCheck size={18} />}{notice.error ? errorText(notice.error) : formatMessage(t, notice.text)}<button className="icon-button" onClick={() => setNotice(null)} aria-label={t('app.dismiss')}><X size={16} /></button>
        </div>}
        {tab === 'overview' && <Overview data={dashboard} openRooms={() => setTab('rooms')} />}
        {tab === 'rooms' && <OperatorRoomDirectory nodes={nodes} can={can} action={openConfirmation} api={api} refreshKey={assetRefresh}
          activeId={activeId('rooms')} open={(id) => setTab('rooms', id)} />}
        {tab === 'rewards' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}><RewardDeliveries api={api} can={can}
          action={openConfirmation} refreshKey={assetRefresh} activeId={activeId('rewards')} navigate={setTab} /></Suspense>}
        {tab === 'accounts' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}><AccountDirectory key={String(can('accounts.identity'))} level={level} ownId={session.id}
          can={can} templates={templatePage.templates} action={openConfirmation} api={api} refreshKey={assetRefresh}
          deletionTracking={accountDeletionTracking} setDeletionTracking={setAccountDeletionTracking}
          activeId={activeId('accounts')} open={(id) => setTab('accounts', id)} navigate={setTab} /></Suspense>}
        {tab === 'segments' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <OperatorSegments api={api} canReadMembers={can('accounts.read')} refreshKey={assetRefresh}
            active={activeId('segments')} open={(id) => setTab('segments', id)} />
        </Suspense>}
        {tab === 'chat' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <ChatReview key={String(can('chat.private'))} api={api} canDelete={can('chat.delete')}
            canReadPrivate={can('chat.private')} canPurge={can('chat.purge')} action={openConfirmation} refreshKey={assetRefresh} />
        </Suspense>}
        {tab === 'guilds' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <OperatorGuilds api={api} refreshKey={assetRefresh} action={openConfirmation} canWrite={can('guilds.write')}
            canDelete={can('guilds.delete')} canExport={can('guilds.export')} selected={activeId('guilds')}
            open={(id) => setTab('guilds', id)} />
        </Suspense>}
        {tab === 'announcements' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <AnnouncementsPanel api={api} writable={can('announcements.send')} action={openConfirmation}
            refreshKey={assetRefresh} selected={activeId('announcements')} open={(id) => setTab('announcements', id)} />
        </Suspense>}
        {tab === 'notifications' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <NotificationsPanel api={api} deletable={can('notifications.delete')} sendOnline={can('notifications.send_online')}
            action={openConfirmation} refreshKey={assetRefresh} selected={activeId('notifications')}
            open={(id) => setTab('notifications', id)}
            openAnnouncement={can('announcements.read') ? (id) => setTab('announcements', id) : null} />
        </Suspense>}
        {tab === 'seasons' && <Seasons seasons={seasons?.mode === mode ? seasons.data : []} modes={modes ?? []} mode={mode} setMode={setMode} writable={can('seasons.write')} action={openConfirmation} />}
        {tab === 'configs' && <>
          {can('runtime.read') && <RuntimeSettings api={api} refreshKey={assetRefresh} writable={can('runtime.write')} action={openConfirmation}
            openRooms={can('rooms.read') ? () => setTab('rooms') : null} />}
          {can('configs.read') && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
            <OperatorConfigReleases writable={can('configs.write')} action={openConfirmation} api={api} refreshKey={assetRefresh} />
          </Suspense>}
        </>}
        {tab === 'tournaments' && <Tournaments modes={modes ?? []} writable={can('tournaments.write')} action={openConfirmation} api={api}
          refreshKey={assetRefresh} activeId={activeId('tournaments')}
          open={(id) => setTab('tournaments', id)} />}
        {tab === 'rankings' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <OperatorRankings api={api} writable={can('rankings.write')} deletable={can('rankings.delete')}
            action={openConfirmation} refreshKey={assetRefresh} />
        </Suspense>}
        {tab === 'host-config' && <HostConfig api={api} />}
        {tab === 'storage' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}><StoragePanel api={api} manageGrants={can('storage.grants')}
          importEnabled={(can('storage.import') && can('storage.write')) || can('storage.moderate')}
          action={openConfirmation} refreshKey={assetRefresh} /></Suspense>}
        {tab === 'host-resources' && <HostResources api={api} canPlace={can('nodes.placement')} canProfile={can('hosts.profile')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'match-queues' && <MatchQueues api={api} />}
        {(tab === 'operations' || tab === 'analytics' || tab === 'purchases') &&
          <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
            {tab === 'operations' && <OperatorOperations api={api} action={openConfirmation} refreshKey={assetRefresh}
              selected={activeId('operations')} open={(id) => setTab('operations', id)} />}
            {tab === 'analytics' && <OperatorAnalytics api={api} refreshKey={assetRefresh} showAccounts={can('accounts.read')} />}
            {tab === 'purchases' && <OperatorPurchases api={api} refreshKey={assetRefresh}
              canReconcile={can('purchases.reconcile')} canRefund={can('purchases.refund')} action={openConfirmation} />}
          </Suspense>}
        {tab === 'audit' && <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
          <OperatorAudit api={api} refreshKey={assetRefresh} open={setDetails} /></Suspense>}
        {tab === 'acl' && <AccessTemplates page={templatePage} action={openConfirmation} more={moreTemplates} />}
        {tab === 'staff' && <StaffPanel members={staff} invites={invitations} templates={templatePage.templates}
          action={openConfirmation} ownId={session.id} canManageFactors={can('accounts.mfa')} more={moreStaff} />}
        {accessLoaded && !tab && <p className="details">{t('app.noAccess')}</p>}
      </div>
    </main>
    {(confirmation || details) && <Modal title={confirmation ? formatMessage(t, confirmation.title) : t('app.details')}
      returnFocus={confirmationReturnFocus} close={() => { if (!busy) { setConfirmation(null); setDetails(null); } }}>
      {confirmation ? <><p>{formatMessage(t, confirmation.target)}</p>{confirmation.requestKey && <p>{t('app.reference', { id: confirmation.requestKey })}</p>}
        {confirmationError && <p className="notice error" role="alert">{errorText(confirmationError)}</p>}
        <div className="modal-actions"><button className="secondary" disabled={busy} onClick={() => openConfirmation(null)}>{t('common.cancel')}</button>
        <button className={confirmation.destructive ? 'danger' : 'primary'} disabled={busy} onClick={confirm}>
          {busy ? t('common.submitting') : t('common.confirm')}</button></div></> : <pre>{JSON.stringify(details?.details ?? {}, null, 2)}</pre>}
    </Modal>}
    {operatorCode && <Modal title={formatMessage(t, operatorCode.title)} close={() => setOperatorCode(null)}>
      <p>{t(operatorCode.username ? 'app.shareInvitation' : 'app.shareReset')} {t('app.codeExpiry', { time: time(operatorCode.expires_at) })}</p>
      {operatorCode.username && <label>{t('app.invitedUsername')}<input readOnly value={operatorCode.username} onFocus={(event) => event.target.select()} /></label>}
      <label>{t('app.oneTimeCode')}<input readOnly value={operatorCode.code} onFocus={(event) => event.target.select()} /></label>
    </Modal>}
  </div>;
}

function Modal({ title, close, children, returnFocus }) {
  const { t } = useLocale();
  const dialog = useRef(null);
  useEffect(() => {
    const element = dialog.current;
    element.showModal();
    return () => {
      element.close();
      if (returnFocus?.current) {
        returnFocus.current.focus();
        returnFocus.current = null;
      }
    };
  }, [returnFocus]);
  return <dialog ref={dialog} className="modal" aria-label={title} onCancel={(event) => { event.preventDefault(); close(); }}>
    <div className="card-heading">
      <h2>{title}</h2>
      <div className="button-row"><LanguageSelect />
        <button className="icon-button" onClick={close} aria-label={t('app.closeDialog')}><X size={20} /></button>
      </div>
    </div>
    <div className="modal-content">{children}</div></dialog>;
}

function App() {
  const operator = useOperatorSession();
  return operator.session ? <Console {...operator} /> : <Login {...operator} />;
}

createRoot(document.getElementById('root')).render(<LocaleProvider><App /></LocaleProvider>);
