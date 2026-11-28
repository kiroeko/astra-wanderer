import React, { useCallback, useRef, useState } from 'react';
import { Badge, formatTime, PageStatus, Pagination, queryPath, usePage, usePager } from './OperatorUI.jsx';

const encoded = encodeURIComponent;
const maxMetadataBytes = 4096;
const maxReasonCharacters = 160;
const exactJSON = typeof JSON.rawJSON === 'function';
const invalidText = /[\x00\p{Surrogate}]/u;

function plainNote(metadata) {
  return typeof metadata?.note === 'string' && Object.keys(metadata).length === 1 ? metadata.note : null;
}

function AnnotationContent({ metadata }) {
  const note = plainNote(metadata);
  if (note !== null) return <p className="ledger-annotation-content">{note}</p>;
  if (!exactJSON) return <p>在本页的 JSON 原文中查看这条备注。</p>;
  return <pre className="storage-json ledger-annotation-content">{JSON.stringify(metadata, null, 2)}</pre>;
}

export function LedgerAnnotations({ character, entry, api, canWrite, action }) {
  const [note, setNote] = useState('');
  const [reason, setReason] = useState('');
  const [error, setError] = useState('');
  const lastIntent = useRef(null);
  const pager = usePager();
  const path = `/v1/admin/characters/${encoded(character)}/ledger/${encoded(entry.id)}/annotations`;
  const load = useCallback(async (url) => {
    const raw = await api(url, { responseType: 'text' });
    // Runtime annotations may carry numbers larger than the JavaScript safe
    // integer range. Keep their JSON tokens as exact text when displaying them.
    const data = exactJSON ? JSON.parse(raw, (_key, value, context) =>
      typeof value === 'number' ? JSON.rawJSON(context.source) : value) : JSON.parse(raw);
    return { ...data, raw: exactJSON ? null : raw };
  }, [api]);
  const page = usePage(load, queryPath(path, { after: pager.cursor }));

  function addNote(event) {
    event.preventDefault();
    const trimmed = note.trim();
    const explanation = reason.trim();
    const metadata = { note: trimmed };
    if (!trimmed || invalidText.test(trimmed) || new TextEncoder().encode(JSON.stringify(metadata)).length > maxMetadataBytes) {
      setError('请输入有效的备注。备注转换为 JSON 后最多 4,096 个 UTF-8 字节。');
      return;
    }
    if (!explanation || invalidText.test(explanation) || [...explanation].length > maxReasonCharacters) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    setError('');
    if (lastIntent.current?.note !== trimmed || lastIntent.current?.reason !== explanation) {
      lastIntent.current = { note: trimmed, reason: explanation, key: crypto.randomUUID() };
    }
    action({
      title: '添加资产流水备注', target: `流水 ${entry.id} · 收据 ${entry.receipt_id}`, path, method: 'POST',
      body: { metadata, reason: explanation }, requestKey: lastIntent.current.key, refreshGlobal: false,
      onSuccess: () => {
        lastIntent.current = null;
        setNote('');
        setReason('');
        pager.reset();
        page.refresh();
        return '已添加资产流水备注。';
      },
    });
  }

  const annotations = page.data?.annotations;
  const raw = page.data?.raw;
  return <section className="ledger-annotations" aria-label={`流水 ${entry.id} 的备注`}>
    <h4>流水备注 <span className="mono identifier">{entry.id}</span></h4>
    <PageStatus page={page} />
    {annotations && (annotations.length ? <ul className="ledger-annotation-list">{annotations.map((item) =>
      <li key={item.id}>
        <div className="ledger-annotation-byline"><Badge>{item.author_kind === 'runtime' ? '服务端' : '运营'}</Badge>
          <span className="mono identifier">{item.author_key}</span>
          <time dateTime={item.created_at}>{formatTime(item.created_at)}</time></div>
        <AnnotationContent metadata={item.metadata} />
      </li>)}</ul> : <p>这笔流水暂无备注。</p>)}
    {raw && annotations?.some((item) => plainNote(item.metadata) === null) && <details>
      <summary>备注 JSON 原文</summary><pre className="storage-json">{raw}</pre>
    </details>}
    <Pagination pager={pager} next={page.data?.next} label="下一页流水备注" previousLabel="上一页流水备注" />
    {canWrite && annotations && <form className="account-editor ledger-annotation-form" onSubmit={addNote}>
      <label>备注内容<textarea rows={3} name="note" value={note} maxLength={maxMetadataBytes} required spellCheck={false}
        onChange={(event) => setNote(event.target.value)} /></label>
      <label>操作原因<input name="reason" value={reason} maxLength={2 * maxReasonCharacters} required
        onChange={(event) => setReason(event.target.value)} /></label>
      {error && <p className="notice error" role="alert">{error}</p>}
      <button className="primary">核对流水备注</button>
    </form>}
  </section>;
}
