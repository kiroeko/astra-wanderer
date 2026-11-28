import React, { useState } from 'react';
import { Search, X } from 'lucide-react';
import { AccountNotes } from './AccountNotes.jsx';
import { AccountRelations } from './AccountRelations.jsx';
import { AccountReconciliation, CharacterAssets } from './AccountCharacters.jsx';
import { AccountDataActions, AccountDeletionTracker } from './AccountDataActions.jsx';
import { AccountArchiveImport } from './AccountArchiveImport.jsx';
import { AccountSaveSlots } from './AccountSaveSlots.jsx';
import { AccountSecurity } from './AccountSecurity.jsx';
import { Badge, Card, formatTime, PageStatus, Pagination, queryPath, roleLevel, roleName, Table, usePage, usePager } from './OperatorUI.jsx';

const accountsPath = '/v1/admin/accounts';
const encoded = encodeURIComponent;
const isBanned = (account) => account.banned_until && Date.parse(account.banned_until) > Date.now();

function AccountStatus({ account }) {
  if (isBanned(account)) return <Badge tone="red">封禁</Badge>;
  return <Badge tone={account.online ? 'green' : 'neutral'}>{account.online ? '在线' : '离线'}</Badge>;
}

function AccountNameEditor({ account, path, action, reload }) {
  const [editing, setEditing] = useState(false);
  const [error, setError] = useState('');
  const [conflicted, setConflicted] = useState(false);

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const trim = (value) => String(value ?? '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    const displayName = trim(fields.get('display_name'));
    const reason = trim(fields.get('reason'));
    if (!displayName || [...displayName].length > 32 || /[\x00\r\n\t\p{Surrogate}]/u.test(displayName)) {
      setError('昵称需要 1 至 32 个字符，且不能包含换行或制表符。');
      return;
    }
    if (displayName === account.display_name) {
      setError('请输入与当前昵称不同的昵称。');
      return;
    }
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    setError('');
    action({
      title: '修改玩家昵称', target: `${account.id} 的昵称将从「${account.display_name}」改为「${displayName}」。`,
      path: `${path}/profile`, method: 'PATCH', requestKey: crypto.randomUUID(),
      body: { display_name: displayName, revision: account.profile_revision, reason },
      onError: (failure) => {
        if (failure.status !== 409) return false;
        setConflicted(true);
        return true;
      },
    });
  }

  if (conflicted) return <div className="button-row">
    <p className="notice error" role="alert">账号资料已变化。请读取最新资料后重新提交。</p>
    <button className="secondary" onClick={reload}>读取最新资料</button>
  </div>;
  if (!editing) return <button className="secondary" onClick={() => setEditing(true)}>修改昵称</button>;
  return <>
    <form className="inline-form" onSubmit={submit}>
      <label>新昵称<input name="display_name" defaultValue={account.display_name} maxLength={64} required autoFocus /></label>
      <label>操作原因<input name="reason" maxLength={320} required /></label>
      <button className="primary">核对修改</button>
      <button type="button" className="secondary" onClick={() => { setEditing(false); setError(''); }}>取消</button>
    </form>
    {error && <p className="notice error" role="alert">{error}</p>}
  </>;
}

function AccountProfile({ account, level, ownId, can, templates, action, api, onDeletion, onImport, reload }) {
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
    {canManage && account.role === 'player' && can('accounts.profile.write') && typeof account.profile_revision === 'string' &&
      <AccountNameEditor account={account} path={path} action={action} reload={reload} />}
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
    {canManage && account.role === 'player' && can('accounts.import') &&
      <button className="secondary" onClick={() => onImport(account)}>从归档恢复</button>}
  </div>;
}

function AccountCharacters({ account, characters, api, canGrant, canReconcile, canAnnotate, action, refreshKey }) {
  const [preferred, setPreferred] = useState('');
  if (!characters) return null;
  const selected = characters.find((character) => character.id === preferred)?.id ?? characters[0]?.id;
  return <Card title={`${account.display_name} 的角色`} action={selected &&
    <select value={selected} onChange={(event) => setPreferred(event.target.value)} aria-label="选择角色">
      {characters.map((character) => <option key={character.id} value={character.id}>{character.name}</option>)}
    </select>}>
    {selected ? <>
      <AccountReconciliation account={account.id} characters={characters} api={api} refresh={refreshKey} select={setPreferred}
        canAnnotate={canAnnotate} action={action} />
      <CharacterAssets key={selected} id={selected} api={api} canGrant={canGrant} canReconcile={canReconcile} canAnnotate={canAnnotate}
        action={action} refresh={refreshKey} />
    </> :
      <p className="details">暂无角色。</p>}
  </Card>;
}

export function AccountDirectory({ level, ownId, can, templates, action, api, refreshKey, deletionTracking, setDeletionTracking }) {
  const [selected, setSelected] = useState(null);
  const [search, setSearch] = useState('');
  const [profileRefresh, setProfileRefresh] = useState(0);
  const [archiveTarget, setArchiveTarget] = useState(null);
  const pager = usePager();
  const showIdentity = can('accounts.identity');
  const showCharacters = can('characters.read');
  const showACL = can('acl.manage');
  const canDelete = can('accounts.delete');
  const canImport = can('accounts.import');
  const revision = `${refreshKey}/${profileRefresh}`;
  const directory = usePage(api, queryPath(accountsPath, { search, after: pager.cursor }), revision);
  const path = selected ? `${accountsPath}/${encoded(selected.id)}` : null;
  const detail = usePage(api, path, `${revision}/${showIdentity}/${showCharacters}/${showACL}`);
  const account = detail.data?.account;
  const securityAccount = account ?? selected;
  const manageSecurity = securityAccount && securityAccount.id !== ownId && level > (roleLevel[securityAccount.role] ?? 0);
  const profileAction = (request) => action({ ...request, onSuccess: (receipt) => {
    setProfileRefresh((current) => current + 1);
    return request.onSuccess ? request.onSuccess(receipt) : `${request.title}成功。`;
  } });
  function trackDeletion(id, receipt) {
    setSelected((current) => current?.id === id ? null : current);
    setArchiveTarget((current) => current?.account?.id === id ? null : current);
    setDeletionTracking({ id, receipt });
  }

  function viewAccount(item) {
    setSelected(item);
    setArchiveTarget((current) => current?.account && current.account.id !== item?.id ? null : current);
  }

  return <>
    {canDelete && deletionTracking && <AccountDeletionTracker api={api} accountsPath={accountsPath} tracking={deletionTracking}
      onTrack={setDeletionTracking} onClose={() => setDeletionTracking(null)} />}
    {canImport && archiveTarget && <AccountArchiveImport key={archiveTarget.account?.id ?? 'new-account'}
      accountsPath={accountsPath} account={archiveTarget.account} api={api} action={profileAction}
      onClose={() => setArchiveTarget(null)} onImported={(id, displayName) => {
        if (!archiveTarget.account) setSelected({ id, display_name: displayName });
        setArchiveTarget(null);
      }} />}
    <div className={selected ? 'split' : undefined}>
    <Card title="账号列表" action={(canImport || canDelete && !deletionTracking) && <div className="button-row">
      {canImport && <button className="secondary" onClick={() => setArchiveTarget({})}>从归档建立新账号</button>}
      {canDelete && !deletionTracking && <button className="secondary" onClick={() => setDeletionTracking({})}>注销进度</button>}
    </div>}>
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
            <td><button className="secondary" onClick={() => viewAccount(item)}>查看账号</button></td>
          </tr>)} />
        {(pager.previous || directory.data.next_cursor) && <div className="details account-pages">
          <Pagination pager={pager} next={directory.data.next_cursor} label="下一页账号" previousLabel="上一页账号" />
        </div>}
      </>}
    </Card>
    {selected && <Card title={account?.display_name ?? selected.display_name} action={<button className="icon-button"
      aria-label="关闭账号详情" onClick={() => viewAccount(null)}><X size={18} /></button>}>
      <PageStatus page={detail} />
      {account && <AccountProfile key={account.id} account={account} level={level} ownId={ownId} can={can}
        templates={templates} action={profileAction} api={api} onDeletion={trackDeletion}
        onImport={(target) => setArchiveTarget({ account: target })} reload={detail.refresh} />}
    </Card>}
  </div>
    {selected && (showIdentity || manageSecurity && can('accounts.sessions.revoke')) &&
      <AccountSecurity key={`security-${selected.id}`} account={securityAccount} path={path} api={api} action={profileAction}
        showBindings={showIdentity} canUnlink={manageSecurity && can('accounts.identity.unlink')}
        canRevoke={manageSecurity && can('accounts.sessions.revoke')} refreshKey={revision} />}
    {selected && can('accounts.social.read') && <AccountRelations key={`relations-${selected.id}`} account={account ?? selected}
      api={api} canWrite={can('accounts.social.write')} action={action} refreshKey={refreshKey} />}
    {selected && can('notes.read') && <AccountNotes key={`notes-${selected.id}`} account={account ?? selected} api={api}
      canWrite={can('notes.write')} canDelete={can('notes.delete')} action={action} refreshKey={refreshKey} />}
    {selected && can('storage.read') && <AccountSaveSlots key={`slots-${selected.id}`} account={account ?? selected} api={api}
      canWrite={can('storage.write')} canDelete={can('storage.delete')} action={action} refreshKey={refreshKey} />}
    {selected && showCharacters && <AccountCharacters key={`characters-${selected.id}`} account={account ?? selected}
      characters={detail.data?.characters} api={api} canGrant={can('characters.grant')} canReconcile={can('characters.reconcile')}
      canAnnotate={can('characters.ledger.annotate')} action={action} refreshKey={refreshKey} />}
  </>;
}
