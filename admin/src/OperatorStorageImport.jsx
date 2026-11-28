import React, { useState } from 'react';
import { Table } from './OperatorUI.jsx';

const importPath = '/v1/admin/storage/import';
const maxRequestBytes = 2 * 1024 * 1024;

function importBody(source, fields) {
  const body = `{"format_version":1,${source}${fields ? `,${JSON.stringify(fields).slice(1, -1)}` : ''}}`;
  if (new TextEncoder().encode(body).length > maxRequestBytes) {
    throw new Error('导入请求不能超过 2 MiB。');
  }
  return body;
}

async function importSource(file) {
  if (file.size > maxRequestBytes) throw new Error('导入文件不能超过 2 MiB。');
  const raw = await file.text();
  if (/\.csv$/i.test(file.name)) return `"csv":${JSON.stringify(raw)}`;
  if (!/\.json$/i.test(file.name)) throw new Error('请选择 JSON 或 CSV 文件。');
  const trimmed = raw.trim();
  if (!trimmed.startsWith('[') || !trimmed.endsWith(']')) throw new Error('JSON 文件应包含一个对象数组。');
  return `"objects":${trimmed}`;
}

export function OperatorStorageImport({ api, collections, onImported }) {
  const [file, setFile] = useState(null);
  const [preview, setPreview] = useState(null);
  const [reason, setReason] = useState('');
  const [receipt, setReceipt] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  async function review(event) {
    event.preventDefault();
    if (busy || !file) return;
    setBusy(true);
    setError('');
    setPreview(null);
    setReceipt(null);
    try {
      const source = await importSource(file);
      const result = await api(`${importPath}/preview`, { method: 'POST', rawBody: importBody(source), timeoutMs: 20000 });
      setPreview({ ...result, source, requestKey: crypto.randomUUID() });
    } catch (failure) {
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  async function apply(event) {
    event.preventDefault();
    if (busy || !preview || !reason.trim()) return;
    setBusy(true);
    setError('');
    try {
      const fields = { revisions: preview.objects.map((object) => object.revision),
        preview_digest: preview.preview_digest, reason: reason.trim() };
      const result = await api(importPath, { method: 'POST', rawBody: importBody(preview.source, fields),
        requestKey: preview.requestKey, timeoutMs: 20000 });
      setReceipt(result);
      setPreview(null);
      setReason('');
      onImported?.();
    } catch (failure) {
      setError(failure.message);
    } finally {
      setBusy(false);
    }
  }

  return <details className="details">
    <summary>批量导入存档</summary>
    <form className="inline-form" onSubmit={review}>
      <label>存档文件<input type="file" accept=".json,.csv,application/json,text/csv" disabled={busy}
        onChange={(event) => { setFile(event.target.files[0]); setPreview(null); setReceipt(null); setError(''); }} /></label>
      <button className="secondary" disabled={busy || !file || !collections.length}>预览导入</button>
    </form>
    <p>每批最多 64 项。JSON 使用带 collection、owner_id、key、value 的对象数组。</p>
    <p className="mono">CSV 表头为 collection,owner_id,key,read,write,value。</p>
    {error && <p className="notice error" role="alert">{error}</p>}
    {receipt && <p role="status">已导入 {receipt.revisions.length} 项存档。</p>}
    {preview && <>
      <Table headers={['集合', '拥有者', '对象键', '操作', '当前修订']} rows={preview.objects.map((object, index) =>
        <tr key={index}><td>{object.collection}</td><td className="mono identifier">{object.owner_id}</td>
          <td>{object.key}</td><td>{object.revision ? '替换' : '创建'}</td>
          <td className="mono identifier">{object.revision || '—'}</td></tr>)} />
      <form className="inline-form" onSubmit={apply}>
        <label>导入原因<input value={reason} maxLength={160} required disabled={busy}
          onChange={(event) => setReason(event.target.value)} /></label>
        <button className="primary" disabled={busy || !reason.trim()}>确认导入</button>
      </form>
    </>}
  </details>;
}
