import React, { useEffect, useState } from 'react';
import { useLocale } from './i18n/LocaleProvider.jsx';

export const roleName = { player: '玩家', moderator: '版主', operator: '运营', admin: '管理员' };
export const roleLevel = { player: 0, moderator: 1, operator: 2, admin: 3 };
const timeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
export const formatTime = (value) => value ? timeFormat.format(new Date(value)) : '—';

export function Badge({ tone = 'neutral', children }) {
  return <span className={`badge ${tone}`}>{children}</span>;
}

export function Table({ headers, rows, empty }) {
  const { t } = useLocale();
  return <div className="table-scroll"><table><thead><tr>{headers.map((header) => <th key={header}>{header}</th>)}</tr></thead>
    <tbody>{rows.length ? rows : <tr><td className="empty" colSpan={headers.length}>{empty ?? t('common.empty')}</td></tr>}</tbody>
  </table></div>;
}

export function Card({ title, action, children, className = '' }) {
  return <section className={`card ${className}`}><div className="card-heading"><h2>{title}</h2>{action}</div>{children}</section>;
}

export function queryPath(path, fields) {
  const query = new URLSearchParams({ limit: '20' });
  for (const [key, value] of Object.entries(fields)) {
    if (value !== '' && value !== undefined) query.set(key, value);
  }
  return `${path}?${query}`;
}

export function usePage(api, path, refreshKey) {
  const [result, setResult] = useState(null);
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    if (!path) return;
    let active = true;
    api(path).then((data) => {
      if (active) setResult({ api, path, refreshKey, retry, data });
    }).catch((error) => {
      if (active) setResult({ api, path, refreshKey, retry, error: error.message, failure: error });
    });
    return () => { active = false; };
  }, [api, path, refreshKey, retry]);
  const current = result?.api === api && result.path === path && result.refreshKey === refreshKey && result.retry === retry;
  return { ...(current ? result : {}), loading: Boolean(path) && !current, refresh: () => setRetry((previous) => previous + 1) };
}

export function usePager() {
  const [pages, setPages] = useState(['']);
  return {
    cursor: pages.at(-1),
    previous: pages.length > 1 ? () => setPages((current) => current.slice(0, -1)) : null,
    next: (cursor) => setPages((current) => [...current, cursor]),
    reset: () => setPages(['']),
  };
}

export function Pagination({ pager, next, label, previousLabel, onMove }) {
  const { t } = useLocale();
  if (!pager.previous && !next) return null;
  return <div className="button-row">
    {pager.previous && <button className="secondary" onClick={() => { pager.previous(); onMove?.(); }}>{previousLabel ?? t('common.previous')}</button>}
    {next && <button className="secondary" onClick={() => { pager.next(next); onMove?.(); }}>{label ?? t('common.next')}</button>}
  </div>;
}

export function PageStatus({ page }) {
  const { t, errorText } = useLocale();
  if (page.loading) return <div className="details"><p role="status">{t('common.loading')}</p></div>;
  if (!page.error) return null;
  return <div className="details"><p className="notice error" role="alert">{page.failure ? errorText(page.failure) : page.error}</p>
    <button className="secondary" onClick={page.refresh}>{t('common.retry')}</button></div>;
}
