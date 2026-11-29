import React, { useState } from 'react';
import { Card, PageStatus, Pagination, Table, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const notePageSize = 100;

export function AccountNotes({ account, api, action, canWrite, canDelete, refreshKey }) {
  const { t, time } = useLocale();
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
      setError('accountNote.invalid');
      return;
    }
    setError('');
    action({ title: { key: 'accountNote.add' }, target: `${account.display_name} · ${account.id}`, path, method: 'POST', body: { body: note },
      requestKey: crypto.randomUUID(), refreshGlobal: false, onSuccess: () => {
        setBody('');
        pager.reset();
        page.refresh();
        return { key: 'accountNote.added' };
      } });
  }

  function deleteNote(note) {
    action({ title: { key: 'accountNote.delete' },
      target: { key: 'accountNote.target', values: { account: account.display_name, id: note.id } },
      path: `${path}/${encodeURIComponent(note.id)}`, method: 'DELETE', destructive: true, refreshGlobal: false,
      onSuccess: () => { page.refresh(); return { key: 'accountNote.deleted' }; } });
  }

  return <Card title={t('accountNote.title')} action={!open && <button className="secondary" onClick={() => setOpen(true)}>{t('accountNote.open')}</button>}>
    {open && <>
      {canWrite && <form className="details account-editor" onSubmit={addNote}>
        <label>{t('accountNote.body')}<textarea name="note" rows={3} value={body} maxLength={4096} required
          onChange={(event) => setBody(event.target.value)} /></label>
        {error && <p className="notice error" role="alert">{t(error)}</p>}
        <button className="primary">{t('accountNote.review')}</button>
      </form>}
      <PageStatus page={page} />
      {page.data && <>
        <Table headers={['accountNote.time', 'accountNote.author', 'accountNote.body', ...(canDelete ? ['common.actions'] : [])].map((key) => t(key))}
          empty={t('accountNote.empty')}
          rows={page.data.map((note) => <tr key={note.id}>
            <td>{time(note.created_at)}</td><td className="mono identifier">{note.author_id}</td>
            <td className="message-body">{note.body}</td>
            {canDelete && <td><button className="danger" onClick={() => deleteNote(note)}>{t('accountNote.delete')}</button></td>}
          </tr>)} />
        {(pager.previous || page.data.length === notePageSize) && <div className="details account-pages">
          <Pagination pager={pager} next={page.data.length === notePageSize ? page.data.at(-1).id : undefined} />
        </div>}
      </>}
    </>}
  </Card>;
}
