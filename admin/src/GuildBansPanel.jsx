import React, { useState } from 'react';
import { guildAccountIDs, guildReason, maxGuildAccountInput, maxGuildBanSeconds } from './guildForms.js';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const formatTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
const banName = (ban) => ban.display_name || ban.account_id;

function BanForm({ draft, submit, close }) {
  const [error, setError] = useState('');
  return <form className="details guild-editor" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    try {
      const reason = guildReason(fields.get('reason'));
      if (draft.ban) {
        submit({ reason });
      } else {
        const duration = Number(fields.get('duration_seconds'));
        if (!Number.isInteger(duration) || duration < 0 || duration > maxGuildBanSeconds) {
          throw new Error('请输入 0 至 31536000 秒。0 表示永久。');
        }
        submit({ account_ids: guildAccountIDs(fields.get('account_ids')), duration_seconds: duration, reason });
      }
      setError('');
    } catch (failure) { setError(failure.message); }
  }}>
    {draft.ban ? <p>解除 {banName(draft.ban)} 的公会封禁</p> : <>
      <label><span id="guild-ban-accounts-label">封禁账号 ID</span><textarea name="account_ids" rows={3} maxLength={maxGuildAccountInput}
        aria-labelledby="guild-ban-accounts-label" placeholder="每行一个账号 ID，也可用逗号分隔" required autoFocus /></label>
      <label>封禁秒数（0 为永久）<input name="duration_seconds" type="number" min={0} max={maxGuildBanSeconds}
        defaultValue={0} step="1" required /></label>
    </>}
    <label>操作原因<input name="reason" maxLength={320} required autoFocus={Boolean(draft.ban)} /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row">
      <button className={draft.ban ? 'primary' : 'danger'}>核对封禁操作</button>
      <button className="secondary" type="button" onClick={close}>取消</button>
    </div>
  </form>;
}

export function GuildBansPanel({ guild, api, action, canWrite, refreshKey }) {
  const pager = usePager();
  const path = '/v1/admin/guilds/' + encodeURIComponent(guild.id) + '/bans';
  const page = usePage(api, queryPath(path, { after: pager.cursor }), refreshKey);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState('');
  const choose = (ban) => { setMessage(''); setDraft({ ban }); };

  function submit(body) {
    const { ban } = draft;
    const title = ban ? '解除公会封禁' : '封禁公会账号';
    const expiry = body.duration_seconds > 0 ? body.duration_seconds + ' 秒' : '永久';
    const target = ban ? banName(ban) + '（' + ban.account_id + '）' : body.account_ids.length + ' 个账号 · ' + expiry;
    action({
      title, target: guild.name + ' · ' + target, path: ban ? path + '/' + encodeURIComponent(ban.account_id) : path,
      method: ban ? 'DELETE' : 'POST', body, destructive: !ban, requestKey: crypto.randomUUID(),
      onSuccess: () => {
        setDraft(null);
        pager.reset();
        return title + '成功。';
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

  return <Card title="公会封禁" action={canWrite && <button className="danger" onClick={() => choose(null)}>封禁账号</button>}>
    {message && <div className="details"><p className="notice error" role="alert">{message}</p></div>}
    {draft && canWrite && <BanForm key={draft.ban?.account_id || 'new-ban'} draft={draft} submit={submit} close={() => setDraft(null)} />}
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={canWrite ? ['账号', '封禁时间', '失效时间', '操作'] : ['账号', '封禁时间', '失效时间']}
        empty="暂无有效公会封禁" rows={page.data.bans.map((ban) => <tr key={ban.account_id}>
          <td><b>{banName(ban)}</b>{ban.display_name && <small className="mono identifier">{ban.account_id}</small>}</td>
          <td>{formatTime.format(new Date(ban.banned_at))}</td>
          <td>{ban.expires_at ? formatTime.format(new Date(ban.expires_at)) : <Badge>永久</Badge>}</td>
          {canWrite && <td><button className="secondary" onClick={() => choose(ban)}>解除封禁</button></td>}
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} label="下一页封禁" previousLabel="上一页封禁" />
      </div>}
    </>}
  </Card>;
}
