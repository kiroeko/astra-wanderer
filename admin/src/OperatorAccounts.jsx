import React, { useState } from 'react';
import { Search, X } from 'lucide-react';
import { AccountNotes } from './AccountNotes.jsx';
import { AccountRelations } from './AccountRelations.jsx';
import { CharacterAssets } from './AccountCharacters.jsx';
import { AccountDataActions, AccountDeletionTracker } from './AccountDataActions.jsx';
import { Badge, Card, formatTime, PageStatus, Pagination, queryPath, roleLevel, roleName, Table, usePage, usePager } from './OperatorUI.jsx';

const accountsPath = '/v1/admin/accounts';
const encoded = encodeURIComponent;
const isBanned = (account) => account.banned_until && Date.parse(account.banned_until) > Date.now();

function AccountStatus({ account }) {
  if (isBanned(account)) return <Badge tone="red">封禁</Badge>;
  return <Badge tone={account.online ? 'green' : 'neutral'}>{account.online ? '在线' : '离线'}</Badge>;
}

function AccountProfile({ account, level, ownId, can, templates, action, api, onDeletion }) {
  const path = `${accountsPath}/${encoded(account.id)}`;
  const banned = isBanned(account);
  const canManage = account.id !== ownId && level > (roleLevel[account.role] ?? 0);
  return <div className="details account-details">
    <span className="mono identifier">{account.id}</span>
    <AccountStatus account={account} />
    <dl className="key-values">
      {can('accounts.identity') && account.username && <div><dt>用户名</dt><dd>{account.username}</dd></div>}
      {account.guest && <div><dt>账号类型</dt><dd>游客</dd></div>}
      {can('accounts.identity') && account.email && <div><dt>邮箱</dt><dd>{account.email} · {account.email_verified ? '已验证' : '未验证'}</dd></div>}
      <div><dt>权限</dt><dd>{roleName[account.role] || account.role}</dd></div>
      <div><dt>创建时间</dt><dd>{formatTime(account.created_at)}</dd></div>
    </dl>
    {banned && <p className="notice error">封禁至 {formatTime(account.banned_until)}</p>}
    {canManage && can('accounts.ban') && (banned ? <button className="secondary" onClick={() => action({
      title: '解除封禁', target: account.display_name, path: `${path}/ban`, method: 'DELETE',
    })}>解除封禁</button> : <form className="inline-form" onSubmit={(event) => {
      event.preventDefault();
      const fields = new FormData(event.currentTarget);
      action({ title: '封禁账号', target: account.display_name, path: `${path}/ban`, method: 'POST',
        body: { minutes: Number(fields.get('minutes')), reason: String(fields.get('reason')).trim() } });
    }}>
      <label>时长（分钟）<input name="minutes" type="number" min="1" max="525600" defaultValue="60" required /></label>
      <label>原因<input name="reason" maxLength="150" required /></label><button className="danger">封禁账号</button>
    </form>)}
    {canManage && !account.guest && can('accounts.role') && <form className="inline-form" key={account.role} onSubmit={(event) => {
      event.preventDefault();
      const role = new FormData(event.currentTarget).get('role');
      action({ title: '更新账号权限', target: account.display_name, path: `${path}/role`, method: 'PATCH', body: { role } });
    }}>
      <label><span id="account-role-label">账号权限</span><select name="role" aria-labelledby="account-role-label" defaultValue={account.role}>
        <option value="player">玩家</option><option value="moderator">版主</option><option value="operator">运营</option>
      </select></label><button className="secondary">保存权限</button>
    </form>}
    {canManage && can('accounts.password') && roleLevel[account.role] >= 1 && <button className="secondary"
      onClick={() => action({ title: '签发运营密码重置码', target: `${account.display_name} 的运营会话将立即退出。`,
        path: `${path}/password-reset`, method: 'POST', showResetCode: true })}>签发运营密码重置码</button>}
    {canManage && can('acl.manage') && (roleLevel[account.role] >= 1 || account.acl_template) &&
      <form className="inline-form" key={account.acl_template ?? ''} onSubmit={(event) => {
        event.preventDefault();
        const template = String(new FormData(event.currentTarget).get('acl')).trim();
        action({ title: '更新权限模板', target: `${account.display_name} · ${template || '默认角色权限'}`,
          path: `${path}/access`, method: 'PATCH', body: { previous: account.acl_template ?? '', template } });
      }}>
        <label>模板键（留空恢复角色默认权限）<input name="acl" defaultValue={account.acl_template ?? ''} list="account-acl-options" maxLength="48" /></label>
        <datalist id="account-acl-options">{templates.map((item) => <option key={item.key} value={item.key}>{item.name}</option>)}</datalist>
        <button className="secondary">应用模板</button>
      </form>}
    {account.role === 'player' && account.id !== ownId && <AccountDataActions account={account} path={path} api={api}
      action={action} canExport={can('accounts.export')} canDelete={can('accounts.delete')} onDeletion={onDeletion} />}
  </div>;
}

function AccountCharacters({ account, characters, api, canGrant, action, refreshKey }) {
  const [preferred, setPreferred] = useState('');
  if (!characters) return null;
  const selected = characters.find((character) => character.id === preferred)?.id ?? characters[0]?.id;
  return <Card title={`${account.display_name} 的角色`} action={selected &&
    <select value={selected} onChange={(event) => setPreferred(event.target.value)} aria-label="选择角色">
      {characters.map((character) => <option key={character.id} value={character.id}>{character.name}</option>)}
    </select>}>
    {selected ? <CharacterAssets key={selected} id={selected} api={api} canGrant={canGrant} action={action} refresh={refreshKey} /> :
      <p className="details">暂无角色。</p>}
  </Card>;
}

export function AccountDirectory({ level, ownId, can, templates, action, api, refreshKey, deletionTracking, setDeletionTracking }) {
  const [selected, setSelected] = useState(null);
  const [search, setSearch] = useState('');
  const [profileRefresh, setProfileRefresh] = useState(0);
  const pager = usePager();
  const showIdentity = can('accounts.identity');
  const showCharacters = can('characters.read');
  const showACL = can('acl.manage');
  const canDelete = can('accounts.delete');
  const revision = `${refreshKey}/${profileRefresh}`;
  const directory = usePage(api, queryPath(accountsPath, { search, after: pager.cursor }), revision);
  const path = selected ? `${accountsPath}/${encoded(selected.id)}` : null;
  const detail = usePage(api, path, `${revision}/${showIdentity}/${showCharacters}/${showACL}`);
  const account = detail.data?.account;
  const profileAction = (request) => action({ ...request, onSuccess: (receipt) => {
    setProfileRefresh((current) => current + 1);
    return request.onSuccess ? request.onSuccess(receipt) : `${request.title}成功。`;
  } });
  function trackDeletion(id, receipt) {
    setSelected((current) => current?.id === id ? null : current);
    setDeletionTracking({ id, receipt });
  }

  return <>
    {canDelete && deletionTracking && <AccountDeletionTracker api={api} accountsPath={accountsPath} tracking={deletionTracking}
      onTrack={setDeletionTracking} onClose={() => setDeletionTracking(null)} />}
    <div className={selected ? 'split' : undefined}>
    <Card title="账号列表" action={canDelete && !deletionTracking && <button className="secondary"
      onClick={() => setDeletionTracking({})}>注销进度</button>}>
      <form className="details account-search" onSubmit={(event) => {
        event.preventDefault();
        setSearch(String(new FormData(event.currentTarget).get('search')).trim());
        pager.reset();
        directory.refresh();
      }}>
        <label>{showIdentity ? '昵称、用户名、邮箱或 ID' : '昵称或 ID'}
          <input name="search" aria-label="搜索账号" maxLength={254} autoComplete="off" />
        </label>
        <button className="secondary"><Search size={16} />搜索</button>
      </form>
      <PageStatus page={directory} />
      {directory.data && <>
        <Table headers={['账号', '权限', '状态', '详情']} empty="未找到账号" rows={directory.data.accounts.map((item) =>
          <tr key={item.id} className={item.id === selected?.id ? 'selected' : undefined}>
            <td><b>{item.display_name}</b>{item.guest && <small>游客</small>}<small className="mono identifier">{item.id}</small></td>
            <td>{roleName[item.role] || item.role}</td><td><AccountStatus account={item} /></td>
            <td><button className="secondary" onClick={() => setSelected(item)}>查看账号</button></td>
          </tr>)} />
        {(pager.previous || directory.data.next_cursor) && <div className="details account-pages">
          <Pagination pager={pager} next={directory.data.next_cursor} label="下一页账号" previousLabel="上一页账号" />
        </div>}
      </>}
    </Card>
    {selected && <Card title={account?.display_name ?? selected.display_name} action={<button className="icon-button"
      aria-label="关闭账号详情" onClick={() => setSelected(null)}><X size={18} /></button>}>
      <PageStatus page={detail} />
      {account && <AccountProfile key={account.id} account={account} level={level} ownId={ownId} can={can}
        templates={templates} action={profileAction} api={api} onDeletion={trackDeletion} />}
    </Card>}
  </div>
    {selected && can('accounts.social.read') && <AccountRelations key={selected.id} account={account ?? selected}
      api={api} canWrite={can('accounts.social.write')} action={action} refreshKey={refreshKey} />}
    {selected && can('notes.read') && <AccountNotes key={selected.id} account={account ?? selected} api={api}
      canWrite={can('notes.write')} canDelete={can('notes.delete')} action={action} refreshKey={refreshKey} />}
    {selected && showCharacters && <AccountCharacters key={selected.id} account={account ?? selected}
      characters={detail.data?.characters} api={api} canGrant={can('characters.grant')} action={action} refreshKey={refreshKey} />}
  </>;
}
