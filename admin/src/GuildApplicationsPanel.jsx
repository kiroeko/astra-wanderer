import React, { useState } from 'react';
import { Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const accountPattern = '[A-Za-z0-9_.\\u002d]{1,64}';
const formatTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
const labels = { submit: '代为提交入会申请', approve: '通过入会申请', reject: '拒绝入会申请' };
const applicantName = (application) => application.display_name || application.account_id;

function ApplicationForm({ draft, submit, close }) {
  const [error, setError] = useState('');
  return <form className="details guild-editor" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason')).trim();
    if (!reason || [...reason].length > 160) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    const account = String(fields.get('account_id') ?? '').trim();
    setError('');
    submit(reason, account);
  }}>
    {draft.kind === 'submit' ? <label>申请人账号 ID<input name="account_id" maxLength={64} pattern={accountPattern} required autoFocus /></label> :
      <p>{labels[draft.kind]} · {applicantName(draft.application)}</p>}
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
  const choose = (kind, application) => { setMessage(''); setDraft({ kind, application }); };

  function submit(reason, account) {
    const { kind, application } = draft;
    const create = kind === 'submit';
    let person = application?.account_id ?? account;
    if (application?.display_name) person = application.display_name + '（' + person + '）';
    const title = labels[kind];
    action({
      title, target: guild.name + ' · ' + person, path: create ? path : path + '/' + encodeURIComponent(application.id),
      method: create ? 'POST' : 'PATCH', body: create ? { account_id: account, reason } : { decision: kind, reason },
      destructive: kind === 'reject', requestKey: crypto.randomUUID(),
      onSuccess: () => {
        setDraft(null);
        pager.reset();
        return create ? '已代为提交入会申请。' : title + '成功。';
      },
      onError: (failure) => {
        if (failure.status !== 404 && failure.status !== 409) return false;
        setDraft(null);
        setMessage(failure.message);
        pager.reset();
        page.refresh();
        return true;
      },
    });
  }

  return <Card title="入会申请" action={canWrite && <button className="secondary" onClick={() => choose('submit')}>代为申请</button>}>
    {message && <div className="details"><p className="notice error" role="alert">{message}</p></div>}
    {draft && canWrite && <ApplicationForm key={draft.kind + (draft.application?.id || '')} draft={draft} submit={submit}
      close={() => setDraft(null)} />}
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={canWrite ? ['申请人', '申请时间', '操作'] : ['申请人', '申请时间']}
        empty="暂无待处理的入会申请" rows={page.data.applications.map((application) => <tr key={application.id}>
          <td><b>{applicantName(application)}</b>{application.display_name && <small className="mono identifier">{application.account_id}</small>}</td>
          <td>{formatTime.format(new Date(application.created_at))}</td>
          {canWrite && <td><div className="button-row">
            <button className="secondary" onClick={() => choose('approve', application)}>通过申请</button>
            <button className="danger" onClick={() => choose('reject', application)}>拒绝申请</button>
          </div></td>}
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} label="下一页申请" previousLabel="上一页申请" />
      </div>}
    </>}
  </Card>;
}
