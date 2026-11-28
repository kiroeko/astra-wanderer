import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Badge, Card, Table } from './OperatorUI.jsx';
import { StorageCollectionGrants } from './StorageCollectionGrants.jsx';
import { OperatorStorageImport } from './OperatorStorageImport.jsx';
import { CollectionSelect, StorageFilters, emptyFilters, searchOptions } from './StorageFilters.jsx';

const base = '/v1/admin/storage';
const readLabels = ['继承集合', '仅账号本人', '仅服务端'];
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const systemOwner = '@system';
const objectID = ({ collection, owner_id, key }) => `${collection}/${owner_id}/${key}`;
const objectPath = ({ collection, owner_id, key }) =>
  `${base}/objects/${[collection, owner_id, key].map(encodeURIComponent).join('/')}`;

export function formatStorageJSON(text) {
  if (typeof JSON.rawJSON !== 'function') return text;
  return JSON.stringify(JSON.parse(text, (_key, value, context) =>
    typeof value === 'number' ? JSON.rawJSON(context.source) : value), null, 2);
}

function StorageEditor({ editor, collections, update, onSubmit, cancel, conflicted, policyAccess }) {
  const creating = editor.mode === 'create';
  const deleting = editor.mode === 'delete';
  const system = editor.owner_id === systemOwner;
  return <form className="storage-editor" onSubmit={onSubmit}>
    {creating && <div className="storage-fields">
      <CollectionSelect value={editor.collection} collections={collections} required onChange={(collection) => update({ collection })} />
      {!system && <label>拥有者账号 ID<input value={editor.owner_id} required pattern={keyPattern} maxLength={64}
        onChange={(event) => update({ owner_id: event.target.value })} /></label>}
      <label className="storage-checkbox"><input type="checkbox" checked={system}
        onChange={(event) => update({ owner_id: event.target.checked ? systemOwner : '' })} />系统对象</label>
      <label>新对象键<input value={editor.key} required pattern={keyPattern} maxLength={64}
        onChange={(event) => update({ key: event.target.value })} /></label>
    </div>}
    {!deleting && <>
      <label>存档 JSON<textarea aria-label="存档 JSON" className="mono" value={editor.raw} required rows={12}
        spellCheck={false} onChange={(event) => update({ raw: event.target.value })} /></label>
      {policyAccess && !system && <div className="storage-fields">
        <label>玩家读取权限<select aria-label="玩家读取权限" value={editor.read_access}
          onChange={(event) => update({ read_access: Number(event.target.value) })}>
          {readLabels.map((label, value) => <option key={label} value={value}>{label}</option>)}
        </select></label>
        <label className="storage-checkbox"><input type="checkbox" checked={editor.server_write_only}
          onChange={(event) => update({ server_write_only: event.target.checked })} />限制为服务端写入</label>
      </div>}
    </>}
    <label>操作原因<input value={editor.reason} onChange={(event) => update({ reason: event.target.value })} required maxLength={320} /></label>
    <div className="button-row"><button className={deleting ? 'danger' : 'primary'} disabled={conflicted}>
      {deleting ? '删除此版本' : creating ? '创建存档' : '保存修改'}</button>
      <button type="button" className="secondary" onClick={cancel}>取消</button>
    </div>
  </form>;
}

export function StoragePanel({ api, manageGrants, importEnabled, action, refreshKey }) {
  const [collections, setCollections] = useState([]);
  const [collectionError, setCollectionError] = useState('');
  const [filters, setFilters] = useState(emptyFilters);
  const [search, setSearch] = useState({});
  const [page, setPage] = useState({ objects: [], next: null, busy: true, error: '' });
  const [searchError, setSearchError] = useState('');
  const [detail, setDetail] = useState(null);
  const [editor, setEditor] = useState(null);
  const [editError, setEditError] = useState('');
  const [conflict, setConflict] = useState(null);
  const listVersion = useRef(0);
  const detailVersion = useRef(0);
  const detailPanel = useRef(null);
  const creating = editor?.mode === 'create';
  const detailAccess = collections.find(({ key }) => key === detail?.ref.collection);
  const creatable = collections.filter(({ can_create }) => can_create);
  const writeCollections = collections.filter(({ can_update }) => can_update);
  const selectedID = detail && detailAccess ? objectID(detail.ref) : creating ? 'create' : '';

  useEffect(() => {
    let active = true;
    setCollectionError('');
    api(`${base}/collections`).then((result) => {
      if (active) setCollections(result.collections);
    }).catch((error) => { if (active) setCollectionError(error.message); });
    return () => { active = false; };
  }, [api, refreshKey]);

  const loadPage = useCallback(async (options, after) => {
    const version = ++listVersion.current;
    setPage((current) => ({ objects: after ? current.objects : [], next: after, busy: true, error: '' }));
    try {
      const params = new URLSearchParams();
      if (options.owner_id) params.set('owner_id', options.owner_id);
      let result;
      if (options.query) {
        result = await api(`${base}/${encodeURIComponent(options.collection)}/query?${params}`, {
          method: 'POST', rawBody: options.query(after),
        });
      } else {
        if (options.collection) params.set('collection', options.collection);
        if (options.key) params.set('key', options.key);
        if (after) params.set('after', after);
        result = await api(`${base}/objects?${params}`);
      }
      if (version !== listVersion.current) return;
      setPage((current) => ({ objects: after ? [...current.objects, ...result.objects] : result.objects,
        next: result.next ?? null, busy: false, error: '' }));
    } catch (error) {
      if (version === listVersion.current) setPage((current) => ({ ...current, busy: false, error: error.message }));
    }
  }, [api]);

  useEffect(() => {
    loadPage(search);
    return () => { listVersion.current++; };
  }, [loadPage, search, refreshKey]);

  useEffect(() => {
    if (!selectedID) return;
    detailPanel.current?.focus({ preventScroll: true });
    detailPanel.current?.scrollIntoView({ block: 'nearest' });
  }, [selectedID]);

  function closeDetail() {
    detailVersion.current++;
    setDetail(null);
    setEditor(null);
    setConflict(null);
    setEditError('');
  }

  async function inspect({ collection, owner_id, key }) {
    closeDetail();
    const version = detailVersion.current;
    const ref = { collection, owner_id, key };
    setDetail({ ref });
    try {
      const object = await api(objectPath(ref));
      if (version === detailVersion.current) setDetail({ ref, object, raw: formatStorageJSON(object.value_json) });
    } catch (error) {
      if (version === detailVersion.current) setDetail({ ref, error: error.message });
    }
  }

  function runSearch(indexes) {
    try {
      setSearch(searchOptions(filters, indexes));
      setSearchError('');
    } catch (error) { setSearchError(error.message); }
  }

  function startCreate() {
    closeDetail();
    setEditor({ mode: 'create', collection: creatable.some(({ key }) => key === search.collection) ? search.collection : '',
      owner_id: search.owner_id || '', key: '',
      raw: '{}', reason: '', read_access: 0, server_write_only: false });
  }

  function startEdit(mode) {
    setConflict(null);
    setEditError('');
    setEditor({ ...detail.ref, ...detail.object.policy, mode, raw: detail.raw, reason: '' });
  }

  function cancelEdit() {
    setConflict(null);
    setEditError('');
    setEditor(null);
  }

  function updateEditor(change) {
    setEditor((current) => ({ ...current, ...change }));
    setEditError('');
  }

  function mutate(event) {
    event.preventDefault();
    if (conflict) return;
    const { collection, owner_id, key } = editor;
    const ref = { collection, owner_id, key };
    const revision = creating ? '' : detail.object.revision;
    const reason = editor.reason.trim();
    if (!reason || Array.from(reason).length > 160) { setEditError('请输入 1–160 个字符的操作原因。'); return; }

    const deleting = editor.mode === 'delete';
    let payload = { body: { revision, reason } };
    if (!deleting) {
      try {
        const value = JSON.parse(editor.raw);
        if (value === null || typeof value !== 'object' || Array.isArray(value)) throw new Error();
      } catch { setEditError('存档内容必须是有效的 JSON 对象。'); return; }
      const metadata = { revision, reason };
      const previous = detail?.object?.policy || { read_access: 0, server_write_only: false };
      if (creating && owner_id === systemOwner) {
        metadata.policy = { read_access: 2, server_write_only: true };
      } else if ((creating || detailAccess?.can_create) && (editor.read_access !== previous.read_access || editor.server_write_only !== previous.server_write_only)) {
        metadata.policy = { read_access: editor.read_access, server_write_only: editor.server_write_only };
      }
      // Embed the original input so large integers and decimals retain their exact text.
      payload = { rawBody: `${JSON.stringify(metadata).slice(0, -1)},"value":${editor.raw}}` };
    }
    action({
      title: deleting ? '确认删除存档' : creating ? '确认创建存档' : '确认修改存档',
      target: `${objectID(ref)}${revision ? ` · 版本 ${revision}` : ''}`,
      destructive: deleting,
      path: objectPath(ref), method: deleting ? 'DELETE' : 'PUT', requestKey: crypto.randomUUID(), ...payload,
      onSuccess: () => {
        if (deleting) closeDetail();
        else inspect(ref);
        return deleting ? '存档已删除。' : '存档已保存。';
      },
      onError: (error) => {
        if (error.status !== 409) return false;
        setConflict(ref);
        return true;
      },
    });
  }

  const activeEditor = editor && (editor.mode === 'delete' ? detailAccess?.can_delete : creating ? creatable.length > 0 : detailAccess?.can_update);
  return <div className={selectedID ? 'split' : ''}>
    <div>
    <Card title="存档对象" action={creatable.length > 0 && <button className="secondary" onClick={startCreate}>新建存档</button>}>
      <StorageFilters filters={filters} change={(change) => setFilters((current) => ({ ...current, ...change }))}
        collections={collections} onSearch={runSearch} busy={page.busy} systemAccess={creatable.length > 0} />
      {importEnabled && writeCollections.length > 0 && <OperatorStorageImport api={api} collections={writeCollections}
        onImported={() => { loadPage(search); if (detail) inspect(detail.ref); }} />}
      {(collectionError || searchError || page.error) && <div className="details">
        <p className="notice error" role="alert">{collectionError || searchError || page.error}</p></div>}
      <Table headers={['存档', '拥有者', '操作']} empty={page.busy ? '正在读取存档…' : '暂无匹配存档'} rows={page.objects.map((object) =>
        <tr key={objectID(object)} className={selectedID === objectID(object) ? 'selected' : ''}>
          <td className="storage-row-key"><strong>{object.key}</strong><small>{object.collection}</small></td>
          <td><span className="mono identifier">{object.owner_id === systemOwner ? '系统' : object.owner_id}</span></td>
          <td><button className="secondary" onClick={() => inspect(object)} aria-label={`查看 ${objectID(object)}`}>查看</button></td>
        </tr>)} />
      {page.next && <div className="details storage-pagination">
        <button className="secondary" disabled={page.busy} onClick={() => loadPage(search, page.next)}>加载下一页</button>
      </div>}
    </Card>
    {manageGrants && <StorageCollectionGrants api={api} collections={collections} action={action} refreshKey={refreshKey} />}
    </div>
    {selectedID && <div ref={detailPanel} tabIndex={-1}>
      <Card title={creating ? '新建存档' : '存档详情'} action={<button className="secondary" onClick={closeDetail}>关闭</button>}>
        <div className="details storage-detail">
          {detail && <><strong className="mono storage-reference">{objectID(detail.ref)}</strong>
            {detail.object && <dl className="key-values">
              <div><dt>版本</dt><dd className="mono">{detail.object.revision}</dd></div>
              <div><dt>格式</dt><dd>v{detail.object.format_version}</dd></div>
              <div><dt>玩家读取</dt><dd><Badge>{readLabels[detail.object.policy.read_access]}</Badge></dd></div>
              {detail.object.policy.server_write_only && <div><dt>玩家写入</dt><dd><Badge>仅服务端</Badge></dd></div>}
            </dl>}
          </>}
          {conflict && <div className="storage-conflict">
            <p className="notice error" role="alert">存档版本已变化或对象已存在。请读取最新版本并重新核对。</p>
            <button className="secondary" onClick={() => inspect(conflict)}>读取最新版本</button>
          </div>}
          {editError && <p className="notice error" role="alert">{editError}</p>}
          {detail?.error && <><p className="notice error" role="alert">{detail.error}</p>
            <button className="secondary" onClick={() => inspect(detail.ref)}>重新读取</button></>}
          {detail && !detail.object && !detail.error && <p role="status">正在读取存档…</p>}
          {activeEditor ? <StorageEditor editor={editor} collections={creatable} update={updateEditor}
            policyAccess={creating || detailAccess?.can_create}
            onSubmit={mutate} cancel={creating ? closeDetail : cancelEdit} conflicted={Boolean(conflict)} />
            : detail?.object && <>
              <pre className="storage-json" aria-label="存档 JSON">{detail.raw}</pre>
              <div className="button-row">
                {detailAccess?.can_update && <button className="primary" onClick={() => startEdit('edit')}>编辑存档</button>}
                {detailAccess?.can_delete && <button className="danger" onClick={() => startEdit('delete')}>删除存档</button>}
              </div>
            </>}
        </div>
      </Card>
    </div>}
  </div>;
}
