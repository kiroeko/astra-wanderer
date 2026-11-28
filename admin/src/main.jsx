import React, { useEffect, useRef, useState } from 'react';
import { createRoot } from 'react-dom/client';
import {
  Activity, BellRing, CircleAlert, ClipboardList, Compass, Database, Inbox, LayoutDashboard, LogOut,
  Flag, Megaphone, MessageSquare, RefreshCw, Search, Server, ShieldCheck, SlidersHorizontal, Trophy, Users, X,
} from 'lucide-react';
import { useOperatorSession } from './api.js';
import { ChatReview } from './ChatReview.jsx';
import { ConfigReleaseEditor } from './ConfigReleaseEditor.jsx';
import { Badge, Card, Table } from './OperatorUI.jsx';
import { AnnouncementsPanel, NotificationsPanel } from './OperatorNotices.jsx';
import { OperatorGuilds } from './OperatorGuilds.jsx';
import { OperatorRankings } from './OperatorRankings.jsx';
import { StoragePanel } from './StoragePanel.jsx';
import './style.css';

const navigation = [
  ['overview', '总览', LayoutDashboard, ['rooms.read']], ['rooms', '房间', Server, ['rooms.read']],
  ['accounts', '账号', Users, ['accounts.read']], ['chat', '聊天管理', MessageSquare, ['chat.read']],
  ['guilds', '公会', Flag, ['guilds.read']],
  ['announcements', '公告', Megaphone, ['announcements.read']],
  ['notifications', '玩家通知', Inbox, ['notifications.read']],
  ['storage', '存档', Database, ['storage.read']],
  ['seasons', '赛季', Trophy, ['seasons.read']], ['tournaments', '赛事', Trophy, ['tournaments.read']],
  ['rankings', '榜单', Trophy, ['rankings.read']],
  ['configs', '运营配置', SlidersHorizontal, ['configs.read', 'runtime.read']],
  ['host-config', '宿主配置', Server, ['hosts.config']],
  ['host-resources', '宿主资源', Activity, ['metrics.read']],
  ['audit', '审计记录', ClipboardList, ['audit.read']], ['acl', '权限模板', ShieldCheck, ['acl.manage']],
  ['staff', '运营人员', Users, ['staff.manage']],
];
const roleName = { player: '玩家', moderator: '版主', operator: '运营', admin: '管理员' };
const roleLevel = { player: 0, moderator: 1, operator: 2, admin: 3 };
const nodeRoleName = { combined: '综合节点', matchmaker: '匹配节点', room: '房间节点' };
const nodeDrainEffect = {
  combined: '停止本节点的匹配调度、建房和发放新席位。',
  matchmaker: '停止本节点的匹配调度，集群中的排队请求保留。',
  room: '停止本节点建房和发放新席位。',
};
const nodeOptionLabel = (node) => `${node.id} · ${nodeRoleName[node.role]}`;
const formatTime = (value) => value ? new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' }).format(new Date(value)) : '—';
const encoded = encodeURIComponent;

function Brand() {
  return <div className="brand"><div className="brand-mark"><Compass size={25} /></div><div><b>Astra Wanderer</b><span>运营控制台</span></div></div>;
}

function Login({ login, requestPasswordReset, resetPassword, resetOperatorPassword, redeemOperatorInvitation, beginEnrollment, confirmEnrollment, finishEnrollment }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [recovery, setRecovery] = useState('');
  const [changed, setChanged] = useState('');
  const [needsCode, setNeedsCode] = useState(false);
  const [enrollment, setEnrollment] = useState(null);
  const [confirmed, setConfirmed] = useState(null);

  async function submit(event) {
    event.preventDefault();
    const values = new FormData(event.currentTarget);
    setBusy(true);
    setError('');
    const identifier = String(values.get('identifier')).trim();
    const password = String(values.get('password'));
    try {
      if (event.nativeEvent.submitter?.value === 'enroll') setEnrollment(await beginEnrollment(identifier, password));
      else await login(identifier, password, String(values.get('code') ?? '').trim());
    } catch (failure) {
      if (failure.code === 'mfa_required') setNeedsCode(true);
      if (failure.code === 'operator_password_change_required') setRecovery('operator');
      setError(failure.message);
    }
    finally { setBusy(false); }
  }

  function closeRecovery() { setRecovery(''); setError(''); setNeedsCode(false); }
  function finishRecovery() {
    closeRecovery();
    setChanged(recovery === 'invite' ? '邀请已接受，请使用受邀用户名和新密码登录。' : '密码已重置，请重新登录。');
  }

  async function confirm(event) {
    event.preventDefault();
    const code = String(new FormData(event.currentTarget).get('code')).trim();
    setBusy(true);
    setError('');
    try {
      setConfirmed(await confirmEnrollment(enrollment.challenge, code));
      setEnrollment(null);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  return <main className="login-page">
    <div className="login-side"><Brand /><div className="login-compass" aria-hidden="true"><Compass strokeWidth={0.75} /></div></div>
    <section className="login-content">{confirmed ? <section className="login-form">
      <h1>保存恢复码</h1>
      <p>验证器无法使用时，可以用一个恢复码登录。每个码只能用一次，此页只显示一次。</p>
      <pre>{confirmed.recovery_codes.join('\n')}</pre>
      <button className="primary" onClick={() => finishEnrollment(confirmed.session)}>已保存，进入控制台</button>
    </section> : enrollment ? <form className="login-form" onSubmit={confirm}>
      <h1>绑定验证器</h1>
      <p>在验证器中添加基于时间的账号，将下面的密钥输入验证器，再输入它显示的六位代码。</p>
      <p><code>{enrollment.secret}</code></p>
      <label>验证器代码<input name="code" inputMode="numeric" autoComplete="one-time-code" pattern="[0-9]{6}" required /></label>
      {error && <p className="notice error" role="alert"><CircleAlert size={17} />{error}</p>}
      <button className="primary" disabled={busy}>确认绑定</button>
      <button type="button" className="secondary" disabled={busy} onClick={() => { setEnrollment(null); setError(''); }}>返回登录</button>
    </form> : recovery ? <PasswordRecovery key={recovery} invitation={recovery === 'invite'} request={recovery === 'email' ? requestPasswordReset : null}
      reset={recovery === 'invite' ? redeemOperatorInvitation : recovery === 'email' ? resetPassword : resetOperatorPassword} close={closeRecovery} finish={finishRecovery}
      switchToOperator={() => setRecovery('operator')} /> : <form className="login-form" onSubmit={submit}>
      <div className="login-icon"><ShieldCheck size={25} /></div><h1>运营账号登录</h1>
      {changed && <p className="notice success" role="status">{changed}</p>}
      <label>用户名或邮箱<input name="identifier" type="text" autoComplete="username" autoCapitalize="none" spellCheck={false}
        maxLength={254} required onChange={() => setNeedsCode(false)} /></label>
      <label>密码<input name="password" type="password" autoComplete="current-password" required /></label>
      {needsCode && <label>验证器代码或恢复码<input name="code" autoComplete="one-time-code" required /></label>}
      {error && <p className="notice error" role="alert"><CircleAlert size={17} />{error}</p>}
      <button className="primary" disabled={busy}>{busy ? '正在登录…' : '登录'}</button>
      {!needsCode && <button className="secondary" value="enroll" disabled={busy}>绑定验证器</button>}
      <button type="button" className="secondary" disabled={busy}
        onClick={() => { setError(''); setChanged(''); setRecovery('email'); }}>找回密码</button>
      <button type="button" className="secondary" disabled={busy}
        onClick={() => { setError(''); setChanged(''); setRecovery('invite'); }}>接受运营邀请</button>
    </form>}</section>
  </main>;
}

function PasswordRecovery({ invitation, request, reset, close, finish, switchToOperator }) {
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState(null);
  async function submit(event, action) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setNotice(null);
    try { await action(form); }
    catch (error) { setNotice({ error: true, text: error.message }); }
    finally { setBusy(false); }
  }
  return <div className="login-form">
    <h1>{invitation ? '接受运营邀请' : request ? '邮箱找回密码' : '使用管理员重置码'}</h1>
    {request && <form className="recovery-fields" onSubmit={(event) => submit(event, async (fields) => {
      await request(String(fields.get('email')).trim());
      setNotice({ text: '如果该邮箱已关联账号，将收到重置码。' });
    })}>
      <label>账号邮箱<input name="email" type="email" autoComplete="username" required /></label>
      <button className="secondary" disabled={busy}>发送邮件重置码</button>
    </form>}
    <form className="recovery-fields" onSubmit={(event) => submit(event, async (fields) => {
      await reset(String(fields.get('code')).trim(), String(fields.get('password')));
      finish();
    })}>
      <label>{invitation ? '邀请码' : request ? '邮件重置码' : '运营重置码'}<input name="code" autoComplete="one-time-code" maxLength="43" required /></label>
      <label>新密码<input name="password" type="password" autoComplete="new-password" minLength="12" maxLength="256" required /></label>
      {notice && <p className={`notice ${notice.error ? 'error' : 'success'}`} role={notice.error ? 'alert' : 'status'}>{notice.text}</p>}
      <button className="primary" disabled={busy}>{invitation ? '创建运营账号' : '重置密码'}</button>
    </form>
    {request && <button type="button" className="secondary" disabled={busy} onClick={switchToOperator}>使用管理员重置码</button>}
    <button type="button" className="secondary" disabled={busy} onClick={close}>返回登录</button>
  </div>;
}

function RoomStatus({ room }) {
  return room.failure ? <Badge tone="red">失败</Badge> : room.accepting ? <Badge tone="green">开放</Badge> : <Badge tone="amber">已锁定</Badge>;
}

function SeatMeter({ room }) {
  const used = room.connected + room.reserved + room.reconnecting;
  return <div className="seat-meter"><progress max={room.capacity} value={used} aria-label="席位使用量" /><span>{used} / {room.capacity}</span></div>;
}

function RegionHotspots({ region }) {
  const [ranking, setRanking] = useState('subscribed_hot_cells');
  return <section aria-label="空间热点">
    <div className="card-heading"><h2>空间热点</h2>
      <select aria-label="热点排序" value={ranking} onChange={(event) => setRanking(event.target.value)}>
        <option value="subscribed_hot_cells">按订阅人数</option><option value="hot_cells">按所在格人数</option>
      </select>
    </div>
    <div className="details">
      <dl className="key-values"><div><dt>采样 tick</dt><dd>{region.tick}</dd></div>
        <div><dt>活跃区块</dt><dd>{region.active_chunks}</dd></div>
        <div><dt>待发分片席位</dt><dd>{region.transferring_seats} / {region.connected_seats}</dd></div>
        <div><dt>近 {region.window_ticks} tick 入队</dt><dd>{(region.patch_bytes / 1024).toFixed(1)} KiB</dd></div>
        <div><dt>背压席位 tick</dt><dd>{region.backpressured_seat_ticks}</dd></div></dl>
    </div>
    <Table headers={['空间 / 格坐标', '玩家', '订阅', '记录', '事件']} empty="当前没有热点格子"
      rows={(region[ranking] ?? []).map((cell) => <tr key={`${cell.space}/${cell.x}/${cell.z}`}>
        <td className="mono">{cell.space} / ({cell.x}, {cell.z})</td><td>{cell.players}</td>
        <td>{cell.subscribers}</td><td>{cell.records}</td><td>{cell.events}</td></tr>)} />
  </section>;
}

function Overview({ data, openRooms }) {
  const rooms = data?.rooms ?? [];
  const hasRooms = data?.node.role !== 'matchmaker';
  const stats = [
    ['在线玩家', data?.online, `${data?.accounts ?? '—'} 个账号`, Users, 'blue'],
    ...(hasRooms ? [['活跃房间', data ? rooms.filter((room) => !room.failure).length : null, data?.node.id || '—', Server, 'teal']] : []),
    ['等待匹配', data?.queued_groups, '排队组数', Activity, 'violet'],
    ...(hasRooms ? [['待结算', data?.pending_rewards, '战斗奖励', BellRing, 'amber']] : []),
  ];
  return <>
    <div className={hasRooms ? 'stat-grid' : 'stat-grid matching-stats'}>{stats.map(([label, value, detail, Icon, tone]) => <article className="stat card" key={label}>
      <div className={`stat-icon ${tone}`}><Icon size={21} /></div><div><p>{label}</p><strong>{value ?? '—'}</strong><small>{detail}</small></div>
    </article>)}</div>
    {hasRooms && <Card title="房间运行" action={<button className="secondary" onClick={openRooms}>查看房间</button>}>
      <Table headers={['房间', '状态', '席位', '平均 tick 耗时', '丢弃输入']} empty="当前节点没有活跃房间"
        rows={rooms.slice(0, 8).map((room) => <tr key={room.id}><td><b>{room.name}</b><small>{room.mode}</small></td>
          <td><RoomStatus room={room} /></td><td><SeatMeter room={room} /></td>
          <td className="mono">{room.metrics.mean_step_ms.toFixed(2)} ms</td><td>{room.metrics.dropped_inputs}</td></tr>)} />
    </Card>}
    {data && <div className="node-line"><Activity size={17} /><NodeIdentity node={data.node} />
      {data.node.udp && <span className="mono">{data.node.udp}</span>}<span>{data.goroutines} 个 goroutine</span>
    </div>}
  </>;
}

function RoomInspection({ roomId, canReadState, api }) {
  const [snapshot, setSnapshot] = useState(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function inspect(expanded) {
    setBusy(true);
    setError('');
    try {
      const query = expanded ? `?state=1&epoch=${encoded(snapshot.epoch)}` : '';
      setSnapshot(await api(`/v1/admin/rooms/${encoded(roomId)}/inspect${query}`));
    } catch (failure) {
      setError(failure.message);
      setSnapshot(null);
    } finally { setBusy(false); }
  }

  return <section className="details"><div className="button-row">
    <button className="secondary" disabled={busy} onClick={() => inspect(false)}>{snapshot ? '刷新房间检查' : '检查房间'}</button>
    {snapshot?.state_available && canReadState && <button className="secondary" disabled={busy} onClick={() => inspect(true)}>读取公开状态</button>}
  </div>
    {error && <p className="notice error" role="alert">{error}</p>}
    {snapshot && <><dl className="key-values">
      <div><dt>房间实例</dt><dd className="mono">{snapshot.epoch}</dd></div><div><dt>采样 tick</dt><dd>{snapshot.tick}</dd></div>
      <div><dt>实体</dt><dd>{snapshot.actor_count}</dd></div><div><dt>状态记录</dt><dd>{snapshot.record_count}</dd></div>
      <div><dt>区域记录</dt><dd>{snapshot.regional_record_count}</dd></div>
    </dl>{canReadState && snapshot.state && <pre className="room-inspection-state">{JSON.stringify(snapshot.state, null, 2)}</pre>}
      {canReadState && snapshot.truncated?.length > 0 && <p>已截断字段 {snapshot.truncated.join('、')}</p>}
    </>}
  </section>;
}

function RoomDirectory({ data, can, action, api }) {
  const [query, setQuery] = useState('');
  const [selected, setSelected] = useState(null);
  const rooms = data?.rooms ?? [];
  const room = rooms.find((item) => item.id === selected);
  const filter = query.trim().toLowerCase();
  if (data?.node.role === 'matchmaker') {
    return <Card title="房间列表"><p className="details">从顶部切换到承载房间的节点即可查看房间。</p></Card>;
  }
  return <div className={room ? 'split' : ''}>
    <Card title="房间列表" action={<label className="search"><Search size={17} /><input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="房间名或 ID" aria-label="搜索房间" /></label>}>
      <Table headers={['房间', '状态', '席位', '详情']} rows={rooms.filter((item) => `${item.name} ${item.id}`.toLowerCase().includes(filter))
        .map((item) => <tr key={item.id} className={item.id === selected ? 'selected' : ''}><td><b>{item.name}</b><small>{item.mode}</small></td><td><RoomStatus room={item} /></td><td><SeatMeter room={item} /></td>
          <td><button className="secondary" onClick={() => setSelected(item.id)}>查看</button></td></tr>)} />
    </Card>
    {room && <Card title={room.name} action={<button className="icon-button" onClick={() => setSelected(null)} aria-label="关闭房间详情"><X size={18} /></button>}>
      <div className="details"><span className="mono identifier">{room.id}</span><RoomStatus room={room} />
        <dl className="key-values"><div><dt>权威 tick</dt><dd>{room.metrics.tick}</dd></div><div><dt>峰值耗时</dt><dd>{room.metrics.peak_step_ms.toFixed(2)} ms</dd></div>
          <div><dt>输入队列</dt><dd>{room.metrics.input_queue}</dd></div><div><dt>慢帧</dt><dd>{room.metrics.slow_steps}</dd></div></dl>
        {(can('rooms.admission') || can('rooms.close')) && <div className="button-row">{can('rooms.admission') && <button className="secondary" disabled={data.draining && !room.accepting}
          onClick={() => action({ title: room.accepting ? '暂停接收新玩家' : '恢复接收新玩家', target: room.name,
            path: `/v1/admin/rooms/${encoded(room.id)}/admission`, method: 'PATCH', body: { accepting: !room.accepting } })}>
          {room.accepting ? '暂停接收' : '恢复接收'}</button>}
          {can('rooms.close') && <button className="danger" onClick={() => action({ title: '关闭房间', target: room.name, path: `/v1/admin/rooms/${encoded(room.id)}`, method: 'DELETE' })}>关闭房间</button>}</div>}
      </div>
      <Table headers={['角色', '席位', '操作']} rows={(room.members ?? []).map((member) => <tr key={member.character_id}>
        <td><span className="mono identifier">{member.character_id}</span><small>{member.actor_id ? `Actor ${member.actor_id}` : '尚未入房'}</small></td>
        <td>{({ reserved: '已预留', connected: '已连接', reconnecting: '待重连' })[member.state] || member.state}</td>
        <td>{can('rooms.kick') && <button className="danger" onClick={() => action({ title: '移除席位', target: member.character_id,
          path: `/v1/admin/rooms/${encoded(room.id)}/kick`, method: 'POST', body: { character_id: member.character_id } })}>踢出</button>}</td></tr>)} />
      {room.metrics.region && <RegionHotspots region={room.metrics.region} />}
      <RoomInspection key={room.id} roomId={room.id} canReadState={can('rooms.inspect')} api={api} />
    </Card>}
  </div>;
}

function AccountDirectory({ people, setQuery, level, ownId, can, templates, action, api, assetRefresh }) {
  const [selected, setSelected] = useState(null);
  const account = people.find((item) => item.id === selected);
  const searchable = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
  const banned = account?.banned_until && Date.parse(account.banned_until) > Date.now();
  const canManage = account && account.id !== ownId && level > (roleLevel[account.role] ?? 0);
  return <><div className={account ? 'split' : ''}>
    <Card title="账号列表" action={<form className="search" onSubmit={(event) => { event.preventDefault(); setQuery(String(new FormData(event.currentTarget).get('query')).trim()); }}>
      <Search size={17} /><input name="query" placeholder="昵称、用户名、邮箱或 ID" aria-label="搜索账号" /><button className="secondary">搜索</button></form>}>
      <Table headers={['账号', '权限', '状态', '详情']} rows={people.map((item) => <tr key={item.id} className={item.id === selected ? 'selected' : ''}>
        <td><b>{item.display_name}</b>{item.username && <small>{item.username}</small>}{item.email && <small>{item.email}</small>}</td>
        <td>{roleName[item.role] || item.role}</td>
        <td>{item.banned_until && Date.parse(item.banned_until) > Date.now() ? <Badge tone="red">封禁</Badge> : <Badge tone="green">正常</Badge>}</td>
        <td><button className="secondary" onClick={() => setSelected(item.id)}>查看</button></td></tr>)} />
    </Card>
    {account && <Card title={account.display_name} action={<button className="icon-button" aria-label="关闭账号详情" onClick={() => setSelected(null)}><X size={18} /></button>}>
      <div className="details"><span className="mono identifier">{account.id}</span>
        <dl className="key-values">
          {account.username && <div><dt>用户名</dt><dd>{account.username}</dd></div>}
          {account.email && <div><dt>邮箱</dt><dd>{account.email}</dd></div>}
          <div><dt>权限</dt><dd>{roleName[account.role] || account.role}</dd></div>
          <div><dt>创建时间</dt><dd>{searchable.format(new Date(account.created_at))}</dd></div>
        </dl>
        {banned && <p className="notice error">封禁至 {formatTime(account.banned_until)}</p>}
        {canManage && can('accounts.ban') && (banned ? <button className="secondary" onClick={() => action({ title: '解除封禁', target: account.display_name,
          path: `/v1/admin/accounts/${encoded(account.id)}/ban`, method: 'DELETE' })}>解除封禁</button> :
          <form className="inline-form" onSubmit={(event) => {
            event.preventDefault();
            const fields = new FormData(event.currentTarget);
            action({ title: '封禁账号', target: account.display_name, path: `/v1/admin/accounts/${encoded(account.id)}/ban`,
              method: 'POST', body: { minutes: Number(fields.get('minutes')), reason: String(fields.get('reason')).trim() } });
          }}><label>时长（分钟）<input name="minutes" type="number" min="1" max="525600" defaultValue="60" required /></label>
            <label>原因<input name="reason" maxLength="150" required /></label><button className="danger">封禁账号</button></form>)}
        {canManage && can('accounts.role') && <form className="inline-form" key={account.id + account.role} onSubmit={(event) => {
          event.preventDefault();
          const role = new FormData(event.currentTarget).get('role');
          action({ title: '更新账号权限', target: account.display_name, path: `/v1/admin/accounts/${encoded(account.id)}/role`, method: 'PATCH', body: { role } });
        }}><label>账号权限<select name="role" defaultValue={account.role}>
          <option value="player">玩家</option><option value="moderator">版主</option><option value="operator">运营</option>
        </select></label><button className="secondary">保存权限</button></form>}
        {canManage && can('accounts.password') && roleLevel[account.role] >= 1 && <button className="secondary"
          onClick={() => action({ title: '签发运营密码重置码', target: `${account.display_name} 的运营会话将立即退出。`,
            path: `/v1/admin/accounts/${encoded(account.id)}/password-reset`, method: 'POST', showResetCode: true })}>签发运营密码重置码</button>}
        {canManage && can('acl.manage') && (roleLevel[account.role] >= 1 || account.acl_template) &&
          <form className="inline-form" key={`${account.id}/${account.acl_template ?? ''}`} onSubmit={(event) => {
            event.preventDefault();
            const template = String(new FormData(event.currentTarget).get('acl')).trim();
            action({ title: '更新权限模板', target: `${account.display_name} · ${template || '默认角色权限'}`,
              path: `/v1/admin/accounts/${encoded(account.id)}/access`, method: 'PATCH', body: { previous: account.acl_template ?? '', template } });
          }}><label>模板键（留空恢复角色默认权限）<input name="acl" defaultValue={account.acl_template ?? ''} list="account-acl-options" maxLength="48" /></label>
            <datalist id="account-acl-options">{templates.map((item) => <option key={item.key} value={item.key}>{item.name}</option>)}</datalist>
            <button className="secondary">应用模板</button></form>}
      </div>
    </Card>}
  </div>{account && can('characters.read') && <AccountCharacters key={account.id} account={account} api={api}
    canGrant={can('characters.grant')} action={action} refresh={assetRefresh} />}</>;
}

function AccountCharacters({ account, api, canGrant, action, refresh }) {
  const [characters, setCharacters] = useState([]);
  const [selected, setSelected] = useState('');
  const [error, setError] = useState('');
  useEffect(() => {
    let active = true;
    setError('');
    api(`/v1/admin/accounts/${encoded(account.id)}/characters`).then((data) => {
      if (active) {
        setCharacters(data);
        setSelected((previous) => data.some((character) => character.id === previous) ? previous : data[0]?.id || '');
      }
    }).catch((failure) => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [account.id, api, refresh]);

  return <Card title={`${account.display_name} 的角色`} action={characters.length > 0 &&
    <select value={selected} onChange={(event) => setSelected(event.target.value)} aria-label="选择角色">
      {characters.map((character) => <option key={character.id} value={character.id}>{character.name}</option>)}</select>}>
    {error ? <p className="details notice error" role="alert">{error}</p> : selected ?
      <CharacterAssets key={selected} id={selected} api={api} canGrant={canGrant} action={action} refresh={refresh} /> :
      <p className="details">暂无角色。</p>}
  </Card>;
}

function CharacterAssets({ id, api, canGrant, action, refresh }) {
  const [data, setData] = useState(null);
  const [error, setError] = useState('');
  const [paging, setPaging] = useState(false);
  const [older, setOlder] = useState(true);
  const path = `/v1/admin/characters/${encoded(id)}`;
  useEffect(() => {
    let active = true;
    setError('');
    setOlder(true);
    api(path).then((snapshot) => { if (active) setData(snapshot); })
      .catch((failure) => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [path, api, refresh]);

  if (!data) return <p className={error ? 'details notice error' : 'details'} role={error ? 'alert' : 'status'}>{error || '正在读取角色…'}</p>;
  const { character, inventory, rewards, ledger } = data;
  const sources = { battle: '战斗', trade: '交易', grant: '运营补发', loot: '探索拾取', farm: '农场收获', tournament: '赛事奖励', purchase: '平台购买' };

  async function nextPage() {
    setPaging(true);
    setError('');
    const before = ledger.at(-1).id;
    try {
      const rows = await api(`${path}/ledger?before=${encoded(before)}`);
      if (rows.length === 0) setOlder(false);
      else setData((current) => current.ledger.at(-1)?.id === before ?
        { ...current, ledger: [...current.ledger, ...rows] } : current);
    } catch (failure) { setError(failure.message); }
    finally { setPaging(false); }
  }

  function requestGrant(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const gold = Number(fields.get('gold'));
    const quantity = Number(fields.get('quantity'));
    const key = String(fields.get('item')).trim();
    const reason = String(fields.get('reason')).trim();
    const requestKey = String(fields.get('request')).trim();
    if ((!gold && !quantity) || Boolean(key) !== Boolean(quantity) || !reason) {
      setError('请输入补发数量和原因。填写物品时，请同时指定物品键和数量。');
      return;
    }
    setError('');
    const items = quantity ? `，${key} × ${quantity}` : '';
    action({ title: '补发资产', target: `${character.name} · ${gold} 金币${items} · ${reason}`,
      path: `${path}/grants`, method: 'POST', body: { gold, item: { key, quantity }, reason }, requestKey,
      onSuccess: (receipt) => `补发已入账。收据 ${receipt.id}` });
  }

  return <div className="details character-assets">
    {error && <p className="notice error" role="alert">{error}</p>}
    <dl className="key-values"><div><dt>角色 ID</dt><dd className="mono identifier">{id}</dd></div>
      <div><dt>模板</dt><dd>{character.template}</dd></div><div><dt>存档修订</dt><dd>{character.revision}</dd></div>
      <div><dt>保存时间</dt><dd>{formatTime(character.updated_at)}</dd></div><div><dt>金币</dt><dd>{inventory.gold}</dd></div></dl>
    <details><summary>存档内容</summary><pre>{JSON.stringify(character.save, null, 2)}</pre></details>
    <section><h3>背包</h3><Table headers={['物品键', '数量']} rows={inventory.items.map((item) =>
      <tr key={item.key}><td>{item.key}</td><td>{item.quantity}</td></tr>)} /></section>
    <section><h3>资产流水</h3><Table headers={['时间', '来源', '金币变动', '物品变动', '收据与说明']}
      rows={ledger.map((entry) => <tr key={entry.id}><td>{formatTime(entry.at)}</td><td>{sources[entry.source]}</td>
        <td>{entry.gold_delta}</td><td>{entry.item.key ? `${entry.item.key} × ${entry.item.quantity}` : '—'}</td>
        <td><span className="mono identifier">{entry.receipt_id}</span>
          {entry.request_key && <small>工单号 {entry.request_key}</small>}{entry.reason && <small>{entry.reason}</small>}</td></tr>)} />
      {ledger.length >= 50 && older && <button className="secondary" disabled={paging} onClick={nextPage}>加载更早流水</button>}</section>
    <details><summary>战斗奖励收据（最近 50 笔）</summary>
      <Table headers={['时间', '玩法', '收据', '金币', '物品']} rows={rewards.map((reward) =>
        <tr key={reward.result_id}><td>{formatTime(reward.at)}</td><td>{reward.mode}</td>
          <td className="mono identifier">{reward.result_id}</td><td>{reward.gold}</td><td>{reward.item.key} × {reward.item.quantity}</td></tr>)} /></details>
    {canGrant && <section><h3>补发资产</h3><form className="inline-form" onSubmit={requestGrant}>
      <label>工单号<input name="request" pattern="[A-Za-z0-9_.\-]+" maxLength="64" required /></label>
      <label>金币<input name="gold" type="number" min="0" max="1000000" defaultValue="0" required /></label>
      <label>物品键<input name="item" pattern="[A-Za-z0-9_.\-]+" maxLength="64" /></label>
      <label>物品数量<input name="quantity" type="number" min="0" max="1000000" defaultValue="0" required /></label>
      <label>原因<input name="reason" maxLength="128" required /></label><button className="primary">核对补发</button>
    </form></section>}
  </div>;
}

function Seasons({ seasons, modes, mode, setMode, writable, action }) {
  return <><Card title="赛季列表" action={<select value={mode} onChange={(event) => setMode(event.target.value)} aria-label="玩法">
    {modes.map((item) => <option key={item.key} value={item.key}>{item.key}</option>)}</select>}>
    <Table headers={['名称', '开始时间', '结束时间', '状态']} rows={seasons.map((season) => {
      const previous = Date.parse(season.ends_at) <= Date.now();
      const future = Date.parse(season.starts_at) > Date.now();
      return <tr key={season.id}><td><b>{season.name}</b></td><td>{formatTime(season.starts_at)}</td><td>{formatTime(season.ends_at)}</td>
        <td><Badge tone={previous ? 'neutral' : future ? 'amber' : 'green'}>{previous ? '已结束' : future ? '待开始' : '进行中'}</Badge></td></tr>;
    })} />
  </Card>{writable && <Card title="创建赛季"><form className="season-form" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const name = String(fields.get('name')).trim();
    action({ title: '创建赛季', target: name, path: '/v1/admin/seasons', method: 'POST', body: {
      mode, name, starts_at: new Date(String(fields.get('starts'))).toISOString(), ends_at: new Date(String(fields.get('ends'))).toISOString(),
    } });
  }}><label>赛季名称<input name="name" maxLength="32" required /></label><label>开始时间<input name="starts" type="datetime-local" required /></label>
    <label>结束时间<input name="ends" type="datetime-local" required /></label><button className="primary">创建赛季</button></form></Card>}</>;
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

function ConfigReleases({ releases, definitions, writable, action }) {
  return <><Card title="业务配置版本"><Table headers={['配置键', '版本', '生效时间', '玩家比例', '内容']} rows={releases.map((release) =>
    <tr key={release.id}><td>{release.key}</td><td className="mono">{release.id}</td><td>{formatTime(release.effective_at)}</td>
      <td>{release.rollout_percent}%</td><td className="message-body">{release.reset ? '恢复默认' : JSON.stringify(release.value)}</td></tr>)} /></Card>
    <Card title={writable ? '发布业务配置' : '已注册业务配置'}>
      <ConfigReleaseEditor definitions={definitions} writable={writable} action={action} />
    </Card></>;
}

function useNodeView(api, path, interval = 0) {
  const [nodes, setNodes] = useState([]);
  const [selected, setSelected] = useState('');
  const [report, setReport] = useState(null);
  const [error, setError] = useState('');
  const [refresh, setRefresh] = useState(0);

  useEffect(() => {
    let active = true;
    let timer;
    setReport(null);
    setError('');
    const query = selected ? `?node=${encoded(selected)}` : '';
    async function load() {
      try {
        const [hosts, snapshot] = await Promise.all([api(`${path}/nodes`), api(`${path}${query}`)]);
        if (!active) return;
        setNodes(hosts);
        setReport(snapshot);
        setError('');
      } catch (failure) { if (active) setError(failure.message); }
      finally { if (active && interval) timer = setTimeout(load, interval); }
    }
    load();
    return () => { active = false; clearTimeout(timer); };
  }, [api, path, interval, selected, refresh]);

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

function HostResources({ api, canPlace, action, refreshKey }) {
  const view = useNodeView(api, '/v1/admin/host/resources', 2500);
  const { report, error } = view;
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
  <HostPlacement api={api} writable={canPlace} action={action} refreshKey={refreshKey} /></>;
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
  </Card>{network && <Card title="玩法启动预算"><Table headers={['玩法', '模拟 Hz', '移动 Hz', '快照 Hz', '玩家 / 实体上限', '回溯 tick', '录制']}
    rows={report.modes.map((mode) => <tr key={mode.key}><td>{mode.key}</td><td>{mode.simulation_hz}</td>
      <td>{Number(mode.move_hz.toFixed(2))}</td><td>{Number(mode.snapshot_hz.toFixed(2))}</td><td>{mode.max_players} / {mode.max_actors}</td>
      <td>{mode.rewind_ticks}</td><td>{mode.recording ? '启用' : '关闭'}</td></tr>)} /></Card>}</>;
}

const tournamentSeriesPath = '/v1/admin/tournaments/series';

function TournamentLimitFields() {
  return <><label>报名人数上限<input name="max_entrants" type="number" min="0" max="4294967295" defaultValue="0" /></label>
    <label>每角色计分次数<input name="max_attempts" type="number" min="0" max="4294967295" defaultValue="0" /></label>
    <small>填 0 表示不限</small></>;
}

function tournamentLimits(fields) {
  return { max_entrants: Number(fields.get('max_entrants')), max_attempts: Number(fields.get('max_attempts')) };
}

function TournamentAttemptGrant({ tournaments, action }) {
  const now = Date.now();
  const eligible = tournaments.filter((item) => item.max_attempts > 0 && !item.settled_at &&
    Date.parse(item.starts_at) <= now && Date.parse(item.ends_at) > now);
  if (eligible.length === 0) return null;
  return <Card title="补充赛事计分次数"><form className="season-form" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const character_id = String(fields.get('character_id')).trim();
    action({ title: '补充赛事计分次数', target: character_id,
      path: `/v1/admin/tournaments/${encoded(fields.get('instance'))}/attempts`, method: 'POST',
      body: { character_id, request_id: crypto.randomUUID(), amount: Number(fields.get('amount')) },
      onSuccess: (receipt) => `已使用 ${receipt.attempts_used} 次，有效上限 ${receipt.max_attempts} 次。` });
  }}><label>赛事实例<select name="instance">{eligible.map((item) =>
    <option key={item.id} value={item.id}>{item.name} · {formatTime(item.starts_at)}</option>)}</select></label>
    <label>角色 ID<input name="character_id" maxLength="64" required /></label>
    <label>补充次数<input name="amount" type="number" min="1" max="4294967295" required /></label>
    <button className="secondary">补充次数</button>
  </form></Card>;
}

function TournamentSeries({ series, modes, writable, action, api }) {
  const [schedule, setSchedule] = useState('fixed');
  const [selected, setSelected] = useState('');
  const [history, setHistory] = useState(null);
  const [historyError, setHistoryError] = useState('');
  const [loadingOlder, setLoadingOlder] = useState(false);
  const instancesPath = `${tournamentSeriesPath}/${encoded(selected)}/instances`;

  useEffect(() => {
    if (!selected) return;
    let active = true;
    setHistory(null);
    setHistoryError('');
    api(instancesPath).then((page) => { if (active) setHistory(page); })
      .catch((failure) => { if (active) setHistoryError(failure.message); });
    return () => { active = false; };
  }, [api, selected, instancesPath]);

  async function older() {
    if (loadingOlder || !history?.next_before) return;
    setLoadingOlder(true);
    setHistoryError('');
    try {
      const page = await api(`${instancesPath}?before=${encoded(history.next_before)}`);
      setHistory((previous) => previous?.series.key === page.series.key ?
        { ...page, instances: [...previous.instances, ...page.instances] } : previous);
    } catch (failure) { setHistoryError(failure.message); }
    finally { setLoadingOlder(false); }
  }
  function create(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const key = String(fields.get('key')).trim();
    const end = String(fields.get('ends_at'));
    const item = String(fields.get('item')).trim();
    action({ title: '创建周期赛事', target: key, path: tournamentSeriesPath, method: 'POST', body: {
      key, name: String(fields.get('name')).trim(), mode: fields.get('mode'), starts_at: new Date(String(fields.get('starts_at'))).toISOString(),
      ends_at: end ? new Date(end).toISOString() : undefined, duration_seconds: Number(fields.get('duration_seconds')),
      reset_seconds: schedule === 'fixed' ? Number(fields.get('reset_seconds')) : undefined,
      reset_offset_seconds: schedule === 'fixed' ? Number(fields.get('offset')) : undefined,
      reset_cron: schedule === 'calendar' ? String(fields.get('reset_cron')).trim() : undefined,
      reward_gold: Number(fields.get('gold')), reward_item: item ? { key: item, quantity: Number(fields.get('quantity')) } : undefined,
      ...tournamentLimits(fields),
    } });
  }

  return <><Card title="周期赛事"><Table headers={['系列', '玩法', '首期开始', '周期', '每期时长', '每期报名上限', '每角色次数', '计划结束', '各期']} rows={series.map((item) =>
    <tr key={item.id}><td><b>{item.name}</b><small>{item.key}</small></td><td>{item.mode}</td><td>{formatTime(item.starts_at)}</td>
      <td>{item.reset_cron || `${item.reset_seconds} 秒`}{item.reset_offset_seconds > 0 && <small>UTC 偏移 {item.reset_offset_seconds} 秒</small>}</td>
      <td>{item.duration_seconds} 秒</td><td>{item.max_entrants || '不限'}</td><td>{item.max_attempts || '不限'}</td><td>{formatTime(item.ends_at)}</td>
      <td><button className="secondary" onClick={() => setSelected(item.key)}>查看赛事</button></td></tr>)} /></Card>
    {selected && <Card title={`${history?.series.name || selected}的各期赛事`} action={<button className="secondary" onClick={() => setSelected('')}>关闭</button>}>
      {historyError && <p className="details notice error" role="alert">{historyError}</p>}
      {history ? <Table headers={['开始', '结束', '结算', '优胜角色']} rows={history.instances.map((item) =>
        <tr key={item.id}><td>{formatTime(item.starts_at)}</td><td>{formatTime(item.ends_at)}</td>
          <td>{item.settled_at ? formatTime(item.settled_at) : '待结算'}</td><td className="mono">{item.winner || '—'}</td></tr>)} /> :
        !historyError && <p className="details" role="status">正在读取各期赛事…</p>}
      {history?.next_before && <div className="details"><button className="secondary" disabled={loadingOlder} onClick={older}>加载更早的赛事</button></div>}
    </Card>}
    {writable && modes.length > 0 && <Card title="创建周期赛事"><form className="season-form" onSubmit={create}>
      <label>系列键<input name="key" maxLength="48" pattern="[A-Za-z0-9_.\u002d]+" required /></label>
      <label>名称<input name="name" maxLength="32" required /></label>
      <label>玩法<select name="mode">{modes.map((mode) => <option key={mode.key} value={mode.key}>{mode.name || mode.key}</option>)}</select></label>
      <label>首期开始<input name="starts_at" type="datetime-local" required /></label>
      <label>计划结束<input name="ends_at" type="datetime-local" /></label>
      <label>每期秒数<input name="duration_seconds" type="number" min="1" required /></label>
      <label>周期规则<select value={schedule} onChange={(event) => setSchedule(event.target.value)}><option value="fixed">固定间隔</option>
        <option value="calendar">UTC 日历</option></select></label>
      {schedule === 'fixed' ? <><label>周期秒数<input name="reset_seconds" type="number" min="1" required /></label>
        <label>UTC 对齐偏移（秒）<input name="offset" type="number" min="0" defaultValue="0" required /></label></> :
        <label>UTC cron<input name="reset_cron" maxLength="128" placeholder="0 0 1 * *" required /></label>}
      <label>冠军金币<input name="gold" type="number" min="0" max="1000000" defaultValue="100" required /></label>
      <label>冠军物品键<input name="item" maxLength="64" /></label>
      <label>物品数量<input name="quantity" type="number" min="1" max="1000000" defaultValue="1" /></label>
      <TournamentLimitFields />
      <button className="primary">创建周期赛事</button>
    </form></Card>}</>;
}

function Tournaments({ tournaments, series, modes, writable, action, api }) {
  const ranked = modes.filter((mode) => mode.ranked);
  return <><Card title="赛事安排"><Table headers={['赛事', '玩法', '开赛时间', '结束时间', '报名', '每角色次数', '结算', '优胜角色']} rows={tournaments.map((tournament) =>
    <tr key={tournament.id}><td>{tournament.name}{tournament.series_id && <small>{series.find((item) => item.id === tournament.series_id)?.key || '周期赛事'}</small>}</td><td>{tournament.mode}</td><td>{formatTime(tournament.starts_at)}</td>
      <td>{formatTime(tournament.ends_at)}</td><td>{tournament.entrant_count} / {tournament.max_entrants || '不限'}</td>
      <td>{tournament.max_attempts || '不限'}</td><td>{tournament.settled_at ? formatTime(tournament.settled_at) : '待结算'}</td>
      <td className="mono">{tournament.winner || '—'}</td></tr>)} /></Card>
    {writable && ranked.length > 0 && <Card title="创建赛事"><form className="season-form" onSubmit={(event) => {
      event.preventDefault();
      const fields = new FormData(event.currentTarget);
      const name = String(fields.get('name')).trim();
      action({ title: '创建赛事', target: name, path: '/v1/admin/tournaments', method: 'POST', body: {
        mode: String(fields.get('mode')), name, reward_gold: Number(fields.get('gold')),
        starts_at: new Date(String(fields.get('start'))).toISOString(), ends_at: new Date(String(fields.get('end'))).toISOString(),
        ...tournamentLimits(fields),
      } });
    }}><label>玩法<select name="mode">{ranked.map((mode) => <option key={mode.key} value={mode.key}>{mode.name || mode.key}</option>)}</select></label>
      <label>名称<input name="name" maxLength="32" required /></label><label>开始<input name="start" type="datetime-local" required /></label>
      <label>结束<input name="end" type="datetime-local" required /></label>
      <label>冠军金币<input name="gold" type="number" min="1" max="1000000" defaultValue="100" required /></label>
      <TournamentLimitFields />
      <button className="primary">创建赛事</button></form></Card>}
    <TournamentSeries series={series} modes={ranked} writable={writable} action={action} api={api} />
    {writable && <TournamentAttemptGrant tournaments={tournaments} action={action} />}</>;
}

function Audit({ events, older, open }) {
  const actions = { ban: '封禁账号', remove_ban: '解除封禁', change_role: '更改权限', kick: '移除席位', close_room: '关闭房间',
    room_admission: '调整房间准入', drain_node: '排空节点', remove_chat_batch: '移除聊天消息', purge_chat_range: '按时间清理聊天消息',
    create_season: '创建赛季', grant_assets: '补发资产',
    publish_config: '发布业务配置', set_runtime_setting: '更新运行设置', create_tournament: '创建赛事',
    write_storage_object: '写入存档', delete_storage_object: '删除存档',
    publish_announcement: '发布公告', delete_notification: '删除玩家通知',
    create_scoreboard: '创建普通榜', delete_scoreboard: '下架普通榜', correct_scoreboard_entry: '修正普通榜成绩',
    delete_scoreboard_entry: '移除榜单记录', correct_tournament_rank: '修正赛事胜场', disqualify_tournament_entry: '取消参赛资格',
    update_guild: '编辑公会资料', add_guild_members: '添加公会成员', update_guild_member: '修改公会成员角色',
    remove_guild_member: '移除公会成员', transfer_guild_owner: '转让会长', disband_guild: '强制解散公会',
    submit_guild_application: '代为提交入会申请', decide_guild_application: '处理入会申请',
    submit_guild_applications: '批量代为提交入会申请', decide_guild_applications: '批量处理入会申请',
    ban_guild_members: '封禁公会账号', unban_guild_member: '解除公会封禁' };
  return <Card title="操作记录" action={events.length > 0 && <button className="secondary" onClick={older}>加载更早</button>}>
    <Table headers={['时间', '操作者', '操作', '目标', '结果', '详情']} rows={events.map((event) => <tr key={event.id}>
      <td>{formatTime(event.created_at)}</td><td>{event.actor}</td><td>{actions[event.action] || event.action}</td>
      <td><span className="mono identifier">{event.target}</span></td><td><Badge tone={event.outcome === 'success' ? 'green' : event.outcome === 'failed' ? 'red' : 'amber'}>
        {({ success: '成功', failed: '失败', pending: '待确认' })[event.outcome] || event.outcome}</Badge></td>
      <td><button className="secondary" onClick={() => open(event)}>查看</button></td></tr>)} />
  </Card>;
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
  'chat.read': '查看聊天历史', 'chat.delete': '移除聊天消息', 'chat.private': '审核指定私聊', 'chat.purge': '按时间清理聊天消息',
  'storage.read': '读取玩家存档', 'storage.write': '写入玩家存档', 'storage.delete': '删除玩家存档',
  'announcements.read': '查看运营公告', 'announcements.send': '发布运营公告',
  'notifications.read': '查看玩家通知', 'notifications.delete': '删除玩家通知',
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

function Console({ session, logout, api }) {
  const [selectedTab, setTab] = useState('overview');
  const [permissions, setPermissions] = useState([]);
  const [accessLoaded, setAccessLoaded] = useState(false);
  const [templatePage, setTemplatePage] = useState({ templates: [], rules: [] });
  const [staff, setStaff] = useState({ staff: [] });
  const [invitations, setInvitations] = useState({ invitations: [] });
  const [dashboard, setDashboard] = useState(null);
  const [nodes, setNodes] = useState([]);
  const [node, setNode] = useState('');
  const [people, setPeople] = useState([]);
  const [events, setEvents] = useState([]);
  const [seasons, setSeasons] = useState([]);
  const [releases, setReleases] = useState([]);
  const [configDefinitions, setConfigDefinitions] = useState([]);
  const [runtimeSettings, setRuntimeSettings] = useState({});
  const [tournaments, setTournaments] = useState([]);
  const [tournamentSeries, setTournamentSeries] = useState([]);
  const [modes, setModes] = useState([]);
  const [query, setQuery] = useState('');
  const [mode, setMode] = useState('arena');
  const [notice, setNotice] = useState(null);
  const [confirmation, setConfirmation] = useState(null);
  const [confirmationError, setConfirmationError] = useState('');
  const [assetRefresh, setAssetRefresh] = useState(0);
  const [details, setDetails] = useState(null);
  const [operatorCode, setOperatorCode] = useState(null);
  const [busy, setBusy] = useState(false);
  const dashboardRequest = useRef(0);
  const level = roleLevel[session.role] ?? 0;
  const can = (key) => permissions.includes(key);
  const tab = allowedTab(selectedTab, permissions);
  const dashboardPath = node ? `/v1/admin/dashboard?node=${encoded(node)}` : '/v1/admin/dashboard';

  async function refreshDashboard() {
    const request = ++dashboardRequest.current;
    const hosts = await api('/v1/admin/nodes');
    if (request !== dashboardRequest.current) return;
    setNodes(hosts);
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
    try {
      const profile = await api('/v1/admin/access');
      setPermissions(profile.permissions);
      setAccessLoaded(true);
      const granted = (key) => profile.permissions.includes(key);
      if (granted('rooms.read')) await refreshDashboard();
      else {
        dashboardRequest.current++;
        setDashboard(null);
        setNodes([]);
      }
      if (overviewOnly) return;
      const active = allowedTab(selectedTab, profile.permissions);
      if (active === 'accounts') setPeople(await api(`/v1/admin/accounts?search=${encoded(query)}`));
      if (active === 'seasons' || active === 'tournaments') setModes(await api('/v1/admin/modes'));
      if (active === 'seasons') setSeasons(await api(`/v1/admin/seasons/${encoded(mode)}`));
      if (active === 'configs') {
        const [releases, definitions, settings] = await Promise.all([
          granted('configs.read') ? api('/v1/admin/configs') : [],
          granted('configs.read') ? api('/v1/admin/config-definitions') : [],
          granted('runtime.read') ? api('/v1/admin/runtime-settings') : {},
        ]);
        setReleases(releases);
        setConfigDefinitions(definitions);
        setRuntimeSettings(settings);
      }
      if (active === 'tournaments') {
        const [instances, series] = await Promise.all([api('/v1/admin/tournaments'), api(tournamentSeriesPath)]);
        setTournaments(instances);
        setTournamentSeries(series);
      }
      if (active === 'audit') setEvents(await api('/v1/admin/audit'));
      if (active === 'acl' || active === 'staff' || active === 'accounts' && granted('acl.manage')) setTemplatePage(await api(templatesPath));
      if (active === 'staff') {
        const [members, pending] = await Promise.all([api(staffPath), api(invitationPath)]);
        setStaff(members);
        setInvitations(pending);
      }
    } catch (error) { setNotice({ error: true, text: error.message }); }
  }

  useEffect(() => {
    refresh();
    const interval = setInterval(() => refresh(true), 5500);
    return () => clearInterval(interval);
  }, [selectedTab, tab, query, mode, dashboardPath, api]);

  async function confirm() {
    if (!confirmation || busy) return;
    setBusy(true);
    setConfirmationError('');
    try {
      const receipt = await api(confirmation.path, {
        method: confirmation.method, body: confirmation.body, rawBody: confirmation.rawBody, requestKey: confirmation.requestKey,
      });
      if (confirmation.showResetCode) setOperatorCode({ ...receipt, title: '运营密码重置码' });
      if (confirmation.showInvitationCode) setOperatorCode({
        code: receipt.code, expires_at: receipt.invitation.expires_at, username: receipt.invitation.username, title: '运营邀请码',
      });
      setNotice({ text: confirmation.onSuccess ? confirmation.onSuccess(receipt) : `${confirmation.title}成功。` });
      if (confirmation.requestKey) setAssetRefresh((value) => value + 1);
      setConfirmation(null);
      await refresh();
    } catch (error) {
      if (confirmation.onError?.(error)) setConfirmation(null);
      else setConfirmationError(error.message);
    } finally { setBusy(false); }
  }

  function openConfirmation(value) {
    setConfirmationError('');
    setConfirmation(value);
  }

  async function older() {
    if (events.length === 0) return;
    try {
      const extra = await api(`/v1/admin/audit?before=${events.at(-1).id}`);
      if (extra.length) setEvents((current) => [...current, ...extra]);
      else setNotice({ text: '已显示全部操作记录。' });
    } catch (error) { setNotice({ error: true, text: error.message }); }
  }

  async function moreTemplates() {
    try {
      const extra = await api(`${templatesPath}?after=${encoded(templatePage.next)}`);
      setTemplatePage(({ templates }) => ({ ...extra, templates: [...templates, ...extra.templates] }));
    } catch (error) { setNotice({ error: true, text: error.message }); }
  }

  async function moreStaff(kind) {
    try {
      const pending = kind === 'invitations';
      const page = pending ? invitations : staff;
      const extra = await api(`${pending ? invitationPath : staffPath}?after=${encoded(page.next)}`);
      const update = pending ? setInvitations : setStaff;
      update((current) => ({ ...extra, [kind]: [...current[kind], ...extra[kind]] }));
    } catch (error) { setNotice({ error: true, text: error.message }); }
  }

  return <div className="console">
    <aside className="sidebar"><Brand /><nav aria-label="运营台导航">{navigation.filter(([, , , grants]) => grants.some(can))
      .map(([key, title, Icon]) => <button key={key} aria-current={tab === key ? 'page' : undefined} onClick={() => setTab(key)}><Icon size={19} />{title}</button>)}</nav>
      <div className="sidebar-foot"><div className="avatar">{Array.from(session.display_name)[0] || 'A'}</div><div><b>{session.display_name}</b><span>{roleName[session.role]}</span></div>
        <button className="icon-button logout" aria-label="退出运营账号" onClick={() => logout().catch(() => {})}><LogOut size={18} /></button></div>
    </aside>
    <main className="mainpane"><header className="topbar"><div><h1>{navigation.find(([key]) => key === tab)?.[1] || '运营台'}</h1>
      {can('rooms.read') && <Badge tone={dashboard?.draining ? 'amber' : dashboard ? 'green' : 'neutral'}>{dashboard?.draining ? '节点排空' : dashboard ? '节点运行中' : '连接待确认'}</Badge>}</div>
      <div className="button-row">{nodes.length > 1 && <select aria-label="切换节点" value={node || dashboard?.node.id || ''}
        onChange={(event) => selectNode(event.target.value)}>
        {nodes.map((host) => <option key={host.id} value={host.id}>{nodeOptionLabel(host)}</option>)}
      </select>}<button className="secondary" onClick={() => { refresh(); setAssetRefresh((value) => value + 1); }}><RefreshCw size={16} />刷新</button>
        {can('nodes.drain') && dashboard && !dashboard.draining && <button className="secondary" onClick={() => openConfirmation({ title: '排空节点',
          target: `${nodeOptionLabel(dashboard.node)}。${nodeDrainEffect[dashboard.node.role]}`,
          path: `/v1/admin/node/drain?node=${encoded(dashboard.node.id)}`, method: 'POST' })}>排空节点</button>}</div></header>
      <div className="content">
        {notice && <div className={`notice ${notice.error ? 'error' : 'success'}`} role={notice.error ? 'alert' : 'status'}>
          {notice.error ? <CircleAlert size={18} /> : <ShieldCheck size={18} />}{notice.text}<button className="icon-button" onClick={() => setNotice(null)} aria-label="关闭提示"><X size={16} /></button>
        </div>}
        {tab === 'overview' && <Overview data={dashboard} openRooms={() => setTab('rooms')} />}
        {tab === 'rooms' && <RoomDirectory data={dashboard} can={can} action={openConfirmation} api={api} />}
        {tab === 'accounts' && <AccountDirectory people={people} setQuery={setQuery} level={level} ownId={session.id} can={can} templates={templatePage.templates}
          action={openConfirmation} api={api} assetRefresh={assetRefresh} />}
        {tab === 'chat' && <ChatReview key={String(can('chat.private'))} api={api} canDelete={can('chat.delete')}
          canReadPrivate={can('chat.private')} canPurge={can('chat.purge')} action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'guilds' && <OperatorGuilds api={api} refreshKey={assetRefresh} action={openConfirmation}
          canWrite={can('guilds.write')} canDelete={can('guilds.delete')} canExport={can('guilds.export')} />}
        {tab === 'announcements' && <AnnouncementsPanel api={api} writable={can('announcements.send')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'notifications' && <NotificationsPanel api={api} deletable={can('notifications.delete')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'seasons' && <Seasons seasons={seasons} modes={modes} mode={mode} setMode={setMode} writable={can('seasons.write')} action={openConfirmation} />}
        {tab === 'configs' && <>
          {can('runtime.read') && <RuntimeSettings settings={runtimeSettings} writable={can('runtime.write')} action={openConfirmation}
            openRooms={can('rooms.read') ? () => setTab('rooms') : null} />}
          {can('configs.read') && <ConfigReleases releases={releases} definitions={configDefinitions} writable={can('configs.write')} action={openConfirmation} />}
        </>}
        {tab === 'tournaments' && <Tournaments tournaments={tournaments} series={tournamentSeries} modes={modes} writable={can('tournaments.write')}
          action={openConfirmation} api={api} />}
        {tab === 'rankings' && <OperatorRankings api={api} writable={can('rankings.write')} deletable={can('rankings.delete')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'host-config' && <HostConfig api={api} />}
        {tab === 'storage' && <StoragePanel api={api} writable={can('storage.write')} deletable={can('storage.delete')}
          action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'host-resources' && <HostResources api={api} canPlace={can('nodes.placement')} action={openConfirmation} refreshKey={assetRefresh} />}
        {tab === 'audit' && <Audit events={events} older={older} open={setDetails} />}
        {tab === 'acl' && <AccessTemplates page={templatePage} action={openConfirmation} more={moreTemplates} />}
        {tab === 'staff' && <StaffPanel members={staff} invites={invitations} templates={templatePage.templates}
          action={openConfirmation} ownId={session.id} more={moreStaff} />}
        {accessLoaded && !tab && <p className="details">此账号暂无运营页面的访问权限。</p>}
      </div>
    </main>
    {(confirmation || details) && <Modal title={confirmation?.title || '操作详情'} close={() => { if (!busy) { setConfirmation(null); setDetails(null); } }}>
      {confirmation ? <><p>{confirmation.target}</p>{confirmation.requestKey && <p>工单号 {confirmation.requestKey}</p>}
        {confirmationError && <p className="notice error" role="alert">{confirmationError}</p>}
        <div className="modal-actions"><button className="secondary" disabled={busy} onClick={() => openConfirmation(null)}>取消</button>
        <button className={confirmation.destructive ? 'danger' : 'primary'} disabled={busy} onClick={confirm}>
          {busy ? '提交中…' : '确认'}</button></div></> : <pre>{JSON.stringify(details?.details ?? {}, null, 2)}</pre>}
    </Modal>}
    {operatorCode && <Modal title={operatorCode.title} close={() => setOperatorCode(null)}>
      <p>{operatorCode.username ? '通过私下渠道交付用户名和邀请码。' : '通过私下渠道交给账号持有人。'}此码将在 {formatTime(operatorCode.expires_at)} 过期。</p>
      {operatorCode.username && <label>受邀用户名<input readOnly value={operatorCode.username} onFocus={(event) => event.target.select()} /></label>}
      <label>一次性代码<input readOnly value={operatorCode.code} onFocus={(event) => event.target.select()} /></label>
    </Modal>}
  </div>;
}

function Modal({ title, close, children }) {
  const dialog = useRef(null);
  useEffect(() => {
    const element = dialog.current;
    element.showModal();
    return () => element.close();
  }, []);
  return <dialog ref={dialog} className="modal" aria-label={title} onCancel={(event) => { event.preventDefault(); close(); }}>
    <div className="card-heading"><h2>{title}</h2><button className="icon-button" onClick={close} aria-label="关闭对话框"><X size={20} /></button></div>
    <div className="modal-content">{children}</div></dialog>;
}

function App() {
  const operator = useOperatorSession();
  return operator.session ? <Console {...operator} /> : <Login {...operator} />;
}

createRoot(document.getElementById('root')).render(<App />);
