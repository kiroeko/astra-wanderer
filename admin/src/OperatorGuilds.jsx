import React, { useCallback, useEffect, useRef, useState } from 'react';
import { GuildApplicationsPanel } from './GuildApplicationsPanel.jsx';
import { GuildBansPanel } from './GuildBansPanel.jsx';
import { guildAccountIDs, guildReason, maxGuildAccountInput } from './guildForms.js';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { formatMessage } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const guildsPath = '/v1/admin/guilds';
const accountPattern = '[A-Za-z0-9_.\\u002d]{1,64}';
const roles = new Set(['owner', 'officer', 'member']);
const roleMessage = (role) => roles.has(role) ? { key: 'guild.role.' + role } : role;
const joinKey = (open) => open ? 'guild.open' : 'guild.restricted';

function GuildLink({ id, selected, choose, label }) {
  const { t } = useLocale();
  return <a className="secondary" href={consoleHref('guilds', id)} aria-current={id === selected ? 'location' : undefined}
    aria-label={t('guild.openById', { id })} onClick={(event) => followConsoleLink(event, () => choose(id, event.currentTarget))}>
    {label}
  </a>;
}

function Directory({ api, refreshKey, selected, choose }) {
  const { t, number } = useLocale();
  const [search, setSearch] = useState('');
  const pager = usePager();
  const page = usePage(api, queryPath(guildsPath, { search, after: pager.cursor }), refreshKey);
  return <Card title={t('guild.directory')}>
    <form className="details guild-search" onSubmit={(event) => {
      event.preventDefault();
      const value = String(new FormData(event.currentTarget).get('search')).trim();
      setSearch(value);
      pager.reset();
      page.refresh();
    }}>
      <label>{t('guild.searchField')}<input name="search" maxLength={128} /></label>
      <button className="secondary">{t('guild.search')}</button>
    </form>
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={['guild.guild', 'guild.joinPolicy', 'guild.size', 'guild.actions'].map((key) => t(key))}
        empty={t('guild.noGuilds')} rows={page.data.guilds.map((guild) =>
        <tr key={guild.id} className={guild.id === selected ? 'selected' : undefined}>
          <td><b>{guild.name}</b><small className="mono identifier">{guild.id}</small></td>
          <td><Badge tone={guild.open ? 'green' : 'neutral'}>{t(joinKey(guild.open))}</Badge></td>
          <td>{number(guild.size)} / {number(guild.max_members)}</td>
          <td><GuildLink id={guild.id} selected={selected} choose={choose} label={t('guild.openGuild')} /></td>
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} />
      </div>}
    </>}
  </Card>;
}

function AccountGuild({ api, refreshKey, selected, choose }) {
  const { t } = useLocale();
  const [account, setAccount] = useState('');
  const path = account ? '/v1/admin/accounts/' + encodeURIComponent(account) + '/guild' : null;
  const page = usePage(api, path, refreshKey);
  return <Card title={t('guild.findAccount')}>
    <form className="details guild-search" onSubmit={(event) => {
      event.preventDefault();
      setAccount(String(new FormData(event.currentTarget).get('account')).trim());
      page.refresh();
    }}>
      <label>{t('guild.accountId')}<input name="account" pattern={accountPattern} maxLength={64} required /></label>
      <button className="secondary">{t('guild.searchAccount')}</button>
    </form>
    <PageStatus page={page} />
    {page.data && <div className="details">
      {page.data.guild ? <div className="button-row">
        <span>{page.data.guild.name}</span><Badge>{formatMessage(t, roleMessage(page.data.member.role))}</Badge>
        <GuildLink id={page.data.guild.id} selected={selected} choose={choose} label={t('guild.openAccountGuild')} />
      </div> : <p>{t('guild.noAccountGuild')}</p>}
    </div>}
  </Card>;
}

function profileChanges(form, guild) {
  const name = String(form.get('name')).trim();
  const description = String(form.get('description'));
  const metadata = String(form.get('metadata')).trim();
  if (!name || [...name].length > 32) throw new Error('guild.invalidName');
  if ([...description].length > 512) throw new Error('guild.invalidDescription');
  const candidates = { name, description, language: String(form.get('language')).trim(),
    avatar_url: String(form.get('avatar_url')).trim(), open: form.get('open') === 'true',
    max_members: Number(form.get('max_members')) };
  const patch = Object.fromEntries(Object.entries(candidates).filter(([key, value]) => guild[key] !== value));
  if (metadata === guild.metadataText && !Object.keys(patch).length) throw new Error('guild.noChanges');
  if (metadata === guild.metadataText) return { patch };
  let data;
  try { data = JSON.parse(metadata); }
  catch { throw new Error('guild.invalidMetadata'); }
  if (data === null || typeof data !== 'object' || Array.isArray(data)) throw new Error('guild.invalidMetadata');
  if (new TextEncoder().encode(metadata).length > 4096) throw new Error('guild.metadataSize');
  return { patch, metadata };
}

function GuildProfileFields({ guild }) {
  const { t } = useLocale();
  return <>
    <div className="guild-fields">
      <label>{t('guild.name')}<input name="name" defaultValue={guild.name} maxLength={64} required autoFocus /></label>
      <label>{t('guild.joinPolicy')}<select name="open" defaultValue={String(guild.open)}>
        <option value="true">{t('guild.open')}</option><option value="false">{t('guild.restricted')}</option>
      </select></label>
      <label>{t('guild.maxMembers')}<input name="max_members" type="number" min={Math.max(1, guild.size)} max={64}
        step="1" defaultValue={guild.max_members} required /></label>
      <label>{t('guild.languageCode')}<input name="language" defaultValue={guild.language} maxLength={35}
        pattern="[A-Za-z]{1,8}(?:\u002d[A-Za-z0-9]{1,8})*" placeholder="zh-CN" /></label>
    </div>
    <label>{t('guild.avatar')}<input name="avatar_url" type="url" maxLength={2048} defaultValue={guild.avatar_url} /></label>
    <label>{t('guild.description')}<textarea name="description" rows={3} maxLength={1024} defaultValue={guild.description} /></label>
    <label>{t('guild.metadata')}<textarea name="metadata" rows={5} className="mono" defaultValue={guild.metadataText} required /></label>
  </>;
}

const operations = {
  profile: { method: 'PATCH' },
  add: { method: 'POST' },
  role: { method: 'PATCH' },
  remove: { method: 'DELETE', effect: 'guild.remove.effect' },
  owner: { method: 'POST', effect: 'guild.owner.effect' },
  disband: { method: 'DELETE', effect: 'guild.disband.effect' },
};

function GuildEditor({ draft, action, close, changed, conflict }) {
  const { t, number } = useLocale();
  const [error, setError] = useState('');
  const { kind, guild, member } = draft;
  const title = { key: 'guild.' + kind + '.title' };
  const { method, effect } = operations[kind];
  const destructive = method === 'DELETE' || kind === 'owner';
  const group = { key: 'guild.namedId', values: { name: guild.name, id: guild.id } };
  const person = member ? { key: 'guild.namedId', values: { name: member.display_name, id: member.account_id } } : null;
  const target = person ? { key: 'guild.target', values: { guild: group, detail: person } } : group;

  function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    try {
      const reason = guildReason(form.get('reason'));
      let path = guildsPath + '/' + encodeURIComponent(guild.id);
      let body = { revision: guild.revision, reason };
      let rawBody;
      let summary = effect ? { key: 'guild.effect', values: { target, effect: { key: effect } } } : target;
      if (kind === 'profile') {
        const { patch, metadata } = profileChanges(form, guild);
        body = { ...body, ...patch };
        if (metadata !== undefined) rawBody = JSON.stringify(body).slice(0, -1) + ',"metadata":' + metadata + '}';
      }
      if (kind === 'add') {
        body.accounts = guildAccountIDs(form.get('accounts'));
        path += '/members';
        summary = { key: 'guild.add.effect', values: { target, count: number(body.accounts.length) } };
      }
      if (kind === 'role' || kind === 'remove') {
        path += '/members/' + encodeURIComponent(member.account_id);
        if (kind === 'role') {
          body.role = form.get('role');
          if (body.role === member.role) throw new Error('guild.sameRole');
          summary = { key: 'guild.role.effect', values: { target, role: roleMessage(body.role) } };
        }
      }
      if (kind === 'owner') {
        body.account_id = member.account_id;
        path += '/owner';
      }
      setError('');
      action({
        title, target: summary, path, method, body, rawBody, destructive, requestKey: crypto.randomUUID(),
        onSuccess: (result) => {
          changed(kind);
          return kind === 'add' ? { key: 'guild.add.saved', values: { count: number(result.added) } }
            : { key: 'guild.' + kind + '.saved' };
        },
        onError: (failure) => {
          if (failure.status !== 404 && failure.status !== 409) return false;
          conflict();
          return true;
        },
      });
    } catch (failure) { setError(failure.message); }
  }
  return <Card title={t(title.key)}><form className="details guild-editor" onSubmit={submit}>
    <p className="identifier">{formatMessage(t, target)}</p>
    {kind === 'profile' && <GuildProfileFields guild={guild} />}
    {kind === 'add' && <label>{t('guild.memberAccountIds')}<textarea name="accounts" rows={4} maxLength={maxGuildAccountInput}
      placeholder={t('guild.accountListHint')} required autoFocus /></label>}
    {kind === 'role' && <label>{t('guild.memberRole')}<select name="role" defaultValue={member.role}>
      <option value="member">{t('guild.role.member')}</option><option value="officer">{t('guild.role.officer')}</option>
    </select></label>}
    <label>{t('guild.reason')}<input name="reason" maxLength={320} required autoFocus={destructive} /></label>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row">
      <button className={destructive ? 'danger' : 'primary'}>{t('guild.review')}</button>
      <button type="button" className="secondary" onClick={close}>{t('common.cancel')}</button>
    </div>
  </form></Card>;
}

function GuildDetail({ api, selected, canWrite, canDelete, canExport, action, refreshKey, close }) {
  const { t, time, number, errorText } = useLocale();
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
  const [message, setMessage] = useState(null);
  const [exporting, setExporting] = useState(false);
  const [lastGuild, setLastGuild] = useState(null);
  useEffect(() => {
    if (page.data) setLastGuild(page.data.guild);
  }, [page.data]);
  const guild = page.data?.guild ?? (page.loading ? lastGuild : null);
  const begin = (kind, member) => { setMessage(null); setDraft({ kind, guild, member }); };

  function changed(kind) {
    setDraft(null);
    if (kind === 'disband') close();
    else pager.reset();
  }

  async function exportGuild() {
    setExporting(true);
    setMessage(null);
    try {
      const json = await api(path + '/export', { responseType: 'text' });
      const url = URL.createObjectURL(new Blob([json], { type: 'application/json' }));
      const link = document.createElement('a');
      link.href = url;
      link.download = 'guild-' + selected + '.json';
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (error) { setMessage({ error }); }
    finally { setExporting(false); }
  }

  return <>
    <Card title={guild?.name ?? t('guild.profile')} action={<button className="secondary" onClick={close}>{t('guild.closeDetails')}</button>}>
      {!guild && <PageStatus page={page} />}
      {message && <div className="details"><p className="notice error" role="alert">
        {message.error ? errorText(message.error) : t(message.key)}
      </p></div>}
      {guild && <div className="details guild-detail">
        <dl className="key-values">
          <div><dt>{t('guild.id')}</dt><dd className="mono identifier">{guild.id}</dd></div>
          <div><dt>{t('guild.ownerId')}</dt><dd className="mono identifier">{guild.owner_id}</dd></div>
          <div><dt>{t('guild.joinPolicy')}</dt><dd>{t(joinKey(guild.open))}</dd></div>
          <div><dt>{t('guild.size')}</dt><dd>{number(guild.size)} / {number(guild.max_members)}</dd></div>
          <div><dt>{t('account.created')}</dt><dd>{time(guild.created_at)}</dd></div>
          {guild.language && <div><dt>{t('guild.language')}</dt><dd>{guild.language}</dd></div>}
        </dl>
        {guild.avatar_url && <p className="identifier">{t('guild.avatarValue', { url: guild.avatar_url })}</p>}
        {guild.description && <p className="guild-description">{guild.description}</p>}
        {Object.keys(guild.metadata).length > 0 && <details className="guild-metadata">
          <summary>{t('guild.viewMetadata')}</summary><pre className="storage-json">{guild.metadataText}</pre></details>}
        <div className="button-row">
          {canWrite && <button className="secondary" onClick={() => begin('profile')} disabled={page.loading}>{t('guild.profile.title')}</button>}
          {canExport && <button className="secondary" disabled={exporting} onClick={exportGuild}>
            {t(exporting ? 'guild.exporting' : 'guild.export')}</button>}
          {canDelete && <button className="danger" onClick={() => begin('disband')} disabled={page.loading}>{t('guild.disband')}</button>}
        </div>
      </div>}
    </Card>
    {draft && (draft.kind === 'disband' ? canDelete : canWrite) && <GuildEditor
      key={draft.kind + ':' + (draft.member?.account_id || '')} draft={draft} action={action}
      close={() => setDraft(null)} changed={changed} conflict={() => {
        setDraft(null);
        setMessage({ key: 'guild.conflict' });
        pager.reset();
        page.refresh();
      }} />}
    {guild && <Card title={t('guild.roster')} action={canWrite && <button className="secondary"
      onClick={() => begin('add')} disabled={page.loading}>{t('guild.addMember')}</button>}>
      <PageStatus page={page} />
      {page.data && <Table headers={['guild.member', 'guild.memberRole', 'guild.joinedAt', ...(canWrite ? ['guild.actions'] : [])].map((key) => t(key))}
        rows={page.data.members.map((member) => <tr key={member.account_id}>
          <td><b>{member.display_name}</b><small className="mono identifier">{member.account_id}</small></td>
          <td><Badge tone={member.role === 'owner' ? 'amber' : 'neutral'}>{formatMessage(t, roleMessage(member.role))}</Badge></td>
          <td>{time(member.joined_at)}</td>
          {canWrite && <td>{member.role !== 'owner' && <div className="button-row guild-member-actions">
            <button className="secondary" onClick={() => begin('role', member)}>{t('guild.changeRole')}</button>
            <button className="secondary" onClick={() => begin('owner', member)}>{t('guild.owner.title')}</button>
            <button className="danger" onClick={() => begin('remove', member)}>{t('guild.removeMember')}</button>
          </div>}</td>}
        </tr>)} />}
      {(pager.previous || page.data?.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data?.next_cursor} label={t('guild.rosterNext')} previousLabel={t('guild.rosterPrevious')} />
      </div>}
    </Card>}
    {guild && <GuildApplicationsPanel guild={guild} api={api} action={action} canWrite={canWrite} refreshKey={refreshKey} />}
    {guild && <GuildBansPanel guild={guild} api={api} action={action} canWrite={canWrite} refreshKey={refreshKey} />}
  </>;
}

export function OperatorGuilds({ api, refreshKey, action, canWrite, canDelete, canExport, selected, open }) {
  const { t } = useLocale();
  const directory = useRef(null);
  const detail = useRef(null);
  const trigger = useRef(null);
  useEffect(() => {
    if (!selected) return;
    detail.current?.focus({ preventScroll: true });
    detail.current?.scrollIntoView({ block: 'start' });
  }, [selected]);

  function choose(id, element) {
    trigger.current = element;
    open(id);
  }

  function close() {
    open('');
    const previous = trigger.current;
    requestAnimationFrame(() => (previous?.isConnected ? previous : directory.current)?.focus());
    trigger.current = null;
  }

  return <>
    <div className="guild-catalog" ref={directory} tabIndex={-1} role="region" aria-label={t('guild.directory')}>
      <Directory api={api} refreshKey={refreshKey} selected={selected} choose={choose} />
      <AccountGuild api={api} refreshKey={refreshKey} selected={selected} choose={choose} />
    </div>
    {selected && <div className="guild-workspace" ref={detail} tabIndex={-1} role="region" aria-label={t('guild.details')}>
      <GuildDetail key={selected} api={api} refreshKey={refreshKey} selected={selected}
        action={action} canWrite={canWrite} canDelete={canDelete} canExport={canExport} close={close} />
    </div>}
  </>;
}
