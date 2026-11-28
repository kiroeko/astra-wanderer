import React, { useEffect, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import {
  Activity, BellRing, CalendarDays, CircleAlert, ClipboardList, Database, Inbox, LayoutDashboard, LogOut,
  Flag, ListFilter, Megaphone, MessageSquare, ReceiptText, RefreshCw, Server, ShieldCheck, SlidersHorizontal, Swords, Trophy, Users, X,
} from 'lucide-react';
import { useOperatorSession } from './api.js';
import { LanguageSelect, LocaleProvider, useLocale } from './i18n/LocaleProvider.jsx';
import { formatMessage, operatorTimeInput, utcInstant } from './i18n/catalog.js';
import { Brand, Login } from './OperatorLogin.jsx';
import { Tournaments } from './OperatorTournaments.jsx';
import { ChatReview } from './ChatReview.jsx';
import { ConfigReleaseEditor } from './ConfigReleaseEditor.jsx';
import { HostCPUProfile } from './HostCPUProfile.jsx';
import { AccountDirectory } from './OperatorAccounts.jsx';
import { OperatorAnalytics } from './OperatorAnalytics.jsx';
import { OperatorAudit } from './OperatorAudit.jsx';
import { Badge, Card, formatTime, roleLevel, roleName, Table } from './OperatorUI.jsx';
import { AnnouncementsPanel, NotificationsPanel } from './OperatorNotices.jsx';
import { OperatorGuilds } from './OperatorGuilds.jsx';
import { OperatorOperations } from './OperatorOperations.jsx';
import { OperatorPurchases } from './OperatorPurchases.jsx';
import { OperatorRankings } from './OperatorRankings.jsx';
import { OperatorSegments } from './OperatorSegments.jsx';
import { OperatorRoomDirectory, RoomStatus, SeatMeter } from './OperatorRoomDirectory.jsx';
import { StoragePanel } from './StoragePanel.jsx';
import './style.css';

const navigation = [
  ['overview', 'nav.overview', LayoutDashboard, ['rooms.read']], ['rooms', 'nav.rooms', Server, ['rooms.read']],
  ['accounts', 'nav.accounts', Users, ['accounts.read']], ['segments', 'nav.segments', ListFilter, ['segments.read']],
  ['chat', 'nav.chat', MessageSquare, ['chat.read']],
  ['guilds', 'nav.guilds', Flag, ['guilds.read']],
  ['announcements', 'nav.announcements', Megaphone, ['announcements.read']],
  ['notifications', 'nav.notifications', Inbox, ['notifications.read']],
  ['purchases', 'nav.purchases', ReceiptText, ['purchases.read']],
  ['storage', 'nav.storage', Database, ['storage.read', 'storage.moderate']],
  ['seasons', 'nav.seasons', CalendarDays, ['seasons.read']], ['tournaments', 'nav.tournaments', Swords, ['tournaments.read']],
  ['rankings', 'nav.rankings', Trophy, ['rankings.read']],
  ['configs', 'nav.configs', SlidersHorizontal, ['configs.read', 'runtime.read']],
  ['host-config', 'nav.host-config', Server, ['hosts.config']],
  ['host-resources', 'nav.host-resources', Activity, ['metrics.read']],
  ['match-queues', 'nav.match-queues', Activity, ['metrics.read']],
  ['operations', 'nav.operations', ClipboardList, ['operations.read']],
  ['analytics', 'nav.analytics', Activity, ['analytics.read']],
  ['audit', 'nav.audit', ClipboardList, ['audit.read']], ['acl', 'nav.acl', ShieldCheck, ['acl.manage']],
  ['staff', 'nav.staff', Users, ['staff.manage']],
];
const nodeRoleName = { combined: '综合节点', matchmaker: '匹配节点', room: '房间节点' };
const nodeOptionLabel = (node) => `${node.id} · ${nodeRoleName[node.role]}`;
const encoded = encodeURIComponent;

function Overview({ data, openRooms }) {
  const { t, number } = useLocale();
  const rooms = data?.rooms ?? [];
  const hasRooms = data?.node.role !== 'matchmaker';
  const stats = [
    ['overview.online', data?.online, t('overview.accountCount', { count: number(data?.accounts) }), Users, 'blue'],
    ...(hasRooms ? [['overview.rooms', data ? rooms.filter((room) => !room.failure).length : null, data?.node.id || '—', Server, 'teal']] : []),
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
        rows={rooms.slice(0, 8).map((room) => <tr key={room.id}><td><b>{room.name}</b><small>{room.mode}</small></td>
          <td><RoomStatus room={room} /></td><td><SeatMeter room={room} /></td>
          <td className="mono">{number(Number(room.metrics.mean_step_ms.toFixed(2)))} ms</td><td>{number(room.metrics.dropped_inputs)}</td></tr>)} />
    </Card>}
    {data && <div className="node-line"><Activity size={17} /><b>{data.node.id}</b><Badge>{t('app.node.' + data.node.role)}</Badge>
      {data.node.udp && <span className="mono">{data.node.udp}</span>}<span>{t('overview.goroutines', { count: number(data.goroutines) })}</span>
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

function RuntimeSettings({ settings, action, writable, openRooms }) {
  return <Card title="服务器运行设置" action={openRooms && <button className="secondary" onClick={openRooms}>管理房间准入</button>}>
    <Table headers={['设置', '作用域', '默认值', '当前值']} rows={Object.values(settings).map((item) =>
      <tr key={item.key}><td><b>{item.label}</b><small>{item.effect}</small></td><td>{item.scope}</td>
        <td>{item.default} {item.unit}<small>{item.minimum}–{item.maximum} {item.unit}</small></td>
        <td>{writable ? <form className="button-row" key={item.revision || 'default'} onSubmit={(event) => {
          event.preventDefault();
          const value = Number(new FormData(event.currentTarget).get('value'));
          action({ title: '更新运行设置', target: `${item.label} · ${value} ${item.unit}`,
            path: `/v1/admin/runtime-settings/${encoded(item.key)}`, method: 'PUT',
            requestKey: crypto.randomUUID(), body: { value } });
        }}><input type="number" aria-label={item.label} name="value" defaultValue={item.value}
          min={item.minimum} max={item.maximum} step="1" required /><button className="secondary">应用</button></form> : `${item.value} ${item.unit}`}</td></tr>
    )} />
  </Card>;
}

function ConfigReleases({ releases, definitions, writable, action, api, refreshKey }) {
  return <><Card title="业务配置版本"><Table headers={['配置键', '版本', '生效时间', '发布范围', '覆盖比例', '内容']} rows={releases.map((release) =>
    <tr key={release.id}><td>{release.key}</td><td className="mono">{release.id}</td><td>{formatTime(release.effective_at)}</td>
      <td>{release.reset ? '全部范围' : release.segment_id ? <span className="mono identifier">{release.segment_id}</span> : '全服'}</td>
      <td>{release.rollout_percent}%</td><td className="message-body">{release.reset ? '恢复默认' : JSON.stringify(release.value)}</td></tr>)} /></Card>
    <Card title={writable ? '发布业务配置' : '已注册业务配置'}>
      <ConfigReleaseEditor definitions={definitions} writable={writable} action={action} api={api} refreshKey={refreshKey} />
    </Card></>;
}

function useNodeView(api, path, interval = 0) {
  const [nodes, setNodes] = useState([]);
  const [selected, setSelected] = useState('');
  const [result, setResult] = useState(null);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    let active = true;
    let timer;
    setError('');
    const query = selected ? `?node=${encoded(selected)}` : '';
    async function load() {
      try {
        const [hosts, snapshot] = await Promise.all([api(`${path}/nodes`), api(`${path}${query}`)]);
        if (!active) return;
        setNodes(hosts);
        setResult({ selected, snapshot });
        setError('');
      } catch (failure) { if (active) setError(failure.message); }
      finally { if (active && interval) timer = setTimeout(load, interval); }
    }
    load();
    return () => { active = false; clearTimeout(timer); };
  }, [api, path, interval, selected, refresh]);

  const report = result?.selected === selected ? result.snapshot : null;
  return { nodes, report, error, selected, setSelected, reload: () => setRefresh((value) => value + 1) };
}

function NodeViewControls({ view, refreshLabel }) {
  return <div className="button-row">
    <select aria-label="检查节点" value={view.selected} onChange={(event) => view.setSelected(event.target.value)}>
      <option value="">当前入口</option>{view.nodes.map((node) => <option key={node.id} value={node.id}>{nodeOptionLabel(node)}</option>)}
    </select><button className="secondary" onClick={view.reload}>{refreshLabel}</button>
  </div>;
}

function NodeIdentity({ node }) {
  return <div className="button-row"><strong>{node.id}</strong><Badge>{nodeRoleName[node.role]}</Badge></div>;
}

function HostResources({ api, canPlace, canProfile, action, refreshKey }) {
  const view = useNodeView(api, '/v1/admin/host/resources', 2500);
  const { report, error } = view;
  const profileNode = view.selected || report?.node.id;
  const mib = (bytes) => bytes == null ? '—' : `${(bytes / 1048576).toFixed(1)} MiB`;
  return <><Card title="宿主资源" action={<NodeViewControls view={view} refreshLabel="刷新采样" />}>
    {error ? <p className="details notice error" role="alert">{error}</p> : report ? <div className="details">
      <NodeIdentity node={report.node} /><small>采样时间 {formatTime(report.sampled_at)}</small>
      <h3>Astra 进程</h3><dl className="key-values">
        <div><dt>PID</dt><dd>{report.process.pid}</dd></div>
        {report.node.role !== 'matchmaker' && <div><dt>UDP 连接</dt><dd>{report.transport_connections}</dd></div>}
        <div><dt>进程 CPU</dt><dd>{percent(report.process.cpu_percent)}</dd></div>
        <div><dt>驻留内存</dt><dd>{mib(report.process.working_set_bytes)}</dd></div>
      </dl>
      <h3>操作系统</h3><dl className="key-values">
        <div><dt>宿主 CPU</dt><dd>{percent(report.system.cpu_percent)}</dd></div>
        <div><dt>进程可用逻辑核心</dt><dd>{report.logical_cpus}</dd></div>
        <div><dt>物理内存总量</dt><dd>{mib(report.system.memory?.total_bytes)}</dd></div>
        <div><dt>可用物理内存</dt><dd>{mib(report.system.memory?.available_bytes)}</dd></div>
      </dl>
    </div> : <p className="details" role="status">正在采样宿主资源…</p>}
  </Card>
  {canProfile && profileNode && <HostCPUProfile key={`${view.selected}/${profileNode}`} node={profileNode} api={api} action={action} />}
  <HostPlacement api={api} writable={canPlace} action={action} refreshKey={refreshKey} /></>;
}

const queueDuration = (seconds) => seconds == null ? '—' : seconds < 1 ? `${Math.round(seconds * 1000)} ms` : `${seconds.toFixed(1)} 秒`;

function QueueLatency({ latency }) {
  return <><span className="mono">{[latency.p50_seconds, latency.p95_seconds, latency.p99_seconds].map(queueDuration).join(' / ')}</span>
    <small>{latency.samples} 个样本</small></>;
}

function MatchQueues({ api }) {
  const view = useNodeView(api, '/v1/admin/matchmaking/queues', 5000);
  const { report, error } = view;
  return <Card title="匹配队列" action={<NodeViewControls view={view} refreshLabel="刷新队列" />}>
    {error ? <p className="details notice error" role="alert">{error}</p> : report ? <>
      <div className="details"><NodeIdentity node={report.node} />
        <p>队列组数覆盖集群。等待与取消耗时取当前节点近 {report.window_seconds / 60} 分钟的统计区间上界。</p></div>
      <Table headers={['玩法', '正在排队', '确认或分配中', '最早票据已等待', '匹配等待 P50 / P95 / P99', '取消 P50 / P95 / P99']}
        empty="当前节点没有注册匹配玩法" rows={report.queues.map((queue) => <tr key={queue.mode}>
          <td>{queue.mode}</td><td>{queue.queued_groups}</td><td>{queue.in_flight_groups}</td>
          <td>{queueDuration(queue.oldest_queue_seconds)}</td>
          <td><QueueLatency latency={queue.match_wait} /></td><td><QueueLatency latency={queue.cancel_latency} /></td>
        </tr>)} />
    </> : <p className="details" role="status">正在读取匹配队列…</p>}
  </Card>;
}

const placementPath = '/v1/admin/host/placement';
const placementLeaseTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' });
const percent = (value) => value == null ? '—' : `${value.toFixed(1)}%`;

function PlacementStatus({ host }) {
  const reasons = [
    host.draining && ['red', '正在排空'],
    host.paused && ['amber', '已暂停'],
    host.overloaded && ['amber', '资源超限'],
    host.rooms >= host.room_limit && ['amber', '房间已满'],
    host.connections >= host.connection_limit && ['amber', '连接已满'],
    !host.modes?.length && ['amber', '无可承载玩法'],
  ].filter(Boolean);
  return <div className="placement-status">{reasons.length
    ? reasons.map(([tone, label]) => <Badge key={label} tone={tone}>{label}</Badge>)
    : <Badge tone="green">可接新房</Badge>}</div>;
}

function HostPlacement({ api, writable, action, refreshKey }) {
  const [snapshot, setSnapshot] = useState(null);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [revision, setRevision] = useState(0);
  const reload = () => setRevision((value) => value + 1);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError('');
    api(placementPath).then((report) => {
      if (active) setSnapshot(report);
    }).catch((failure) => {
      if (active) setError(failure.message);
    }).finally(() => {
      if (active) setLoading(false);
    });
    return () => { active = false; };
  }, [api, revision, refreshKey]);

  function toggle(host) {
    const paused = !host.paused;
    const id = host.node.id;
    action({ title: paused ? '暂停选址' : '恢复选址',
      target: paused ? `${id} 将暂停接收新建房间，已有房间照常运行。重启后自动解除暂停。`
        : `${id} 将重新参与新房选址，仍需满足负载和容量限制。`,
      path: `${placementPath}/${encoded(id)}`, method: 'PUT', body: { paused },
      onSuccess: () => {
        reload();
        return paused ? `已暂停 ${id} 的新房选址。` : `${id} 已恢复参与新房选址。`;
      },
    });
  }

  const headers = ['节点', '选址状态', '房间数 / 上限', '连接数 / 上限', 'CPU / 内存', '租约截止'];
  if (writable) headers.push('操作');
  return <Card title="新建房间选址" action={<button className="secondary" disabled={loading} onClick={reload}>刷新选址</button>}>
    <div aria-busy={loading}>
      {error ? <div className="details"><p className="notice error" role="alert">{error}</p></div>
        : !snapshot ? <p className="details" role="status">正在读取集群选址…</p>
        : !snapshot.cluster ? <p className="details">当前为单机宿主，房间在本机创建。</p>
        : <Table headers={headers} empty="当前没有持有租约的宿主" rows={snapshot.hosts.map((host) =>
          <tr key={host.node.id}>
            <td className="placement-host"><strong>{host.node.id}</strong><small>{nodeRoleName[host.node.role]} · {host.region || '未设置地区'}</small>
              {host.modes?.length > 0 && <small>{host.modes.join('、')}</small>}</td>
            <td><PlacementStatus host={host} /></td>
            <td className="mono">{host.rooms} / {host.room_limit}</td>
            <td className="mono">{host.connections} / {host.connection_limit}</td>
            <td className="mono"><span title="宿主 CPU 与内存占用">{percent(host.cpu_percent)} / {percent(host.memory_percent)}</span></td>
            <td><time className="mono" dateTime={host.lease_until}>{placementLeaseTime.format(new Date(host.lease_until))}</time></td>
            {writable && <td>{host.draining ? '—' : <button className="secondary" disabled={loading}
              aria-label={`${host.paused ? '恢复' : '暂停'} ${host.node.id} 选址`} onClick={() => toggle(host)}>
              {host.paused ? '恢复选址' : '暂停选址'}</button>}</td>}
          </tr>)} />}
    </div>
  </Card>;
}

function HostConfig({ api }) {
  const view = useNodeView(api, '/v1/admin/host/config');
  const { report, error } = view;
  const network = report?.network;
  const waitStages = (report?.modes ?? []).flatMap((mode) =>
    (mode.matchmaking_wait_stages ?? []).map((stage) => ({ mode: mode.key, ...stage })));

  const basics = report && [
    ['配置来源', { defaults: '内置默认值', file: '启动配置文件', embedded: '嵌入式宿主' }[report.source]],
    ['配置格式版本', report.format_version],
    ['HTTP 监听', report.http.bind], ['HTTP TLS', report.http.tls],
    ['读取请求头超时', report.http.read_header_timeout], ['读取请求超时', report.http.read_timeout],
    ['写入响应超时', report.http.write_timeout], ['空闲连接超时', report.http.idle_timeout],
    ['请求头字节上限', report.http.max_header_bytes], ['HTTP 公告地址', report.node.api],
    ...(network ? [
      ['UDP 监听', report.udp_bind], ['UDP 公告地址', report.node.udp],
      ['网络轮询', network.poll_interval], ['入房超时', network.join_timeout],
      ['房间上限', network.max_rooms], ['连接上限', network.max_connections],
      ['每轮读取上限', network.max_messages_per_poll], ['每秒入站消息上限', network.receive_quota.messages_per_second],
      ['每秒入站字节上限', network.receive_quota.bytes_per_second],
      ['排空期限', report.drain_timeout], ['奖励提交超时', report.reward_commit_timeout], ['待写日志上限', report.effect_journal_capacity],
    ] : []),
    ['数据库连接池上限', report.database_max_connections],
    ['集群', report.features.cluster], ['运营验证器', report.features.operator_mfa], ['邮件找回', report.features.password_recovery],
    ['游客登录', report.features.guest_auth], ['邮箱验证', report.features.email_verification],
    ['平台供应器', report.features.providers?.join('、') || '—'],
    ...(network && report.features.cluster ? [
      ['选址地区', report.placement.region || '未设置'],
      ['选址 CPU 上限', report.placement.max_cpu_percent ? `${report.placement.max_cpu_percent}%` : '关闭'],
      ['选址内存上限', report.placement.max_memory_percent ? `${report.placement.max_memory_percent}%` : '关闭'],
    ] : []),
  ];
  return <><Card title="宿主启动配置" action={<NodeViewControls view={view} refreshLabel="刷新配置" />}>
    {error ? <p className="details notice error" role="alert">{error}</p> : report ? <div className="details">
      <NodeIdentity node={report.node} /><dl className="key-values">{basics.map(([name, value]) => <div key={name}>
        <dt>{name}</dt><dd>{typeof value === 'boolean' ? value ? '启用' : '关闭' : value ?? '—'}</dd>
      </div>)}</dl>
    </div> : <p className="details" role="status">正在读取生效配置…</p>}
  </Card>{network && <Card title="玩法启动预算"><Table headers={['玩法', '模拟 Hz', '移动 Hz', '快照 Hz', '记录发布 Hz', '快速字段 Hz', '玩家 / 实体上限', '回溯 tick', '录制']}
    rows={report.modes.map((mode) => <tr key={mode.key}><td>{mode.key}</td><td>{mode.simulation_hz}</td>
      <td>{Number(mode.move_hz.toFixed(2))}</td><td>{Number(mode.snapshot_hz.toFixed(2))}</td>
      <td>{mode.record_interval_ticks === 0 ? '手动' : Number(mode.record_hz.toPrecision(4))}</td>
      <td>{mode.record_projection_interval_ticks === 0 ? '随记录' : Number(mode.record_projection_hz.toPrecision(4))}</td>
      <td>{mode.max_players} / {mode.max_actors}</td>
      <td>{mode.rewind_ticks}</td><td>{mode.recording ? '启用' : '关闭'}</td></tr>)} /></Card>}
    {waitStages.length > 0 && <Card title="匹配等待阶段"><Table headers={['玩法', '已等待（秒）', '目标人数', '等级差']}
      rows={waitStages.map((stage) => <tr key={`${stage.mode}/${stage.after_seconds}`}><td>{stage.mode}</td>
        <td>{stage.after_seconds}</td><td>{stage.preferred_players || '申请最低人数'}</td>
        <td>{stage.max_level_gap ?? '不限'}</td></tr>)} /></Card>}</>;
}

const templatesPath = '/v1/admin/acl/templates';
const staffPath = '/v1/admin/staff';
const invitationPath = `${staffPath}/invitations`;

function StaffPanel({ members, invites, templates, ownId, action, more }) {
  function issue(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const username = String(fields.get('username')).trim();
    const email = String(fields.get('email')).trim();
    action({ title: '签发运营邀请', target: email ? `${username} · ${email}` : username, path: invitationPath,
      method: 'POST', showInvitationCode: true,
      body: { username, email: email || undefined, display_name: String(fields.get('display_name')).trim(), role: fields.get('role'),
        template: String(fields.get('template')).trim() || undefined, mfa_required: fields.has('mfa') } });
  }

  return <><Card title="签发邀请"><form className="season-form" onSubmit={issue}>
    <label>用户名<input name="username" autoCapitalize="none" spellCheck={false} minLength={3} maxLength={32}
      pattern="[A-Za-z0-9_.\u002d]+" title="3 至 32 位英文字母、数字、点、下划线或连字符" required /></label>
    <label>邮箱（选填）<input name="email" type="email" maxLength={254} /></label>
    <label>显示名称<input name="display_name" maxLength="32" required /></label>
    <label>运营角色<select name="role"><option value="moderator">版主</option><option value="operator">运营</option></select></label>
    <label>权限模板键<input name="template" list="staff-acl-keys" maxLength="48" /></label>
    <datalist id="staff-acl-keys">{templates.map((template) => <option key={template.key} value={template.key}>{template.name}</option>)}</datalist>
    <label>要求绑定验证器<input name="mfa" type="checkbox" /></label>
    <button className="primary">签发邀请</button>
  </form></Card>
    <Card title="待接受的邀请"><Table headers={['受邀账号', '角色', '到期时间', '操作']} rows={invites.invitations.map((invite) => <tr key={invite.id}>
      <td><b>{invite.username}</b>{invite.email && <small>{invite.email}</small>}</td><td>{roleName[invite.role]}</td><td>{formatTime(invite.expires_at)}</td>
      <td><button className="danger" onClick={() => action({ title: '撤销邀请', target: invite.username,
        path: `${invitationPath}/${encoded(invite.id)}`, method: 'DELETE' })}>撤销</button></td></tr>)} />
      {invites.next && <div className="details"><button className="secondary" onClick={() => more('invitations')}>加载更多邀请</button></div>}
    </Card>
    <Card title="运营人员"><Table headers={['账号', '角色', '模板', '验证器', '操作']} rows={members.staff.map((member) => <tr key={member.id}>
      <td><b>{member.display_name}</b>{member.username && <small>{member.username}</small>}{member.email && <small>{member.email}</small>}</td>
      <td>{roleName[member.role]}</td><td>{member.acl_template || '角色默认权限'}</td>
      <td>{member.mfa_enabled ? '已绑定' : member.mfa_required ? '待绑定' : '未启用'}{member.password_reset_pending && <small>待重置密码</small>}</td>
      <td>{member.id !== ownId && member.role !== 'admin' && <button className="danger" onClick={() => action({ title: '移除运营权限',
        target: `${member.display_name} 将退出运营台。`, path: `${staffPath}/${encoded(member.id)}`, method: 'DELETE' })}>移除运营权限</button>}</td>
    </tr>)} />{members.next && <div className="details"><button className="secondary" onClick={() => more('staff')}>加载更多人员</button></div>}</Card></>;
}

const permissionNames = {
  'accounts.identity': '查看账号登录身份', 'accounts.social.read': '查看账号社交关系', 'accounts.social.write': '解除好友或撤销申请',
  'accounts.identity.unlink': '解除渠道身份绑定', 'accounts.sessions.revoke': '撤销玩家游戏会话',
  'accounts.profile.write': '修改玩家昵称',
  'segments.read': '查看玩家分群',
  'hosts.profile': '采样宿主 CPU 并下载结果',
  'accounts.export': '导出账号归档', 'accounts.import': '导入账号归档', 'accounts.delete': '注销玩家账号',
  'characters.reconcile': '按流水修复资产余额',
  'characters.ledger.annotate': '添加资产流水备注', 'operations.mutate': '执行已登记的运营写入',
  'notes.read': '查看客服备注', 'notes.write': '添加客服备注', 'notes.delete': '删除客服备注',
  'chat.read': '查看聊天历史', 'chat.delete': '移除聊天消息', 'chat.private': '审核指定私聊', 'chat.purge': '按时间清理聊天消息',
  'storage.read': '读取玩家存档', 'storage.write': '写入玩家存档', 'storage.delete': '删除玩家存档',
  'storage.moderate': '管理获授权的存档集合', 'storage.grants': '授予或撤销存档集合权限', 'storage.import': '批量导入存档',
  'announcements.read': '查看运营公告', 'announcements.send': '发布运营公告',
  'notifications.read': '查看玩家通知', 'notifications.delete': '删除玩家通知',
  'purchases.read': '查询渠道订单',
  'operations.read': '查看接口目录', 'operations.invoke': '调用已授权的只读接口',
  'analytics.read': '查看分析事件',
  'rankings.read': '查看榜单', 'rankings.write': '创建榜单和修正成绩', 'rankings.delete': '移除榜单和取消参赛资格',
  'guilds.read': '查看公会及成员', 'guilds.write': '修改公会与成员', 'guilds.delete': '强制解散公会', 'guilds.export': '导出公会及成员',
};

function AccessTemplates({ page, action, more }) {
  const [selected, setSelected] = useState('');
  const current = page.templates.find((item) => item.key === selected);
  return <><Card title="权限模板" action={<button className="secondary" onClick={() => setSelected('')}>新建模板</button>}>
    <Table headers={['模板', '说明', '权限数', '操作']} rows={page.templates.map((item) => <tr key={item.key}>
      <td><b>{item.name}</b><small>{item.key}</small></td><td>{item.description || '—'}</td><td>{item.permissions.length}</td>
      <td><button className="secondary" onClick={() => setSelected(item.key)}>编辑</button></td></tr>)} />
    {page.next && <div className="details"><button className="secondary" onClick={more}>加载更多</button></div>}
  </Card><Card title={current ? `编辑 ${current.name}` : '新建权限模板'}>
    <form className="details" key={current?.revision ?? 'new'} onSubmit={(event) => {
      event.preventDefault();
      const fields = new FormData(event.currentTarget);
      const key = String(fields.get('key')).trim();
      action({ title: current ? '更新权限模板' : '创建权限模板', target: key,
        path: current ? `${templatesPath}/${encoded(key)}` : templatesPath, method: current ? 'PUT' : 'POST',
        body: { key, name: String(fields.get('name')).trim(), description: String(fields.get('description')).trim(),
          permissions: fields.getAll('permission'), revision: current?.revision } });
    }}>
      <div className="inline-form"><label>模板键<input name="key" maxLength="48" pattern="[A-Za-z0-9_.\u002d]+" readOnly={Boolean(current)} defaultValue={current?.key} required /></label>
        <label>模板名称<input name="name" maxLength="32" defaultValue={current?.name} required /></label>
        <label>说明<input name="description" maxLength="256" defaultValue={current?.description} /></label></div>
      <fieldset className="permission-list"><legend>可用操作</legend>{page.rules.map((rule) => <label key={rule.key}>
        <input name="permission" type="checkbox" value={rule.key} defaultChecked={current?.permissions.includes(rule.key)} />
        <span>{permissionNames[rule.key] || rule.key}</span><small>{roleName[rule.minimum]}起</small>
      </label>)}</fieldset>
      <div className="button-row"><button className="primary">保存模板</button>{current &&
        <button className="danger" type="button" onClick={() => action({ title: '删除权限模板', target: current.name,
          path: `${templatesPath}/${encoded(current.key)}?revision=${encoded(current.revision)}`, method: 'DELETE' })}>删除模板</button>}</div>
    </form>
  </Card></>;
}

function allowedTab(selected, permissions) {
  const available = navigation.filter(([, , , grants]) => grants.some((grant) => permissions.includes(grant)));
  return available.find(([key]) => key === selected)?.[0] ?? available[0]?.[0] ?? '';
}

function consoleLocation() {
  const query = new URLSearchParams(window.location.search);
  return { view: query.get('view') || 'overview', tournament: query.get('tournament') || '' };
}

function useConsoleLocation() {
  const [location, setLocation] = useState(consoleLocation);
  useEffect(() => {
    const restore = () => setLocation(consoleLocation());
    window.addEventListener('popstate', restore);
    return () => window.removeEventListener('popstate', restore);
  }, []);
  function open(view, tournament = '') {
    const current = new URL(window.location.href);
    current.searchParams.set('view', view);
    if (tournament) current.searchParams.set('tournament', tournament);
    else current.searchParams.delete('tournament');
    if (current.href !== window.location.href) {
      window.history.pushState(window.history.state, '', current);
      setLocation({ view, tournament });
    }
  }
  return [location, open];
}

function Console({ session, logout, api }) {
  const { t, errorText, time } = useLocale();
  const [location, setTab] = useConsoleLocation();
  const selectedTab = location.view;
  const [permissions, setPermissions] = useState([]);
  const [accessLoaded, setAccessLoaded] = useState(false);
  const [templatePage, setTemplatePage] = useState({ templates: [], rules: [] });
  const [staff, setStaff] = useState({ staff: [] });
  const [invitations, setInvitations] = useState({ invitations: [] });
  const [dashboard, setDashboard] = useState(null);
  const [nodes, setNodes] = useState([]);
  const [node, setNode] = useState('');
  const [seasons, setSeasons] = useState(null);
  const [releases, setReleases] = useState([]);
  const [configDefinitions, setConfigDefinitions] = useState([]);
  const [runtimeSettings, setRuntimeSettings] = useState({});
  const [modes, setModes] = useState(null);
  const [mode, setMode] = useState('arena');
  const [notice, setNotice] = useState(null);
  const [confirmation, setConfirmation] = useState(null);
  const [confirmationError, setConfirmationError] = useState('');
  const [assetRefresh, setAssetRefresh] = useState(0);
  const [accountDeletionTracking, setAccountDeletionTracking] = useState(null);
  const [details, setDetails] = useState(null);
  const [operatorCode, setOperatorCode] = useState(null);
  const [busy, setBusy] = useState(false);
  const dashboardRequest = useRef(0);
  const pageRequest = useRef(0);
  const level = roleLevel[session.role] ?? 0;
  const can = (key) => permissions.includes(key);
  const tab = allowedTab(selectedTab, permissions);
  const dashboardPath = node ? `/v1/admin/dashboard?node=${encoded(node)}` : '/v1/admin/dashboard';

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
      if (active === 'seasons' || active === 'tournaments' || active === 'rankings') {
        const data = await api('/v1/admin/modes');
        if (!current()) return;
        setModes(data);
      }
      if (active === 'seasons') {
        const data = await api('/v1/admin/seasons/' + encoded(mode));
        if (current()) setSeasons({ mode, data });
      }
      if (active === 'configs') {
        const [releases, definitions, settings] = await Promise.all([
          granted('configs.read') ? api('/v1/admin/configs') : [],
          granted('configs.read') ? api('/v1/admin/config-definitions') : [],
          granted('runtime.read') ? api('/v1/admin/runtime-settings') : {},
        ]);
        if (!current()) return;
        setReleases(releases);
        setConfigDefinitions(definitions);
        setRuntimeSettings(settings);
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
    try {
      const extra = await api(`${templatesPath}?after=${encoded(templatePage.next)}`);
      if (view !== pageRequest.current) return;
      setTemplatePage(({ templates }) => ({ ...extra, templates: [...templates, ...extra.templates] }));
    } catch (error) { setNotice({ error }); }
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
    <aside className="sidebar"><Brand /><nav aria-label={t('app.navigation')}>{navigation.filter(([, , , grants]) => grants.some(can))
      .map(([key, title, Icon]) => <button key={key} aria-current={tab === key ? 'page' : undefined} onClick={() => setTab(key)}><Icon size={19} />{t(title)}</button>)}</nav>
      <div className="sidebar-foot"><div className="avatar">{Array.from(session.display_name)[0] || 'A'}</div><div><b>{session.display_name}</b><span>{roleLevel[session.role] === undefined ? session.role : t('role.' + session.role)}</span></div>
        <button className="icon-button logout" aria-label={t('app.logout')} onClick={() => logout().catch(() => {})}><LogOut size={18} /></button></div>
    </aside>
    <main className="mainpane"><header className="topbar"><div><h1>{t(navigation.find(([key]) => key === tab)?.[1] ?? 'app.console')}</h1>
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
        {tab === 'rooms' && <OperatorRoomDirectory nodes={nodes} can={can} action={openConfirmation} api={api} refreshKey={assetRefresh} />}
        {tab === 'accounts' && <AccountDirectory key={String(can('accounts.identity'))} level={level} ownId={session.id}
          can={can} templates={templatePage.templates} action={openConfirmation} api={api} refreshKey={assetRefresh}
          deletionTracking={accountDeletionTracking} setDeletionTracking={setAccountDeletionTracking} />}
        {tab === 'segments' && <OperatorSegments api={api} canReadMembers={can('accounts.read')} refreshKey={assetRefresh} />}
        {tab === 'chat' && <ChatReview key={String(can('chat.private'))} api={api} canDelete={can('chat.delete')}
          canReadPrivate={can('chat.private')} canPurge={can('chat.purge')} action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'guilds' && <OperatorGuilds api={api} refreshKey={assetRefresh} action={openConfirmation}
          canWrite={can('guilds.write')} canDelete={can('guilds.delete')} canExport={can('guilds.export')} />}
        {tab === 'announcements' && <AnnouncementsPanel api={api} writable={can('announcements.send')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'notifications' && <NotificationsPanel api={api} deletable={can('notifications.delete')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'purchases' && <OperatorPurchases api={api} refreshKey={assetRefresh} />}
        {tab === 'seasons' && <Seasons seasons={seasons?.mode === mode ? seasons.data : []} modes={modes ?? []} mode={mode} setMode={setMode} writable={can('seasons.write')} action={openConfirmation} />}
        {tab === 'configs' && <>
          {can('runtime.read') && <RuntimeSettings settings={runtimeSettings} writable={can('runtime.write')} action={openConfirmation}
            openRooms={can('rooms.read') ? () => setTab('rooms') : null} />}
          {can('configs.read') && <ConfigReleases releases={releases} definitions={configDefinitions} writable={can('configs.write')}
            action={openConfirmation} api={api} refreshKey={assetRefresh} />}
        </>}
        {tab === 'tournaments' && <Tournaments modes={modes ?? []} writable={can('tournaments.write')} action={openConfirmation} api={api}
          refreshKey={assetRefresh} activeId={location.view === 'tournaments' ? location.tournament : ''}
          open={(id) => setTab('tournaments', id)} />}
        {tab === 'rankings' && <OperatorRankings api={api} modes={modes} writable={can('rankings.write')} deletable={can('rankings.delete')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'host-config' && <HostConfig api={api} />}
        {tab === 'storage' && <StoragePanel api={api} manageGrants={can('storage.grants')}
          importEnabled={(can('storage.import') && can('storage.write')) || can('storage.moderate')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'host-resources' && <HostResources api={api} canPlace={can('nodes.placement')} canProfile={can('hosts.profile')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'match-queues' && <MatchQueues api={api} />}
        {tab === 'operations' && <OperatorOperations api={api} action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'analytics' && <OperatorAnalytics api={api} refreshKey={assetRefresh} showAccounts={can('accounts.read')} />}
        {tab === 'audit' && <OperatorAudit api={api} refreshKey={assetRefresh} open={setDetails} />}
        {tab === 'acl' && <AccessTemplates page={templatePage} action={openConfirmation} more={moreTemplates} />}
        {tab === 'staff' && <StaffPanel members={staff} invites={invitations} templates={templatePage.templates}
          action={openConfirmation} ownId={session.id} more={moreStaff} />}
        {accessLoaded && !tab && <p className="details">{t('app.noAccess')}</p>}
      </div>
    </main>
    {(confirmation || details) && <Modal title={confirmation ? formatMessage(t, confirmation.title) : t('app.details')} close={() => { if (!busy) { setConfirmation(null); setDetails(null); } }}>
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

function Modal({ title, close, children }) {
  const { t } = useLocale();
  const dialog = useRef(null);
  useEffect(() => {
    const element = dialog.current;
    element.showModal();
    return () => element.close();
  }, []);
  return <dialog ref={dialog} className="modal" aria-label={title} onCancel={(event) => { event.preventDefault(); close(); }}>
    <div className="card-heading"><h2>{title}</h2><button className="icon-button" onClick={close} aria-label={t('app.closeDialog')}><X size={20} /></button></div>
    <div className="modal-content">{children}</div></dialog>;
}

function App() {
  const operator = useOperatorSession();
  return operator.session ? <Console {...operator} /> : <Login {...operator} />;
}

createRoot(document.getElementById('root')).render(<LocaleProvider><App /></LocaleProvider>);
