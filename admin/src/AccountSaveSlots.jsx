import React, { useState } from 'react';
import { Card, formatTime, PageStatus, Table, usePage } from './OperatorUI.jsx';
import { formatStorageJSON } from './StoragePanel.jsx';

const allSlots = Array.from({ length: 64 }, (_, slot) => slot);
const maxRequestBytes = 32 * 1024;

export function AccountSaveSlots({ account, api, action, canWrite, canDelete, refreshKey }) {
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
    const reason = editor.reason.trim();
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    const body = { revision, reason };
    let payload = deleting ? { body } : null;
    if (!deleting) {
      try {
        JSON.parse(raw);
      } catch {
        setError('请输入有效的 JSON。');
        return;
      }
      // Submit the original JSON text so large numbers retain their exact value.
      const rawBody = `${JSON.stringify(body).slice(0, -1)},"value":${raw}}`;
      if (new TextEncoder().encode(rawBody).length > maxRequestBytes) {
        setError('请求超过 32 KiB。请压缩存档 JSON 后重试。');
        return;
      }
      payload = { rawBody };
    }
    action({
      title: deleting ? '确认删除存档槽' : creating ? '确认创建存档槽' : '确认更新存档槽',
      target: `${account.display_name}（${account.id}）的 ${slot} 号存档槽${revision ? ` · 版本 ${revision}` : ''}`,
      path: `${path}/${slot}`, method: deleting ? 'DELETE' : 'PUT', destructive: deleting,
      requestKey: crypto.randomUUID(), ...payload,
      onSuccess: () => {
        inspect(deleting ? null : slot);
        list.refresh();
        detail.refresh();
        return deleting ? '存档槽已删除。' : '存档槽已保存。';
      },
      onError: (failure) => {
        if (failure.status === 409) {
          setConflict(true);
          return true;
        }
        if (!deleting && failure.status === 400) {
          setError('无法保存此 JSON。请检查字符、数值范围及 16 KiB 的存档上限。');
          return true;
        }
        return false;
      },
    });
  }

  const activeEditor = editor && (deleting ? canDelete : canWrite);
  return <Card title={`${account.display_name} 的云存档`} action={canWrite &&
    <button className="secondary" disabled={!freeSlots.length || creating} onClick={startNew}>新建存档槽</button>}>
    <PageStatus page={list} />
    {slots && <Table headers={['槽号', '更新时间', '操作']} empty="暂无云存档" rows={slots.map((slot) =>
      <tr key={slot.slot} className={selected === slot.slot ? 'selected' : undefined}>
        <td>{slot.slot}</td><td>{formatTime(slot.updated_at)}</td>
        <td><button className="secondary" onClick={() => inspect(slot.slot)} aria-label={`查看 ${slot.slot} 号存档槽`}>查看</button></td>
      </tr>)} />}
    {(selected !== null || activeEditor) && <div className="details storage-detail">
      {selected !== null && <div className="button-row">
        <strong>{selected} 号存档槽</strong>
        <button className="secondary" onClick={() => inspect(null)}>关闭详情</button>
      </div>}
      {!activeEditor && <PageStatus page={detail} />}
      {conflict && <div className="storage-conflict">
        <p className="notice error" role="alert">存档槽已被更新、删除或占用。请读取最新版本后重新提交。</p>
        <button className="secondary" onClick={reloadConflict}>读取最新版本</button>
      </div>}
      {error && <p className="notice error" role="alert">{error}</p>}
      {activeEditor ? <form className="storage-editor" onSubmit={submit}>
        {creating && <label>槽号<select value={editor.slot} disabled={conflict}
          onChange={(event) => update({ slot: Number(event.target.value) })}>
          {(!freeSlots.includes(editor.slot) ? [editor.slot, ...freeSlots] : freeSlots).map((slot) =>
            <option value={slot} key={slot}>{slot}</option>)}
        </select></label>}
        {!deleting && <label>存档 JSON（压缩后最多 16 KiB）<textarea className="mono" value={editor.raw} required rows={10}
          readOnly={conflict} spellCheck={false} onChange={(event) => update({ raw: event.target.value })} /></label>}
        <label>操作原因<input required maxLength={320} value={editor.reason} readOnly={conflict}
          onChange={(event) => update({ reason: event.target.value })} /></label>
        <div className="button-row">
          <button className={deleting ? 'danger' : 'primary'} disabled={conflict}>{deleting ? '删除此版本' : '保存存档槽'}</button>
          <button type="button" className="secondary" onClick={() => inspect(selected)}>取消</button>
        </div>
      </form> : detail.data && <>
        <dl className="key-values"><div><dt>版本</dt><dd className="mono">{detail.data.revision}</dd></div>
          <div><dt>更新时间</dt><dd>{formatTime(detail.data.updated_at)}</dd></div></dl>
        <pre className="storage-json" aria-label="存档 JSON">{formatStorageJSON(detail.data.value_json)}</pre>
        <div className="button-row">
          {canWrite && <button className="primary" onClick={() => startEdit('edit')}>编辑存档槽</button>}
          {canDelete && <button className="danger" onClick={() => startEdit('delete')}>删除存档槽</button>}
        </div>
      </>}
    </div>}
  </Card>;
}
