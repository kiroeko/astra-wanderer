import React, { useCallback, useRef, useState } from 'react';
import { Badge, PageStatus, Pagination, queryPath, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const encoded = encodeURIComponent;
const maxMetadataBytes = 4096;
const maxReasonCharacters = 160;
const exactJSON = typeof JSON.rawJSON === 'function';
const invalidText = /[\x00\p{Surrogate}]/u;

function plainNote(metadata) {
  return typeof metadata?.note === 'string' && Object.keys(metadata).length === 1 ? metadata.note : null;
}

function AnnotationContent({ metadata }) {
  const { t } = useLocale();
  const note = plainNote(metadata);
  if (note !== null) return <p className="ledger-annotation-content">{note}</p>;
  if (!exactJSON) return <p>{t('ledger.note.rawFallback')}</p>;
  return <pre className="storage-json ledger-annotation-content">{JSON.stringify(metadata, null, 2)}</pre>;
}

export function LedgerAnnotations({ character, entry, api, canWrite, action }) {
  const { t, time } = useLocale();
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
    const explanation = reason.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    const metadata = { note: trimmed };
    if (!trimmed || invalidText.test(trimmed) || new TextEncoder().encode(JSON.stringify(metadata)).length > maxMetadataBytes) {
      setError('ledger.note.invalid');
      return;
    }
    if (!explanation || invalidText.test(explanation) || [...explanation].length > maxReasonCharacters) {
      setError('account.invalidReason');
      return;
    }
    setError('');
    if (lastIntent.current?.note !== trimmed || lastIntent.current?.reason !== explanation) {
      lastIntent.current = { note: trimmed, reason: explanation, key: crypto.randomUUID() };
    }
    action({
      title: { key: 'ledger.note.add' },
      target: { key: 'ledger.note.target', values: { id: entry.id, receipt: entry.receipt_id } },
      path,
      method: 'POST',
      body: { metadata, reason: explanation }, requestKey: lastIntent.current.key, refreshGlobal: false,
      onSuccess: () => {
        lastIntent.current = null;
        setNote('');
        setReason('');
        pager.reset();
        page.refresh();
        return { key: 'ledger.note.saved' };
      },
    });
  }

  const annotations = page.data?.annotations;
  const raw = page.data?.raw;
  return <section className="ledger-annotations" aria-label={t('ledger.note.titleFor', { id: entry.id })}>
    <h4>{t('ledger.note.title')} <span className="mono identifier">{entry.id}</span></h4>
    <PageStatus page={page} />
    {annotations && (annotations.length ? <ul className="ledger-annotation-list">{annotations.map((item) =>
      <li key={item.id}>
        <div className="ledger-annotation-byline"><Badge>{item.author_kind === 'runtime' || item.author_kind === 'operator'
          ? t('ledger.note.author.' + item.author_kind) : item.author_kind}</Badge>
          <span className="mono identifier">{item.author_key}</span>
          <time dateTime={item.created_at}>{time(item.created_at, true)}</time></div>
        <AnnotationContent metadata={item.metadata} />
      </li>)}</ul> : <p>{t('ledger.note.empty')}</p>)}
    {raw && annotations?.some((item) => plainNote(item.metadata) === null) && <details>
      <summary>{t('ledger.note.raw')}</summary><pre className="storage-json">{raw}</pre>
    </details>}
    <Pagination pager={pager} next={page.data?.next} label={t('ledger.note.next')} previousLabel={t('ledger.note.previous')} />
    {canWrite && annotations && <form className="account-editor ledger-annotation-form" onSubmit={addNote}>
      <label>{t('ledger.note.content')}<textarea rows={3} name="note" value={note} maxLength={maxMetadataBytes} required spellCheck={false}
        onChange={(event) => setNote(event.target.value)} /></label>
      <label>{t('ledger.note.reason')}<input name="reason" value={reason} maxLength={2 * maxReasonCharacters} required
        onChange={(event) => setReason(event.target.value)} /></label>
      {error && <p className="notice error" role="alert">{t(error)}</p>}
      <button className="primary">{t('ledger.note.review')}</button>
    </form>}
  </section>;
}
