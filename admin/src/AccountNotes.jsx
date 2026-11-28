import React, { useState } from 'react';
import { Card, formatTime, PageStatus, Pagination, Table, usePage, usePager } from './OperatorUI.jsx';

const notePageSize = 100;

export function AccountNotes({ account, api, action, canWrite, canDelete, refreshKey }) {
  const [open, setOpen] = useState(false);
  const [body, setBody] = useState('');
  const [error, setError] = useState('');
  const pager = usePager();
  const path = `/v1/admin/accounts/${encodeURIComponent(account.id)}/notes`;
  const page = usePage(api, open ? path + (pager.cursor ? `?before=${encodeURIComponent(pager.cursor)}` : '') : null, refreshKey);

  function addNote(event) {
    event.preventDefault();
    const note = body.trim();
    if (!note || [...note].length > 2048) {
      setError('备注需要 1 至 2048 个字符。');
      return;
    }
    setError('');
    action({ title: '添加客服备注', target: `${account.display_name}（${account.id}）`, path, method: 'POST', body: { body: note },
      requestKey: crypto.randomUUID(), onSuccess: () => {
        setBody('');
        pager.reset();
        return '已添加客服备注。';
      } });
  }

  function deleteNote(note) {
    action({ title: '删除客服备注', target: `${account.display_name} · ${formatTime(note.created_at)} · 备注 ${note.id}`,
      path: `${path}/${encodeURIComponent(note.id)}`, method: 'DELETE', destructive: true,
      onSuccess: () => { page.refresh(); return '已删除客服备注。'; } });
  }

  return <Card title="客服备注" action={!open && <button className="secondary" onClick={() => setOpen(true)}>查看备注</button>}>
    {open && <>
      {canWrite && <form className="details account-editor" onSubmit={addNote}>
        <label>备注内容<textarea name="note" rows={3} value={body} maxLength={4096} required
          onChange={(event) => setBody(event.target.value)} /></label>
        {error && <p className="notice error" role="alert">{error}</p>}
        <button className="primary">核对备注</button>
      </form>}
      <PageStatus page={page} />
      {page.data && <>
        <Table headers={['时间', '经手人', '内容', ...(canDelete ? ['操作'] : [])]} empty="暂无客服备注"
          rows={page.data.map((note) => <tr key={note.id}>
            <td>{formatTime(note.created_at)}</td><td className="mono identifier">{note.author_id}</td>
            <td className="message-body">{note.body}</td>
            {canDelete && <td><button className="danger" onClick={() => deleteNote(note)}>删除备注</button></td>}
          </tr>)} />
        {(pager.previous || page.data.length === notePageSize) && <div className="details account-pages">
          <Pagination pager={pager} next={page.data.length === notePageSize ? page.data.at(-1).id : undefined}
            label="下一页备注" previousLabel="上一页备注" />
        </div>}
      </>}
    </>}
  </Card>;
}
