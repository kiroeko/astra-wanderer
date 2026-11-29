import React, { useState } from 'react';
import { Card, PageStatus, Table, usePage } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { formatStorageJSON } from './storageJson.js';

const allSlots = Array.from({ length: 64 }, (_, slot) => slot);
const maxRequestBytes = 32 * 1024;

export function AccountSaveSlots({ account, api, action, canWrite, canDelete, refreshKey }) {
  const { t, time, number } = useLocale();
  const path = `/v1/admin/accounts/${encodeURIComponent(account.id)}/save-slots`;
  const [selected, setSelected] = useState(null);
  const [editor, setEditor] = useState(null);
  const [conflict, setConflict] = useState(false);
  const [error, setError] = useState('');
  const list = usePage(api, path, refreshKey);
  const detail = usePage(api, selected === null ? null : `${path}/${selected}`, refreshKey);
  const creating = editor?.mode === 'create';
  const deleting = editor?.mode === 'delete';
  const slots = list.data?.slots;
  const freeSlots = slots ? allSlots.filter((slot) => !slots.some((saved) => saved.slot === slot)) : [];

  function inspect(slot) {
    setSelected(slot);
    setEditor(null);
    setConflict(false);
    setError('');
  }

  function startNew() {
    inspect(null);
    setEditor({ mode: 'create', slot: freeSlots[0], revision: '', raw: '{}', reason: '' });
  }

  function startEdit(mode) {
    const { slot, revision, value_json: raw } = detail.data;
    const formatted = mode === 'edit' ? formatStorageJSON(raw) : '';
    setEditor({ mode, slot, revision,
      raw: new TextEncoder().encode(formatted).length <= maxRequestBytes - 2048 ? formatted : raw, reason: '' });
  }

  function update(patch) {
    setError('');
    setEditor((current) => ({ ...current, ...patch }));
  }

  function reloadConflict() {
    inspect(editor.slot);
    list.refresh();
    detail.refresh();
  }

  function submit(event) {
    event.preventDefault();
    if (conflict) return;
    const { slot, revision, raw } = editor;
    const reason = editor.reason.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }
    const body = { revision, reason };
    let payload = deleting ? { body } : null;
    if (!deleting) {
      try {
        JSON.parse(raw);
      } catch {
        setError('saveSlot.invalidJSON');
        return;
      }
      // Submit the original JSON text so large numbers retain their exact value.
      const rawBody = `${JSON.stringify(body).slice(0, -1)},"value":${raw}}`;
      if (new TextEncoder().encode(rawBody).length > maxRequestBytes) {
        setError('saveSlot.tooLarge');
        return;
      }
      payload = { rawBody };
    }
    action({
      title: { key: deleting ? 'saveSlot.deleteTitle' : creating ? 'saveSlot.createTitle' : 'saveSlot.updateTitle' },
      target: { key: revision ? 'saveSlot.targetVersion' : 'saveSlot.target', values: { account: account.display_name, id: account.id, slot, revision } },
      path: `${path}/${slot}`, method: deleting ? 'DELETE' : 'PUT', destructive: deleting,
      requestKey: crypto.randomUUID(), refreshGlobal: false, ...payload,
      onSuccess: () => {
        inspect(deleting ? null : slot);
        list.refresh();
        detail.refresh();
        return { key: deleting ? 'saveSlot.deleted' : 'saveSlot.saved' };
      },
      onError: (failure) => {
        if (failure.status === 409) {
          setConflict(true);
          return true;
        }
        if (!deleting && failure.status === 400) {
          setError('saveSlot.invalidValue');
          return true;
        }
        return false;
      },
    });
  }

  const activeEditor = editor && (deleting ? canDelete : canWrite);
  return <Card title={t('saveSlot.title', { account: account.display_name })} action={canWrite &&
    <button className="secondary" disabled={!freeSlots.length || creating} onClick={startNew}>{t('saveSlot.new')}</button>}>
    <PageStatus page={list} />
    {slots && <Table headers={['saveSlot.number', 'saveSlot.updated', 'common.actions'].map((key) => t(key))}
      empty={t('saveSlot.empty')} rows={slots.map((slot) =>
      <tr key={slot.slot} className={selected === slot.slot ? 'selected' : undefined}>
        <td>{number(slot.slot)}</td><td>{time(slot.updated_at)}</td>
        <td><button className="secondary" onClick={() => inspect(slot.slot)}
          aria-label={t('saveSlot.inspectSlot', { slot: number(slot.slot) })}>{t('saveSlot.inspect')}</button></td>
      </tr>)} />}
    {(selected !== null || activeEditor) && <div className="details storage-detail">
      {selected !== null && <div className="button-row">
        <strong>{t('saveSlot.selected', { slot: number(selected) })}</strong>
        <button className="secondary" onClick={() => inspect(null)}>{t('common.close')}</button>
      </div>}
      {!activeEditor && <PageStatus page={detail} />}
      {conflict && <div className="storage-conflict">
        <p className="notice error" role="alert">{t('saveSlot.conflict')}</p>
        <button className="secondary" onClick={reloadConflict}>{t('saveSlot.reload')}</button>
      </div>}
      {error && <p className="notice error" role="alert">{t(error)}</p>}
      {activeEditor ? <form className="storage-editor" onSubmit={submit}>
        {creating && <label>{t('saveSlot.number')}<select value={editor.slot} disabled={conflict}
          onChange={(event) => update({ slot: Number(event.target.value) })}>
          {(!freeSlots.includes(editor.slot) ? [editor.slot, ...freeSlots] : freeSlots).map((slot) =>
            <option value={slot} key={slot}>{number(slot)}</option>)}
        </select></label>}
        {!deleting && <label>{t('saveSlot.valueLimit')}<textarea className="mono" value={editor.raw} required rows={10}
          readOnly={conflict} spellCheck={false} onChange={(event) => update({ raw: event.target.value })} /></label>}
        <label>{t('account.reason')}<input required maxLength={320} value={editor.reason} readOnly={conflict}
          onChange={(event) => update({ reason: event.target.value })} /></label>
        <div className="button-row">
          <button className={deleting ? 'danger' : 'primary'} disabled={conflict}>{t(deleting ? 'saveSlot.deleteVersion' : 'saveSlot.save')}</button>
          <button type="button" className="secondary" onClick={() => inspect(selected)}>{t('common.cancel')}</button>
        </div>
      </form> : detail.data && <>
        <dl className="key-values"><div><dt>{t('saveSlot.revision')}</dt><dd className="mono">{detail.data.revision}</dd></div>
          <div><dt>{t('saveSlot.updated')}</dt><dd>{time(detail.data.updated_at)}</dd></div></dl>
        <pre className="storage-json" aria-label={t('saveSlot.value')}>{formatStorageJSON(detail.data.value_json)}</pre>
        <div className="button-row">
          {canWrite && <button className="primary" onClick={() => startEdit('edit')}>{t('saveSlot.edit')}</button>}
          {canDelete && <button className="danger" onClick={() => startEdit('delete')}>{t('saveSlot.delete')}</button>}
        </div>
      </>}
    </div>}
  </Card>;
}
