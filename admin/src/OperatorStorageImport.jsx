import React, { useState } from 'react';
import { FilePicker, Table } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const importPath = '/v1/admin/storage/import';
const maxRequestBytes = 2 * 1024 * 1024;

function importBody(source, fields) {
  const additions = fields ? ',' + JSON.stringify(fields).slice(1, -1) : '';
  const body = '{"format_version":1,' + source + additions + '}';
  if (new TextEncoder().encode(body).length > maxRequestBytes) throw new Error('storage.import.requestSize');
  return body;
}

async function importSource(file) {
  if (file.size > maxRequestBytes) throw new Error('storage.import.fileSize');
  const raw = await file.text();
  if (/\.csv$/i.test(file.name)) return '"csv":' + JSON.stringify(raw);
  if (!/\.json$/i.test(file.name)) throw new Error('storage.import.fileFormat');
  const trimmed = raw.trim();
  if (!trimmed.startsWith('[') || !trimmed.endsWith(']')) throw new Error('storage.import.array');
  return '"objects":' + trimmed;
}

function importError(failure) {
  if (failure.status === 409) return { key: 'storage.import.conflict' };
  if (failure.code === 'storage_import_invalid') return { key: 'storage.import.invalidRows', diagnostic: failure.detail };
  if (failure.status !== undefined) return { failure };
  return { key: failure.message.startsWith('storage.import.') ? failure.message : 'storage.import.failed' };
}

export function OperatorStorageImport({ api, collections, onImported }) {
  const { t, number, errorText } = useLocale();
  const [file, setFile] = useState(null);
  const [preview, setPreview] = useState(null);
  const [reason, setReason] = useState('');
  const [receipt, setReceipt] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);

  async function review(event) {
    event.preventDefault();
    if (busy || !file) return;
    setBusy(true);
    setError(null);
    setPreview(null);
    setReceipt(null);
    try {
      let source;
      try { source = await importSource(file); }
      catch (failure) {
        setError({ key: failure.message.startsWith('storage.import.') ? failure.message : 'storage.import.fileRead' });
        return;
      }
      const result = await api(importPath + '/preview', { method: 'POST', rawBody: importBody(source), timeoutMs: 20000 });
      setPreview({ ...result, source, requestKey: crypto.randomUUID() });
    } catch (failure) {
      setError(importError(failure));
    } finally {
      setBusy(false);
    }
  }

  async function apply(event) {
    event.preventDefault();
    if (busy || !preview || preview.stale) return;
    const why = preview.submittedReason ?? reason.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!why || [...why].length > 160 || /[\x00\p{Surrogate}]/u.test(why)) {
      setError({ key: 'account.invalidReason' });
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const fields = {
        revisions: preview.objects.map((object) => object.revision),
        preview_digest: preview.preview_digest,
        reason: why,
      };
      const rawBody = importBody(preview.source, fields);
      setPreview({ ...preview, submittedReason: why });
      const result = await api(importPath, {
        method: 'POST', rawBody, requestKey: preview.requestKey, timeoutMs: 20000,
      });
      setReceipt(result);
      setPreview(null);
      setReason('');
      onImported?.();
    } catch (failure) {
      if (failure.status === 409) setPreview((current) => ({ ...current, stale: true }));
      setError(importError(failure));
    } finally {
      setBusy(false);
    }
  }

  return <details className="details">
    <summary>{t('storage.import.title')}</summary>
    <form className="inline-form" onSubmit={review}>
      <FilePicker label={t('storage.import.file')} chooseLabel={t('storage.import.chooseFile')} accept=".json,.csv,application/json,text/csv"
        file={file} disabled={busy} onChange={(selected) => {
          setFile(selected);
          setPreview(null);
          setReceipt(null);
          setError(null);
        }} />
      <button className="secondary" disabled={busy || !file || !collections.length}>{t('storage.import.preview')}</button>
    </form>
    <p>{t('storage.import.jsonFormat')}</p>
    <p>{t('storage.import.csvFormat')} <code>collection,owner_id,key,read,write,value</code></p>
    {error && <div role="alert" className="notice error">
      <div><p>{error.failure ? errorText(error.failure) : t(error.key)}</p>
        {error.diagnostic && <small className="mono">{error.diagnostic}</small>}</div>
    </div>}
    {receipt && <p role="status">{t('storage.import.saved', { count: number(receipt.revisions.length) })}</p>}
    {preview && <>
      <Table headers={['storage.collection', 'storage.owner', 'storage.key', 'storage.action', 'storage.import.currentRevision'].map((key) => t(key))}
        rows={preview.objects.map((object) =>
          <tr key={[object.collection, object.owner_id, object.key].join('/')}>
            <td>{object.collection}</td><td className="mono identifier">{object.owner_id}</td><td>{object.key}</td>
            <td>{t(object.revision ? 'storage.import.replace' : 'storage.import.create')}</td>
            <td className="mono identifier">{object.revision || '—'}</td>
          </tr>)} />
      <form className="inline-form" onSubmit={apply}>
        <label>{t('storage.import.reason')}<input value={reason} maxLength={320} required disabled={busy}
          readOnly={preview.submittedReason !== undefined}
          onChange={(event) => setReason(event.target.value)} /></label>
        <button className="primary" disabled={busy || !reason.trim() || preview.stale}>
          {t(preview.submittedReason === undefined ? 'storage.import.confirm' : 'storage.import.retry')}
        </button>
      </form>
    </>}
  </details>;
}
