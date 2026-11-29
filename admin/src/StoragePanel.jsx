import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Badge, Card, Table } from './OperatorUI.jsx';
import { StorageCollectionGrants } from './StorageCollectionGrants.jsx';
import { OperatorStorageImport } from './OperatorStorageImport.jsx';
import { CollectionSelect, StorageFilters, emptyFilters, searchOptions } from './StorageFilters.jsx';
import { formatStorageJSON } from './storageJson.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const base = '/v1/admin/storage';
const readLabels = ['storage.read.collection', 'storage.read.owner', 'storage.read.server'];
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const systemOwner = '@system';
const objectID = ({ collection, owner_id, key }) => `${collection}/${owner_id}/${key}`;
const objectPath = ({ collection, owner_id, key }) =>
  `${base}/objects/${[collection, owner_id, key].map(encodeURIComponent).join('/')}`;

function StorageEditor({ editor, collections, update, onSubmit, cancel, conflicted, policyAccess }) {
  const { t } = useLocale();
  const creating = editor.mode === 'create';
  const deleting = editor.mode === 'delete';
  const system = editor.owner_id === systemOwner;
  return <form className="storage-editor" onSubmit={onSubmit}>
    {creating && <div className="storage-fields">
      <CollectionSelect value={editor.collection} collections={collections} required onChange={(collection) => update({ collection })} />
      {!system && <label>{t('storage.ownerId')}<input value={editor.owner_id} required pattern={keyPattern} maxLength={64}
        onChange={(event) => update({ owner_id: event.target.value })} /></label>}
      <label className="storage-checkbox"><input type="checkbox" checked={system}
        onChange={(event) => update({ owner_id: event.target.checked ? systemOwner : '' })} />{t('storage.systemObject')}</label>
      <label>{t('storage.newKey')}<input value={editor.key} required pattern={keyPattern} maxLength={64}
        onChange={(event) => update({ key: event.target.value })} /></label>
    </div>}
    {!deleting && <>
      <label>{t('storage.json')}<textarea aria-label={t('storage.json')} className="mono" value={editor.raw} required rows={12}
        spellCheck={false} onChange={(event) => update({ raw: event.target.value })} /></label>
      {policyAccess && !system && <div className="storage-fields">
        <label>{t('storage.readPolicy')}<select aria-label={t('storage.readPolicy')} value={editor.read_access}
          onChange={(event) => update({ read_access: Number(event.target.value) })}>
          {readLabels.map((label, value) => <option key={label} value={value}>{t(label)}</option>)}
        </select></label>
        <label className="storage-checkbox"><input type="checkbox" checked={editor.server_write_only}
          onChange={(event) => update({ server_write_only: event.target.checked })} />{t('storage.serverOnly')}</label>
      </div>}
    </>}
    <label>{t('storage.reason')}<input value={editor.reason} onChange={(event) => update({ reason: event.target.value })} required maxLength={320} /></label>
    <div className="button-row"><button className={deleting ? 'danger' : 'primary'} disabled={conflicted}>
      {t(deleting ? 'storage.deleteVersion' : creating ? 'storage.create' : 'storage.save')}</button>
      <button type="button" className="secondary" onClick={cancel}>{t('common.cancel')}</button>
    </div>
  </form>;
}

export function StoragePanel({ api, manageGrants, importEnabled, action, refreshKey }) {
  const { t, errorText } = useLocale();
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
    }).catch((error) => { if (active) setCollectionError(error); });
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
      if (version === listVersion.current) setPage((current) => ({ ...current, busy: false, error }));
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
      if (version === detailVersion.current) setDetail({ ref, error });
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
    const reason = editor.reason.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) { setEditError('account.invalidReason'); return; }

    const deleting = editor.mode === 'delete';
    let payload = { body: { revision, reason } };
    if (!deleting) {
      try {
        const value = JSON.parse(editor.raw);
        if (value === null || typeof value !== 'object' || Array.isArray(value)) throw new Error();
      } catch { setEditError('storage.invalidJSON'); return; }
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
      title: { key: deleting ? 'storage.deleteTitle' : creating ? 'storage.createTitle' : 'storage.updateTitle' },
      target: revision ? { key: 'storage.reviewVersion', values: { object: objectID(ref), revision } } : objectID(ref),
      destructive: deleting,
      path: objectPath(ref), method: deleting ? 'DELETE' : 'PUT', requestKey: crypto.randomUUID(), ...payload,
      onSuccess: () => {
        if (deleting) closeDetail();
        else inspect(ref);
        return { key: deleting ? 'storage.deleted' : 'storage.saved' };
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
    <Card title={t('storage.objects')} action={creatable.length > 0 && <button className="secondary" onClick={startCreate}>{t('storage.new')}</button>}>
      <StorageFilters filters={filters} change={(change) => setFilters((current) => ({ ...current, ...change }))}
        collections={collections} onSearch={runSearch} busy={page.busy} systemAccess={creatable.length > 0} />
      {importEnabled && writeCollections.length > 0 && <OperatorStorageImport api={api} collections={writeCollections}
        onImported={() => { loadPage(search); if (detail && !editor) inspect(detail.ref); }} />}
      {(collectionError || searchError || page.error) && <div className="details">
        <p className="notice error" role="alert">{searchError ? t(searchError) : errorText(collectionError || page.error)}</p></div>}
      <Table headers={['storage.object', 'storage.owner', 'storage.action'].map((key) => t(key))} empty={t(page.busy ? 'common.loading' : 'storage.empty')} rows={page.objects.map((object) =>
        <tr key={objectID(object)} className={selectedID === objectID(object) ? 'selected' : ''}>
          <td className="storage-row-key"><strong>{object.key}</strong><small>{object.collection}</small></td>
          <td><span className="mono identifier">{object.owner_id === systemOwner ? t('storage.system') : object.owner_id}</span></td>
          <td><button className="secondary" onClick={() => inspect(object)} aria-label={t('storage.inspect', { id: objectID(object) })}>{t('notice.view')}</button></td>
        </tr>)} />
      {page.next && <div className="details storage-pagination">
        <button className="secondary" disabled={page.busy} onClick={() => loadPage(search, page.next)}>{t('storage.next')}</button>
      </div>}
    </Card>
    {manageGrants && <StorageCollectionGrants api={api} collections={collections} action={action} refreshKey={refreshKey} />}
    </div>
    {selectedID && <div ref={detailPanel} tabIndex={-1} role="region" aria-label={t('storage.details')}>
      <Card title={t(creating ? 'storage.new' : 'storage.details')} action={<button className="secondary" onClick={closeDetail}>{t('common.close')}</button>}>
        <div className="details storage-detail">
          {detail && <><strong className="mono storage-reference">{objectID(detail.ref)}</strong>
            {detail.object && <dl className="key-values">
              <div><dt>{t('storage.revision')}</dt><dd className="mono">{detail.object.revision}</dd></div>
              <div><dt>{t('storage.format')}</dt><dd>{t('storage.formatVersion', { version: detail.object.format_version })}</dd></div>
              <div><dt>{t('storage.read')}</dt><dd><Badge>{readLabels[detail.object.policy.read_access] ? t(readLabels[detail.object.policy.read_access]) : detail.object.policy.read_access}</Badge></dd></div>
              {detail.object.policy.server_write_only && <div><dt>{t('storage.write')}</dt><dd><Badge>{t('storage.read.server')}</Badge></dd></div>}
            </dl>}
          </>}
          {conflict && <div className="storage-conflict">
            <p className="notice error" role="alert">{t('storage.conflict')}</p>
            <button className="secondary" onClick={() => inspect(conflict)}>{t('storage.reload')}</button>
          </div>}
          {editError && <p className="notice error" role="alert">{t(editError)}</p>}
          {detail?.error && <><p className="notice error" role="alert">{errorText(detail.error)}</p>
            <button className="secondary" onClick={() => inspect(detail.ref)}>{t('common.retry')}</button></>}
          {detail && !detail.object && !detail.error && <p role="status">{t('common.loading')}</p>}
          {activeEditor ? <StorageEditor editor={editor} collections={creatable} update={updateEditor}
            policyAccess={creating || detailAccess?.can_create}
            onSubmit={mutate} cancel={creating ? closeDetail : cancelEdit} conflicted={Boolean(conflict)} />
            : detail?.object && <>
              <pre className="storage-json" aria-label={t('storage.json')}>{detail.raw}</pre>
              <div className="button-row">
                {detailAccess?.can_update && <button className="primary" onClick={() => startEdit('edit')}>{t('storage.edit')}</button>}
                {detailAccess?.can_delete && <button className="danger" onClick={() => startEdit('delete')}>{t('storage.delete')}</button>}
              </div>
            </>}
        </div>
      </Card>
    </div>}
  </div>;
}
