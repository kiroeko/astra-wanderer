import React, { useState } from 'react';
import { Search, X } from 'lucide-react';
import { AccountNotes } from './AccountNotes.jsx';
import { AccountRelations } from './AccountRelations.jsx';
import { AccountReconciliation, CharacterAssets } from './AccountCharacters.jsx';
import { AccountDataActions, AccountDeletionTracker } from './AccountDataActions.jsx';
import { AccountArchiveImport } from './AccountArchiveImport.jsx';
import { AccountSaveSlots } from './AccountSaveSlots.jsx';
import { AccountGameLogins } from './AccountGameLogins.jsx';
import { AccountSecurity } from './AccountSecurity.jsx';
import { Badge, Card, PageStatus, Pagination, queryPath, roleLevel, Table, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const accountsPath = '/v1/admin/accounts';
const encoded = encodeURIComponent;
const isBanned = (account) => account.banned_until && Date.parse(account.banned_until) > Date.now();

function AccountStatus({ account }) {
  const { t } = useLocale();
  if (isBanned(account)) return <Badge tone="red">{t('account.banned')}</Badge>;
  return <Badge tone={account.online ? 'green' : 'neutral'}>{t(account.online ? 'account.online' : 'account.offline')}</Badge>;
}

function AccountNameEditor({ account, path, action, reload }) {
  const { t } = useLocale();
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
      setError('account.invalidName');
      return;
    }
    if (displayName === account.display_name) {
      setError('account.sameName');
      return;
    }
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }
    setError('');
    action({
      title: { key: 'account.changeName' },
      target: { key: 'account.renameEffect', values: { id: account.id, previous: account.display_name, next: displayName } },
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
    <p className="notice error" role="alert">{t('account.profileChanged')}</p>
    <button className="secondary" onClick={reload}>{t('account.reloadProfile')}</button>
  </div>;
  if (!editing) return <button className="secondary" onClick={() => setEditing(true)}>{t('account.editName')}</button>;
  return <>
    <form className="inline-form" onSubmit={submit}>
      <label>{t('account.newName')}<input name="display_name" defaultValue={account.display_name} maxLength={64} required autoFocus /></label>
      <label>{t('account.reason')}<input name="reason" maxLength={320} required /></label>
      <button className="primary">{t('account.reviewName')}</button>
      <button type="button" className="secondary" onClick={() => { setEditing(false); setError(''); }}>{t('common.cancel')}</button>
    </form>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
  </>;
}

function AccountProfile({ account, level, ownId, can, templates, action, api, onDeletion, onImport, reload }) {
  const { t, time } = useLocale();
  const path = `${accountsPath}/${encoded(account.id)}`;
  const banned = isBanned(account);
  const canManage = account.id !== ownId && level > (roleLevel[account.role] ?? 0);
  return <div className="details account-details">
    <span className="mono identifier">{account.id}</span>
    <AccountStatus account={account} />
    <dl className="key-values">
      {can('accounts.identity') && account.username && <div><dt>{t('staff.username')}</dt><dd>{account.username}</dd></div>}
      {account.guest && <div><dt>{t('account.type')}</dt><dd>{t('account.guest')}</dd></div>}
      {can('accounts.identity') && account.email && <div><dt>{t('account.email')}</dt><dd>{account.email} · {t(account.email_verified ? 'account.verified' : 'account.unverified')}</dd></div>}
      <div><dt>{t('account.role')}</dt><dd>{roleLevel[account.role] === undefined ? account.role : t('role.' + account.role)}</dd></div>
      <div><dt>{t('account.created')}</dt><dd>{time(account.created_at)}</dd></div>
    </dl>
    {banned && <p className="notice error">{t('account.bannedUntil', { time: time(account.banned_until) })}</p>}
    {canManage && account.role === 'player' && can('accounts.profile.write') && typeof account.profile_revision === 'string' &&
      <AccountNameEditor account={account} path={path} action={action} reload={reload} />}
    {canManage && can('accounts.ban') && (banned ? <button className="secondary" onClick={() => action({
      title: { key: 'account.unban' }, target: account.display_name, path: `${path}/ban`, method: 'DELETE',
    })}>{t('account.unban')}</button> : <form className="inline-form" onSubmit={(event) => {
      event.preventDefault();
      const fields = new FormData(event.currentTarget);
      action({ title: { key: 'account.ban' }, target: account.display_name, path: `${path}/ban`, method: 'POST',
        body: { minutes: Number(fields.get('minutes')), reason: String(fields.get('reason')).trim() } });
    }}>
      <label>{t('account.banDuration')}<input name="minutes" type="number" min="1" max="525600" defaultValue="60" required /></label>
      <label>{t('account.reason')}<input name="reason" maxLength="150" required /></label><button className="danger">{t('account.ban')}</button>
    </form>)}
    {canManage && !account.guest && can('accounts.role') && <form className="inline-form" key={account.role} onSubmit={(event) => {
      event.preventDefault();
      const role = new FormData(event.currentTarget).get('role');
      action({ title: { key: 'account.updateRole' }, target: account.display_name, path: `${path}/role`, method: 'PATCH', body: { role } });
    }}>
      <label><span id="account-role-label">{t('account.role')}</span><select name="role" aria-labelledby="account-role-label" defaultValue={account.role}>
        <option value="player">{t('role.player')}</option><option value="moderator">{t('role.moderator')}</option><option value="operator">{t('role.operator')}</option>
      </select></label><button className="secondary">{t('account.saveRole')}</button>
    </form>}
    {canManage && can('accounts.password') && roleLevel[account.role] >= 1 && <button className="secondary"
      onClick={() => action({ title: { key: 'account.issueReset' }, target: { key: 'account.resetEffect', values: { target: account.display_name } },
        path: `${path}/password-reset`, method: 'POST', showResetCode: true })}>{t('account.issueReset')}</button>}
    {canManage && can('acl.manage') && (roleLevel[account.role] >= 1 || account.acl_template) &&
      <form className="inline-form" key={account.acl_template ?? ''} onSubmit={(event) => {
        event.preventDefault();
        const template = String(new FormData(event.currentTarget).get('acl')).trim();
        action({ title: { key: 'account.updateACL' },
          target: { key: 'account.aclTarget', values: { target: account.display_name, template: template || { key: 'staff.defaultRoleTemplate' } } },
          path: `${path}/access`, method: 'PATCH', body: { previous: account.acl_template ?? '', template } });
      }}>
        <label>{t('account.templateHint')}<input name="acl" defaultValue={account.acl_template ?? ''} list="account-acl-options" maxLength="48" /></label>
        <datalist id="account-acl-options">{templates.map((item) => <option key={item.key} value={item.key}>{item.name}</option>)}</datalist>
        <button className="secondary">{t('account.applyTemplate')}</button>
      </form>}
    {account.role === 'player' && account.id !== ownId && <AccountDataActions account={account} path={path} api={api}
      action={action} canExport={can('accounts.export')} canDelete={can('accounts.delete')} onDeletion={onDeletion} />}
    {canManage && account.role === 'player' && can('accounts.import') &&
      <button className="secondary" onClick={() => onImport(account)}>{t('account.restoreArchive')}</button>}
  </div>;
}

function AccountCharacters({ account, characters, api, canGrant, canReconcile, canAnnotate, action, refreshKey }) {
  const { t } = useLocale();
  const [preferred, setPreferred] = useState('');
  const [repairRevision, setRepairRevision] = useState(0);
  const assetRevision = `${refreshKey}/${repairRevision}`;
  if (!characters) return null;
  const selected = characters.find((character) => character.id === preferred)?.id ?? characters[0]?.id;
  return <Card title={t('account.characters', { name: account.display_name })} action={selected &&
    <select value={selected} onChange={(event) => setPreferred(event.target.value)} aria-label={t('account.chooseCharacter')}>
      {characters.map((character) => <option key={character.id} value={character.id}>{character.name}</option>)}
    </select>}>
    {selected ? <>
      <AccountReconciliation account={account.id} characters={characters} api={api} refresh={assetRevision} select={setPreferred}
        canAnnotate={canAnnotate} action={action} />
      <CharacterAssets key={selected} id={selected} api={api} canGrant={canGrant} canReconcile={canReconcile} canAnnotate={canAnnotate}
        action={action} refresh={assetRevision} onRepaired={() => setRepairRevision((current) => current + 1)} />
    </> :
      <p className="details">{t('account.noCharacters')}</p>}
  </Card>;
}

export function AccountDirectory({ level, ownId, can, templates, action, api, refreshKey, deletionTracking, setDeletionTracking, activeId, open, navigate }) {
  const { t } = useLocale();
  const [search, setSearch] = useState('');
  const [profileRefresh, setProfileRefresh] = useState(0);
  const [archiveTarget, setArchiveTarget] = useState(null);
  const pager = usePager();
  const detailFocus = useDetailFocus(activeId);
  const showIdentity = can('accounts.identity');
  const showCharacters = can('characters.read');
  const showACL = can('acl.manage');
  const canDelete = can('accounts.delete');
  const canImport = can('accounts.import');
  const revision = `${refreshKey}/${profileRefresh}`;
  const directory = usePage(api, queryPath(accountsPath, { search, after: pager.cursor }), revision);
  const path = activeId ? accountsPath + '/' + encoded(activeId) : null;
  const detail = usePage(api, path, `${revision}/${showIdentity}/${showCharacters}/${showACL}`);
  const account = detail.data?.account;
  const manageSecurity = account && account.id !== ownId && level > (roleLevel[account.role] ?? 0);
  const profileAction = (request) => action({ ...request, onSuccess: (receipt) => {
    setProfileRefresh((current) => current + 1);
    return request.onSuccess?.(receipt);
  } });
  function trackDeletion(id, receipt) {
    if (activeId === id) open('');
    setArchiveTarget((current) => current?.account?.id === id ? null : current);
    setDeletionTracking({ id, receipt });
  }

  function viewAccount(id, trigger) {
    if (trigger) detailFocus.remember(trigger, id);
    if (!id) detailFocus.restore();
    open(id);
    setArchiveTarget((current) => current?.account && current.account.id !== id ? null : current);
  }

  return <>
    {canDelete && deletionTracking && <AccountDeletionTracker api={api} accountsPath={accountsPath} tracking={deletionTracking}
      onTrack={setDeletionTracking} onClose={() => setDeletionTracking(null)} />}
    {canImport && archiveTarget && (!archiveTarget.account || archiveTarget.account.id === activeId) && <AccountArchiveImport key={archiveTarget.account?.id ?? 'new-account'}
      accountsPath={accountsPath} account={archiveTarget.account} api={api} action={profileAction}
      onClose={() => setArchiveTarget(null)} onImported={(id) => {
        if (!archiveTarget.account) viewAccount(id);
        setArchiveTarget(null);
      }} />}
    <div className={activeId ? 'split account-directory' : 'account-directory'}>
    <Card title={t('account.directory')} focusRef={detailFocus.directory} accessibleName={t('account.directory')}
      action={(canImport || canDelete && !deletionTracking) && <div className="button-row">
      {canImport && <button className="secondary" onClick={() => setArchiveTarget({})}>{t('account.newFromArchive')}</button>}
      {canDelete && !deletionTracking && <button className="secondary" onClick={() => setDeletionTracking({})}>{t('account.deletionProgress')}</button>}
    </div>}>
      <form className="details account-search" onSubmit={(event) => {
        event.preventDefault();
        setSearch(String(new FormData(event.currentTarget).get('search')).trim());
        pager.reset();
        directory.refresh();
      }}>
        <label>{t(showIdentity ? 'account.identitySearch' : 'account.basicSearch')}
          <input name="search" aria-label={t('account.search')} maxLength={254} autoComplete="off" />
        </label>
        <button className="secondary"><Search size={16} />{t('tournament.search')}</button>
      </form>
      <PageStatus page={directory} />
      {directory.data && <>
        <Table headers={['staff.account', 'account.role', 'overview.status', 'app.details'].map((key) => t(key))} empty={t('account.notFound')} rows={directory.data.accounts.map((item) =>
          <tr key={item.id} className={item.id === activeId ? 'selected' : undefined}>
            <td><b>{item.display_name}</b>{item.guest && <small>{t('account.guest')}</small>}<small className="mono identifier">{item.id}</small></td>
            <td>{roleLevel[item.role] === undefined ? item.role : t('role.' + item.role)}</td><td><AccountStatus account={item} /></td>
            <td><a className="secondary" href={consoleHref('accounts', item.id)} aria-current={item.id === activeId ? 'location' : undefined}
              onClick={(event) => followConsoleLink(event, () => viewAccount(item.id, event.currentTarget))}>{t('account.open')}</a></td>
          </tr>)} />
        {(pager.previous || directory.data.next_cursor) && <div className="details account-pages">
          <Pagination pager={pager} next={directory.data.next_cursor} />
        </div>}
      </>}
    </Card>
    {activeId && <Card title={account?.display_name ?? t('account.details')} focusRef={detailFocus.panel}
      accessibleName={t('account.details')} action={<button className="icon-button"
      aria-label={t('account.closeDetails')} onClick={() => viewAccount('')}><X size={18} /></button>}>
      <PageStatus page={detail} />
      {account && <AccountProfile key={account.id} account={account} level={level} ownId={ownId} can={can}
        templates={templates} action={profileAction} api={api} onDeletion={trackDeletion}
        onImport={(target) => setArchiveTarget({ account: target })} reload={detail.refresh} />}
    </Card>}
  </div>
    {manageSecurity && can('accounts.sessions.read') && <AccountGameLogins key={'game-logins-' + account.id} path={path}
      api={api} action={action} can={can} navigate={navigate} refreshKey={revision} />}
    {account && (showIdentity || manageSecurity && can('accounts.sessions.revoke')) &&
      <AccountSecurity key={`security-${account.id}`} account={account} path={path} api={api} action={profileAction}
        showBindings={showIdentity} canUnlink={manageSecurity && can('accounts.identity.unlink')}
        canRevoke={manageSecurity && can('accounts.sessions.revoke')} refreshKey={revision} />}
    {account && can('accounts.social.read') && <AccountRelations key={`relations-${account.id}`} account={account}
      api={api} canWrite={can('accounts.social.write')} action={action} refreshKey={refreshKey} />}
    {account && can('notes.read') && <AccountNotes key={`notes-${account.id}`} account={account} api={api}
      canWrite={can('notes.write')} canDelete={can('notes.delete')} action={action} refreshKey={refreshKey} />}
    {account && can('storage.read') && <AccountSaveSlots key={`slots-${account.id}`} account={account} api={api}
      canWrite={can('storage.write')} canDelete={can('storage.delete')} action={action} refreshKey={refreshKey} />}
    {account && showCharacters && <AccountCharacters key={`characters-${account.id}`} account={account}
      characters={detail.data?.characters} api={api} canGrant={can('characters.grant')} canReconcile={can('characters.reconcile')}
      canAnnotate={can('characters.ledger.annotate')} action={action} refreshKey={refreshKey} />}
  </>;
}
