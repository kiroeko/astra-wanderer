import React, { useCallback, useState } from 'react';
import { GuildApplicationsPanel } from './GuildApplicationsPanel.jsx';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const guildsPath = '/v1/admin/guilds';
const accountPattern = '[A-Za-z0-9_.\\u002d]{1,64}';
const roles = { owner: '会长', officer: '干部', member: '成员' };
const timeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
const formatTime = (value) => timeFormat.format(new Date(value));
const openLabel = (open) => open ? '开放加入' : '申请或邀请';
const guildLabel = (guild) => guild.name + '（' + guild.id + '）';
const memberLabel = (member) => member.display_name + '（' + member.account_id + '）';

function Directory({ api, refreshKey, selected, choose }) {
  const [search, setSearch] = useState('');
  const pager = usePager();
  const page = usePage(api, queryPath(guildsPath, { search, after: pager.cursor }), refreshKey);
  return <Card title="公会目录">
    <form className="details guild-search" onSubmit={(event) => {
      event.preventDefault();
      const value = String(new FormData(event.currentTarget).get('search')).trim();
      setSearch(value);
      pager.reset();
      page.refresh();
    }}>
      <label>公会名称或 ID<input name="search" maxLength={128} /></label>
      <button className="secondary">查询公会</button>
    </form>
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={['公会', '加入方式', '人数', '操作']} empty="未找到公会" rows={page.data.guilds.map((guild) =>
        <tr key={guild.id} className={guild.id === selected ? 'selected' : undefined}>
          <td><b>{guild.name}</b><small className="mono identifier">{guild.id}</small></td>
          <td><Badge tone={guild.open ? 'green' : 'neutral'}>{openLabel(guild.open)}</Badge></td>
          <td>{guild.size} / {guild.max_members}</td>
          <td><button className="secondary" onClick={() => choose(guild.id)}>查看公会</button></td>
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} />
      </div>}
    </>}
  </Card>;
}

function AccountGuild({ api, refreshKey, choose }) {
  const [account, setAccount] = useState('');
  const path = account ? '/v1/admin/accounts/' + encodeURIComponent(account) + '/guild' : null;
  const page = usePage(api, path, refreshKey);
  return <Card title="按账号查公会">
    <form className="details guild-search" onSubmit={(event) => {
      event.preventDefault();
      setAccount(String(new FormData(event.currentTarget).get('account')).trim());
      page.refresh();
    }}>
      <label>账号 ID<input name="account" pattern={accountPattern} maxLength={64} required /></label>
      <button className="secondary">查询所属公会</button>
    </form>
    <PageStatus page={page} />
    {page.data && <div className="details">
      {page.data.guild ? <div className="button-row">
        <span>{page.data.guild.name}</span><Badge>{roles[page.data.member.role]}</Badge>
        <button className="secondary" onClick={() => choose(page.data.guild.id)}>打开所属公会</button>
      </div> : <p>该账号尚未加入公会。</p>}
    </div>}
  </Card>;
}

function membershipIDs(value) {
  const ids = [...new Set(String(value).trim().split(/[\s,，]+/).filter(Boolean))];
  if (!ids.length || ids.length > 64 || ids.some((id) => !/^[A-Za-z0-9_.-]{1,64}$/.test(id))) {
    throw new Error('请填写 1 至 64 个有效账号 ID，每行一个，也可用逗号分隔。');
  }
  return ids;
}

function profileChanges(form, guild) {
  const name = String(form.get('name')).trim();
  const description = String(form.get('description'));
  const metadata = String(form.get('metadata')).trim();
  if (!name || [...name].length > 32) throw new Error('公会名称需要 1 至 32 个字符。');
  if ([...description].length > 512) throw new Error('公会简介最多 512 个字符。');
  const candidates = { name, description, language: String(form.get('language')).trim(),
    avatar_url: String(form.get('avatar_url')).trim(), open: form.get('open') === 'true',
    max_members: Number(form.get('max_members')) };
  const patch = Object.fromEntries(Object.entries(candidates).filter(([key, value]) => guild[key] !== value));
  if (metadata === guild.metadataText && !Object.keys(patch).length) throw new Error('请修改要更新的字段。');
  if (metadata === guild.metadataText) return { patch };
  let data;
  try { data = JSON.parse(metadata); }
  catch { throw new Error('元数据需要有效的 JSON 对象。'); }
  if (data === null || typeof data !== 'object' || Array.isArray(data)) throw new Error('元数据需要有效的 JSON 对象。');
  if (new TextEncoder().encode(metadata).length > 4096) throw new Error('元数据最多 4096 字节。');
  return { patch, metadata };
}

function GuildProfileFields({ guild }) {
  return <>
    <div className="guild-fields">
      <label>公会名称<input name="name" defaultValue={guild.name} maxLength={64} required autoFocus /></label>
      <label><span id="guild-open-label">加入方式</span><select name="open" aria-labelledby="guild-open-label" defaultValue={String(guild.open)}>
        <option value="true">开放加入</option><option value="false">申请或邀请</option>
      </select></label>
      <label>成员上限<input name="max_members" type="number" min={Math.max(1, guild.size)} max={64}
        step="1" defaultValue={guild.max_members} required /></label>
      <label>语言标签<input name="language" defaultValue={guild.language} maxLength={35}
        pattern="[A-Za-z]{1,8}(?:\u002d[A-Za-z0-9]{1,8})*" placeholder="如 zh-CN" /></label>
    </div>
    <label>头像地址<input name="avatar_url" type="url" maxLength={2048} defaultValue={guild.avatar_url} /></label>
    <label><span id="guild-description-label">公会简介</span><textarea aria-labelledby="guild-description-label"
      name="description" rows={3} maxLength={1024} defaultValue={guild.description} /></label>
    <label><span id="guild-metadata-label">元数据（JSON 对象）</span><textarea aria-labelledby="guild-metadata-label"
      name="metadata" rows={5} className="mono" defaultValue={guild.metadataText} required /></label>
  </>;
}

const operations = {
  profile: { title: '编辑公会资料', method: 'PATCH' },
  add: { title: '添加公会成员', method: 'POST' },
  role: { title: '修改成员角色', method: 'PATCH' },
  remove: { title: '移除公会成员', method: 'DELETE', effect: '该账号将失去公会成员身份及频道访问权限。' },
  owner: { title: '转让会长', method: 'POST', effect: '原会长将成为干部。' },
  disband: { title: '强制解散公会', method: 'DELETE', effect: '公会将解散，成员资格和待接受的邀请会失效。' },
};

function GuildEditor({ draft, action, close, changed, conflict }) {
  const [error, setError] = useState('');
  const { kind, guild, member } = draft;
  const { title, method, effect } = operations[kind];
  const destructive = method === 'DELETE' || kind === 'owner';
  const target = member ? guildLabel(guild) + ' · ' + memberLabel(member) : guildLabel(guild);
  function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    try {
      const reason = String(form.get('reason')).trim();
      if (!reason || [...reason].length > 160) throw new Error('操作原因需要 1 至 160 个字符。');
      let path = guildsPath + '/' + encodeURIComponent(guild.id);
      let body = { revision: guild.revision, reason };
      let rawBody;
      let summary = target;
      if (kind === 'profile') {
        const { patch, metadata } = profileChanges(form, guild);
        body = { ...body, ...patch };
        if (metadata !== undefined) rawBody = JSON.stringify(body).slice(0, -1) + ',"metadata":' + metadata + '}';
      }
      if (kind === 'add') {
        body.accounts = membershipIDs(form.get('accounts'));
        path += '/members';
        summary += '。将添加 ' + body.accounts.length + ' 个账号。';
      }
      if (kind === 'role' || kind === 'remove') {
        path += '/members/' + encodeURIComponent(member.account_id);
        if (kind === 'role') {
          body.role = form.get('role');
          if (body.role === member.role) throw new Error('请选择要调整到的角色。');
          summary += '。新角色为' + roles[body.role] + '。';
        }
      }
      if (kind === 'owner') {
        body.account_id = member.account_id;
        path += '/owner';
      }
      if (effect) summary += '。' + effect;
      setError('');
      action({
        title, target: summary, path, method, body, rawBody, destructive, requestKey: crypto.randomUUID(),
        onSuccess: (result) => {
          changed(kind);
          return kind === 'add' ? '已添加 ' + result.added + ' 名成员。' : title + '成功。';
        },
        onError: (failure) => {
          if (failure.status !== 404 && failure.status !== 409) return false;
          conflict();
          return true;
        },
      });
    } catch (failure) { setError(failure.message); }
  }
  return <Card title={title}><form className="details guild-editor" onSubmit={submit}>
    <p className="identifier">{target}</p>
    {kind === 'profile' && <GuildProfileFields guild={guild} />}
    {kind === 'add' && <label>成员账号 ID<textarea name="accounts" rows={4} maxLength={4200}
      placeholder="每行一个账号 ID，也可用逗号分隔" required autoFocus /></label>}
    {kind === 'role' && <label><span id="guild-member-role-label">成员角色</span><select name="role"
      aria-labelledby="guild-member-role-label" defaultValue={member.role}>
      <option value="member">成员</option><option value="officer">干部</option>
    </select></label>}
    <label>操作原因<input name="reason" maxLength={320} required autoFocus={destructive} /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row">
      <button className={destructive ? 'danger' : 'primary'}>提交操作</button>
      <button type="button" className="secondary" onClick={close}>取消</button>
    </div>
  </form></Card>;
}

function GuildDetail({ api, selected, canWrite, canDelete, canExport, action, refreshKey, close }) {
  const pager = usePager();
  const path = guildsPath + '/' + encodeURIComponent(selected);
  const readRoster = useCallback(async (target) => {
    const raw = await api(target, { responseType: 'text' });
    const data = JSON.parse(raw);
    const exact = typeof JSON.rawJSON === 'function' ?
      JSON.parse(raw, (_key, value, context) => typeof value === 'number' ? JSON.rawJSON(context.source) : value) : data;
    data.guild.metadataText = JSON.stringify(exact.guild.metadata, null, 2);
    return data;
  }, [api]);
  const page = usePage(readRoster, queryPath(path + '/members', { after: pager.cursor }), refreshKey);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState('');
  const [exporting, setExporting] = useState(false);
  const guild = page.data?.guild;
  const begin = (kind, member) => { setMessage(''); setDraft({ kind, guild, member }); };
  function changed(kind) {
    setDraft(null);
    if (kind === 'disband') close();
    else pager.reset();
  }
  async function exportGuild() {
    setExporting(true);
    setMessage('');
    try {
      const json = await api(path + '/export', { responseType: 'text' });
      const url = URL.createObjectURL(new Blob([json], { type: 'application/json' }));
      const link = document.createElement('a');
      link.href = url;
      link.download = 'guild-' + selected + '.json';
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (error) { setMessage(error.message); }
    finally { setExporting(false); }
  }
  return <>
    <Card title={guild ? guild.name : '公会资料'} action={<button className="secondary" onClick={close}>关闭详情</button>}>
      <PageStatus page={page} />
      {message && <div className="details"><p className="notice error" role="alert">{message}</p></div>}
      {guild && <div className="details guild-detail">
        <dl className="key-values">
          <div><dt>公会 ID</dt><dd className="mono identifier">{guild.id}</dd></div>
          <div><dt>会长账号 ID</dt><dd className="mono identifier">{guild.owner_id}</dd></div>
          <div><dt>加入方式</dt><dd>{openLabel(guild.open)}</dd></div>
          <div><dt>人数</dt><dd>{guild.size} / {guild.max_members}</dd></div>
          <div><dt>创建时间</dt><dd>{formatTime(guild.created_at)}</dd></div>
          {guild.language && <div><dt>语言</dt><dd>{guild.language}</dd></div>}
        </dl>
        {guild.avatar_url && <p className="identifier">头像地址 {guild.avatar_url}</p>}
        {guild.description && <p className="guild-description">{guild.description}</p>}
        {Object.keys(guild.metadata).length > 0 && <details className="guild-metadata"><summary>查看元数据</summary><pre className="storage-json">{guild.metadataText}</pre></details>}
        <div className="button-row">
          {canWrite && <button className="secondary" onClick={() => begin('profile')}>编辑公会资料</button>}
          {canExport && <button className="secondary" disabled={exporting} onClick={exportGuild}>{exporting ? '导出中…' : '导出公会'}</button>}
          {canDelete && <button className="danger" onClick={() => begin('disband')}>强制解散</button>}
        </div>
      </div>}
    </Card>
    {draft && (draft.kind === 'disband' ? canDelete : canWrite) && <GuildEditor
      key={draft.kind + ':' + (draft.member?.account_id || '')} draft={draft} action={action}
      close={() => setDraft(null)} changed={changed} conflict={() => {
        setDraft(null);
        setMessage('操作冲突。已重新读取公会，请核对最新资料和成员后再试。');
        pager.reset();
        page.refresh();
      }} />}
    {guild && <Card title="公会成员" action={canWrite && <button className="secondary" onClick={() => begin('add')}>添加成员</button>}>
      <Table headers={canWrite ? ['成员', '角色', '加入时间', '操作'] : ['成员', '角色', '加入时间']}
        rows={page.data.members.map((member) => <tr key={member.account_id}>
          <td><b>{member.display_name}</b><small className="mono identifier">{member.account_id}</small></td>
          <td><Badge tone={member.role === 'owner' ? 'amber' : 'neutral'}>{roles[member.role]}</Badge></td>
          <td>{formatTime(member.joined_at)}</td>
          {canWrite && <td>{member.role !== 'owner' && <div className="button-row guild-member-actions">
            <button className="secondary" onClick={() => begin('role', member)}>修改角色</button>
            <button className="secondary" onClick={() => begin('owner', member)}>转让会长</button>
            <button className="danger" onClick={() => begin('remove', member)}>移除成员</button>
          </div>}</td>}
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} label="下一页成员" previousLabel="上一页成员" />
      </div>}
    </Card>}
    {guild && <GuildApplicationsPanel guild={guild} api={api} action={action} canWrite={canWrite} refreshKey={refreshKey} />}
  </>;
}

export function OperatorGuilds({ api, refreshKey, action, canWrite, canDelete, canExport }) {
  const [selected, choose] = useState('');
  return <>
    <Directory api={api} refreshKey={refreshKey} selected={selected} choose={choose} />
    <AccountGuild api={api} refreshKey={refreshKey} choose={choose} />
    {selected && <GuildDetail key={selected} api={api} refreshKey={refreshKey} selected={selected}
      action={action} canWrite={canWrite} canDelete={canDelete} canExport={canExport} close={() => choose('')} />}
  </>;
}
