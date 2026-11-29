import React, { useState } from 'react';
import { guildAccountIDs, guildReason, maxGuildAccountInput, maxGuildBatch } from './guildForms.js';
import { Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const applicantName = (application) => application.display_name || application.account_id;

function ApplicationForm({ draft, submit, close }) {
  const { t, number } = useLocale();
  const [error, setError] = useState('');
  return <form className="details guild-editor" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    try {
      const reason = guildReason(fields.get('reason'));
      const accounts = draft.kind === 'submit' ? guildAccountIDs(fields.get('account_ids')) : [];
      setError('');
      submit(reason, accounts);
    } catch (failure) {
      setError(failure.message);
    }
  }}>
    {draft.kind === 'submit' ? <label>{t('guild.applicantIds')}
      <textarea name="account_ids" rows={3} maxLength={maxGuildAccountInput}
        placeholder={t('guild.accountListHint')} required autoFocus />
    </label> : <p>{t('guild.target', { guild: t('guild.application.' + draft.kind),
      detail: draft.applications ? t('guild.applicationCount', { count: number(draft.applications.length) })
        : applicantName(draft.application) })}</p>}
    <label>{t('guild.reason')}<input name="reason" maxLength={320} required autoFocus={draft.kind !== 'submit'} /></label>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row">
      <button className={draft.kind === 'reject' ? 'danger' : 'primary'}>{t('guild.applicationReview')}</button>
      <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button>
    </div>
  </form>;
}

export function GuildApplicationsPanel({ guild, api, action, canWrite, refreshKey }) {
  const { t, time, number, errorText } = useLocale();
  const pager = usePager();
  const path = '/v1/admin/guilds/' + encodeURIComponent(guild.id) + '/applications';
  const page = usePage(api, queryPath(path, { after: pager.cursor }), refreshKey);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState(null);
  const [selected, setSelected] = useState(new Map());
  const choose = (next) => { setMessage(null); setDraft(next); };

  function toggle(application) {
    setSelected((previous) => {
      const next = new Map(previous);
      if (!next.delete(application.id) && next.size < maxGuildBatch) next.set(application.id, application);
      return next;
    });
  }

  function submit(reason, accounts) {
    const { kind, application, applications } = draft;
    const create = kind === 'submit';
    const batch = accounts.length > 1 || Boolean(applications);
    let target, endpoint = path, body;
    const title = { key: 'guild.application.' + kind + (batch ? 'Batch' : '') };
    if (create) {
      target = batch ? { key: 'guild.accountCount', values: { count: number(accounts.length) } } : accounts[0];
      if (batch) endpoint += '/batch';
      body = batch ? { account_ids: accounts, reason } : { account_id: accounts[0], reason };
    } else if (applications) {
      target = { key: 'guild.applicationCount', values: { count: number(applications.length) } };
      body = { application_ids: applications.map(({ id }) => id), decision: kind, reason };
    } else {
      target = application.display_name ? { key: 'guild.namedId', values: { name: application.display_name, id: application.account_id } }
        : application.account_id;
      endpoint += '/' + encodeURIComponent(application.id);
      body = { decision: kind, reason };
    }
    action({
      title,
      target: { key: 'guild.target', values: { guild: guild.name, detail: target } },
      path: endpoint,
      method: create ? 'POST' : 'PATCH',
      body,
      destructive: kind === 'reject',
      requestKey: crypto.randomUUID(),
      onSuccess: (result) => {
        setDraft(null);
        setSelected(new Map());
        pager.reset();
        if (!create) return { key: 'guild.application.' + kind + 'Saved' };
        return batch ? { key: 'guild.application.submittedBatch', values: { count: number(result.applications.length) } }
          : { key: 'guild.application.submitted' };
      },
      onError: (failure) => {
        if (failure.status !== 404 && failure.status !== 409) return false;
        setDraft(null);
        setSelected(new Map());
        setMessage(failure);
        pager.reset();
        page.refresh();
        return true;
      },
    });
  }

  return <Card title={t('guild.applications')} action={canWrite &&
    <button className="secondary" onClick={() => choose({ kind: 'submit' })}>{t('guild.applyFor')}</button>}>
    {message && <div className="details"><p className="notice error" role="alert">{errorText(message)}</p></div>}
    {draft && canWrite && <ApplicationForm key={draft.kind + (draft.application?.id || String(Boolean(draft.applications)))}
      draft={draft} submit={submit} close={() => setDraft(null)} />}
    <PageStatus page={page} />
    {page.data && <>
      {canWrite && selected.size > 0 && <div className="details">
        <div className="button-row">
          <span role="status">{t('guild.selectionCount', { count: number(selected.size) })}</span>
          <button className="secondary" onClick={() => choose({ kind: 'approve', applications: [...selected.values()] })}>
            {t('guild.approveSelected')}</button>
          <button className="danger" onClick={() => choose({ kind: 'reject', applications: [...selected.values()] })}>
            {t('guild.rejectSelected')}</button>
          <button className="secondary" onClick={() => setSelected(new Map())}>{t('guild.clearSelection')}</button>
        </div>
      </div>}
      <Table headers={(canWrite ? ['guild.select', 'guild.applicant', 'guild.applicationAt', 'guild.actions']
        : ['guild.applicant', 'guild.applicationAt']).map((key) => t(key))}
        empty={t('guild.noApplications')} rows={page.data.applications.map((application) => <tr key={application.id}>
          {canWrite && <td><input aria-label={t('guild.selectApplicant', { name: applicantName(application) })} className="guild-application-selection"
            type="checkbox" checked={selected.has(application.id)} disabled={selected.size >= maxGuildBatch && !selected.has(application.id)}
            onChange={() => toggle(application)} /></td>}
          <td><b>{applicantName(application)}</b>{application.display_name && <small className="mono identifier">{application.account_id}</small>}</td>
          <td>{time(application.created_at)}</td>
          {canWrite && <td><div className="button-row">
            <button className="secondary" onClick={() => choose({ kind: 'approve', application })}>{t('guild.application.approve')}</button>
            <button className="danger" onClick={() => choose({ kind: 'reject', application })}>{t('guild.application.reject')}</button>
          </div></td>}
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} label={t('guild.applicationNext')} previousLabel={t('guild.applicationPrevious')} />
      </div>}
    </>}
  </Card>;
}
