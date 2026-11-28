import React, { useState } from 'react';
import { guildAccountIDs, guildReason, maxGuildAccountInput, maxGuildBatch } from './guildForms.js';
import { Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const formatTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
const labels = { submit: '代为提交入会申请', approve: '通过入会申请', reject: '拒绝入会申请' };
const applicantName = (application) => application.display_name || application.account_id;

function ApplicationForm({ draft, submit, close }) {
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
    {draft.kind === 'submit' ? <label><span id="guild-application-accounts-label">申请人账号 ID</span>
      <textarea name="account_ids" aria-labelledby="guild-application-accounts-label" rows={3} maxLength={maxGuildAccountInput}
        placeholder="每行一个账号 ID，也可用逗号分隔" required autoFocus />
    </label> : <p>{labels[draft.kind]} · {draft.applications ? draft.applications.length + ' 项' : applicantName(draft.application)}</p>}
    <label>操作原因<input name="reason" maxLength={320} required autoFocus={draft.kind !== 'submit'} /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row">
      <button className={draft.kind === 'reject' ? 'danger' : 'primary'}>核对申请操作</button>
      <button className="secondary" type="button" onClick={close}>取消</button>
    </div>
  </form>;
}

export function GuildApplicationsPanel({ guild, api, action, canWrite, refreshKey }) {
  const pager = usePager();
  const path = '/v1/admin/guilds/' + encodeURIComponent(guild.id) + '/applications';
  const page = usePage(api, queryPath(path, { after: pager.cursor }), refreshKey);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState('');
  const [selected, setSelected] = useState(new Map());
  const choose = (next) => { setMessage(''); setDraft(next); };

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
    let target, endpoint = path, body, title = labels[kind];
    if (create) {
      target = batch ? accounts.length + ' 个账号' : accounts[0];
      if (batch) endpoint += '/batch';
      body = batch ? { account_ids: accounts, reason } : { account_id: accounts[0], reason };
    } else if (applications) {
      target = applications.length + ' 项申请';
      body = { application_ids: applications.map(({ id }) => id), decision: kind, reason };
      title = '批量' + title;
    } else {
      target = application.display_name ? application.display_name + '（' + application.account_id + '）' : application.account_id;
      endpoint += '/' + encodeURIComponent(application.id);
      body = { decision: kind, reason };
    }
    action({
      title, target: guild.name + ' · ' + target, path: endpoint, method: create ? 'POST' : 'PATCH', body,
      destructive: kind === 'reject', requestKey: crypto.randomUUID(),
      onSuccess: (result) => {
        setDraft(null);
        setSelected(new Map());
        pager.reset();
        if (!create) return title + '成功。';
        return batch ? '已代为提交 ' + result.applications.length + ' 项入会申请。' : '已代为提交入会申请。';
      },
      onError: (failure) => {
        if (failure.status !== 404 && failure.status !== 409) return false;
        setDraft(null);
        setSelected(new Map());
        setMessage(failure.message);
        pager.reset();
        page.refresh();
        return true;
      },
    });
  }

  return <Card title="入会申请" action={canWrite && <button className="secondary" onClick={() => choose({ kind: 'submit' })}>代为申请</button>}>
    {message && <div className="details"><p className="notice error" role="alert">{message}</p></div>}
    {draft && canWrite && <ApplicationForm key={draft.kind + (draft.application?.id || String(Boolean(draft.applications)))}
      draft={draft} submit={submit}
      close={() => setDraft(null)} />}
    <PageStatus page={page} />
    {page.data && <>
      {canWrite && selected.size > 0 && <div className="details">
        <div className="button-row">
          <span role="status">已选 {selected.size} 项</span>
          <button className="secondary" onClick={() => choose({ kind: 'approve', applications: [...selected.values()] })}>通过选中项</button>
          <button className="danger" onClick={() => choose({ kind: 'reject', applications: [...selected.values()] })}>拒绝选中项</button>
          <button className="secondary" onClick={() => setSelected(new Map())}>清除选择</button>
        </div>
      </div>}
      <Table headers={canWrite ? ['选择', '申请人', '申请时间', '操作'] : ['申请人', '申请时间']}
        empty="暂无待处理的入会申请" rows={page.data.applications.map((application) => <tr key={application.id}>
          {canWrite && <td><input aria-label={'选择 ' + applicantName(application)} className="guild-application-selection"
            type="checkbox" checked={selected.has(application.id)} disabled={selected.size >= maxGuildBatch && !selected.has(application.id)}
            onChange={() => toggle(application)} /></td>}
          <td><b>{applicantName(application)}</b>{application.display_name && <small className="mono identifier">{application.account_id}</small>}</td>
          <td>{formatTime.format(new Date(application.created_at))}</td>
          {canWrite && <td><div className="button-row">
            <button className="secondary" onClick={() => choose({ kind: 'approve', application })}>通过申请</button>
            <button className="danger" onClick={() => choose({ kind: 'reject', application })}>拒绝申请</button>
          </div></td>}
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} label="下一页申请" previousLabel="上一页申请" />
      </div>}
    </>}
  </Card>;
}
