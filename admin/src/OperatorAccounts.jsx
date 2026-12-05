import React, { useEffect, useRef, useState } from 'react';
import { ArrowLeft, Search } from 'lucide-react';
import { AccountNotes } from './AccountNotes.jsx';
import { AccountRelations } from './AccountRelations.jsx';
import { AccountReconciliation, CharacterAssets } from './AccountCharacters.jsx';
import { AccountDataActions, AccountDeletionTracker } from './AccountDataActions.jsx';
import { AccountArchiveImport } from './AccountArchiveImport.jsx';
import { AccountProvision } from './AccountProvision.jsx';
import { AccountGameLogins } from './AccountGameLogins.jsx';
import { AccountSecurity } from './AccountSecurity.jsx';
import { Badge, Card, PageStatus, Pagination, queryPath, roleLevel, SectionLinks, Table, useDetailFocus, usePage, usePager } from './OperatorUI.jsx';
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

function AccountProfile({ account, manageable, can, action, reload }) {
  const { t, time } = useLocale();
  const path = `${accountsPath}/${encoded(account.id)}`;
  const banned = isBanned(account);
  return <div className="details account-details">
    <dl className="key-values">
      {can('accounts.identity') && account.username && <div><dt>{t('staff.username')}</dt><dd>{account.username}</dd></div>}
      {account.guest && <div><dt>{t('account.type')}</dt><dd>{t('account.guest')}</dd></div>}
      {can('accounts.identity') && account.email_verified !== undefined && <div><dt>{t('account.email')}</dt><dd>{t(account.email_verified ? 'account.verified' : 'account.unverified')}</dd></div>}
      <div><dt>{t('account.role')}</dt><dd>{roleLevel[account.role] === undefined ? account.role : t('role.' + account.role)}</dd></div>
      <div><dt>{t('account.created')}</dt><dd>{time(account.created_at)}</dd></div>
    </dl>
    {banned && <p className="notice error">{t('account.bannedUntil', { time: time(account.banned_until) })}</p>}
    {manageable && account.role === 'player' && can('accounts.profile.write') && typeof account.profile_revision === 'string' &&
      <AccountNameEditor account={account} path={path} action={action} reload={reload} />}
  </div>;
}

function AccountAccessControls({ account, path, access, templates, action }) {
  const { t } = useLocale();
  const banned = isBanned(account);
  return <Card title={t('account.accessControls')}><div className="details account-details">
    {access.ban && (banned ? <button className="secondary" onClick={() => action({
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
    {access.role && <form className="inline-form" key={account.role} onSubmit={(event) => {
      event.preventDefault();
      const role = new FormData(event.currentTarget).get('role');
      action({ title: { key: 'account.updateRole' }, target: account.display_name, path: `${path}/role`, method: 'PATCH', body: { role } });
    }}>
      <label><span id="account-role-label">{t('account.role')}</span><select name="role" aria-labelledby="account-role-label" defaultValue={account.role}>
        <option value="player">{t('role.player')}</option><option value="moderator">{t('role.moderator')}</option><option value="operator">{t('role.operator')}</option>
      </select></label><button className="secondary">{t('account.saveRole')}</button>
    </form>}
    {access.password && <button className="secondary"
      onClick={() => action({ title: { key: 'account.issueReset' }, target: { key: 'account.resetEffect', values: { target: account.display_name } },
        path: `${path}/password-reset`, method: 'POST', showResetCode: true })}>{t('account.issueReset')}</button>}
    {access.playerPassword && <details>
      <summary>{t('account.resetPlayerPassword')}</summary>
      <form className="inline-form" onSubmit={(event) => {
        event.preventDefault();
        const form = event.currentTarget;
        const fields = new FormData(form);
        action({ title: { key: 'account.resetPlayerPassword' },
          target: { key: 'account.resetPlayerPasswordEffect', values: { target: account.display_name } },
          path: `${path}/player-password`, method: 'POST', requestKey: crypto.randomUUID(),
          body: { password: String(fields.get('password')), reason: String(fields.get('reason')).trim() } });
        form.reset();
      }}>
        <label>{t('account.newPlayerPassword')}<input name="password" type="password" autoComplete="new-password" minLength={12} maxLength={256} required /></label>
        <label>{t('account.reason')}<input name="reason" maxLength={160} required /></label>
        <button className="secondary">{t('account.resetPlayerPassword')}</button>
      </form>
    </details>}
    {access.template &&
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
  </div></Card>;
}

function AccountAssets({ account, characters, api, canGrant, canReconcile, canAnnotate, action, refreshKey }) {
  const { t } = useLocale();
  const [preferred, setPreferred] = useState('');
  const [repairRevision, setRepairRevision] = useState(0);
  const assetRevision = `${refreshKey}/${repairRevision}`;
  if (!characters) return null;
  const selected = characters.find((character) => character.id === preferred)?.id ?? characters[0]?.id;
  return <Card title={t('account.assetsFor', { name: account.display_name })} action={selected &&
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

export function AccountDirectory({ level, ownId, can, templates, action, api, refreshKey, deletionTracking, setDeletionTracking, activeId, section, open, navigate }) {
  const { t } = useLocale();
  const [search, setSearch] = useState('');
  const [profileRefresh, setProfileRefresh] = useState(0);
  const [archiveTarget, setArchiveTarget] = useState(null);
  const [showProvision, setShowProvision] = useState(false);
  const pager = usePager();
  const detailFocus = useDetailFocus(activeId);
  const previousAccount = useRef(activeId);
  const showIdentity = can('accounts.identity');
  const showCharacters = can('characters.read');
  const showACL = can('acl.manage');
  const canDelete = can('accounts.delete');
  const canImport = can('accounts.import');
  const canProvision = can('accounts.create');
  const revision = `${refreshKey}/${profileRefresh}`;
  const directory = usePage(api, queryPath(accountsPath, { search, after: pager.cursor }), revision);
  const path = activeId ? accountsPath + '/' + encoded(activeId) : null;
  const detail = usePage(api, path, `${revision}/${showIdentity}/${showCharacters}/${showACL}`);
  const account = detail.data?.account;
  const manageSecurity = account && account.id !== ownId && level > (roleLevel[account.role] ?? 0);
  const playerRecord = account?.role === 'player' && account.id !== ownId;
  const exportAccount = playerRecord && can('accounts.export');
  const deleteAccount = playerRecord && canDelete;
  const restoreAccount = manageSecurity && playerRecord && canImport;
  const readLogins = manageSecurity && can('accounts.sessions.read');
  const revokeLogins = manageSecurity && can('accounts.sessions.revoke');
  const access = {
    ban: manageSecurity && can('accounts.ban'),
    role: manageSecurity && !account.guest && can('accounts.role'),
    password: manageSecurity && roleLevel[account.role] >= 1 && can('accounts.password'),
    playerPassword: manageSecurity && playerRecord && !account.guest && Boolean(account.username) && can('accounts.password'),
    template: manageSecurity && showACL && (roleLevel[account.role] >= 1 || account.acl_template),
  };
  const editAccess = Object.values(access).some(Boolean);
  const sections = [['overview', t('account.section.overview')]];
  if (readLogins || showIdentity || revokeLogins || editAccess) sections.push(['security', t('account.section.security')]);
  if (showCharacters || exportAccount || deleteAccount || restoreAccount) sections.push(['data', t('account.section.data')]);
  if (showCharacters) sections.push(['assets', t('account.section.assets')]);
  const selected = sections.some(([key]) => key === section) ? section : 'overview';
  const subpage = (key) => key === 'overview' ? {} : { section: key };
  const profileAction = (request) => action({ ...request, onSuccess: (receipt) => {
    setProfileRefresh((current) => current + 1);
    return request.onSuccess?.(receipt);
  } });
  useEffect(() => {
    if (!activeId && previousAccount.current) detailFocus.restore();
    previousAccount.current = activeId;
  }, [activeId]);

  function trackDeletion(id, receipt) {
    if (activeId === id) open('');
    setArchiveTarget((current) => current?.account?.id === id ? null : current);
    setDeletionTracking({ id, receipt });
  }

  function viewAccount(id, trigger) {
    if (trigger) detailFocus.remember(trigger, id);
    open(id);
    setArchiveTarget((current) => current?.account && current.account.id !== id ? null : current);
  }

  return <>
    {canProvision && showProvision && !activeId && <AccountProvision accountsPath={accountsPath} action={profileAction}
      onClose={() => setShowProvision(false)} onCreated={(id) => { setShowProvision(false); viewAccount(id); }} />}
    {canDelete && deletionTracking && <AccountDeletionTracker api={api} accountsPath={accountsPath} tracking={deletionTracking}
      onTrack={setDeletionTracking} onClose={() => setDeletionTracking(null)} />}
    {canImport && archiveTarget && (!archiveTarget.account || archiveTarget.account.id === activeId) && <AccountArchiveImport key={archiveTarget.account?.id ?? 'new-account'}
      accountsPath={accountsPath} account={archiveTarget.account} api={api} action={profileAction}
      onClose={() => setArchiveTarget(null)} onImported={(id) => {
        if (!archiveTarget.account) viewAccount(id);
        setArchiveTarget(null);
      }} />}
    <div className="account-directory" hidden={Boolean(activeId)}>
    <Card title={t('account.directory')} focusRef={detailFocus.directory} accessibleName={t('account.directory')}
      action={(canProvision || canImport || canDelete && !deletionTracking) && <div className="button-row">
      {canProvision && !showProvision && <button className="primary"
        onClick={() => { setArchiveTarget(null); setShowProvision(true); }}>{t('account.provision')}</button>}
      {canImport && <button className="secondary"
        onClick={() => { setShowProvision(false); setArchiveTarget({}); }}>{t('account.newFromArchive')}</button>}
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
    </div>
    {activeId && <Card title={account?.display_name ?? t('account.details')} focusRef={detailFocus.panel}
      accessibleName={t('account.details')} action={<a className="secondary" href={consoleHref('accounts')}
      onClick={(event) => followConsoleLink(event, () => viewAccount(''))}><ArrowLeft size={16} />{t('account.backToDirectory')}</a>}>
      <PageStatus page={detail} />
      {account && <>
        <div className="account-context"><AccountStatus account={account} /><span className="mono identifier">{account.id}</span></div>
        <div className="account-sections"><SectionLinks label={t('account.sections')} sections={sections} selected={selected}
          href={(key) => consoleHref('accounts', activeId, subpage(key))} open={(key) => open(activeId, subpage(key))} /></div>
        {selected === 'overview' && <AccountProfile key={account.id} account={account} manageable={manageSecurity}
          can={can} action={profileAction} reload={detail.refresh} />}
      </>}
    </Card>}
    {account && selected === 'security' && <>
      {readLogins && <AccountGameLogins key={'game-logins-' + account.id} path={path}
        api={api} action={action} can={can} navigate={navigate} refreshKey={revision} />}
      {(showIdentity || revokeLogins) && <AccountSecurity key={'security-' + account.id} account={account} path={path}
        api={api} action={profileAction} showBindings={showIdentity} canUnlink={manageSecurity && can('accounts.identity.unlink')}
        canRevoke={revokeLogins} refreshKey={revision} />}
      {editAccess && <AccountAccessControls key={account.id} account={account} path={path} access={access}
        templates={templates} action={profileAction} />}
    </>}
    {account && selected === 'overview' && can('accounts.social.read') && <AccountRelations key={'relations-' + account.id} account={account}
      api={api} canWrite={can('accounts.social.write')} action={action} refreshKey={refreshKey} />}
    {account && selected === 'overview' && can('notes.read') && <AccountNotes key={'notes-' + account.id} account={account} api={api}
      canWrite={can('notes.write')} canDelete={can('notes.delete')} action={action} refreshKey={refreshKey} />}
    {account && selected === 'data' && <>
      {showCharacters && <Card title={t('account.characters', { name: account.display_name })}>
        <Table headers={[t('ranking.character'), t('economy.template')]} empty={t('account.noCharacters')}
          rows={(detail.data.characters ?? []).map((character) => <tr key={character.id}>
            <td><b>{character.name}</b><small className="mono identifier">{character.id}</small></td>
            <td>{character.template}</td>
          </tr>)} />
      </Card>}
      {(exportAccount || deleteAccount || restoreAccount) && <Card title={t('account.dataManagement')}>
        <div className="details account-details">
          <AccountDataActions account={account} path={path} api={api} action={profileAction} canExport={exportAccount}
            canDelete={deleteAccount} onDeletion={trackDeletion} />
          {restoreAccount && <button className="secondary" onClick={() => setArchiveTarget({ account })}>{t('account.restoreArchive')}</button>}
        </div>
      </Card>}
    </>}
    {account && selected === 'assets' && showCharacters && <AccountAssets key={'assets-' + account.id} account={account}
      characters={detail.data?.characters} api={api} canGrant={can('characters.grant')} canReconcile={can('characters.reconcile')}
      canAnnotate={can('characters.ledger.annotate')} action={action} refreshKey={refreshKey} />}
  </>;
}
