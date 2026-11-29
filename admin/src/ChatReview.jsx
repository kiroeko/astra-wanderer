import React, { useRef, useState } from 'react';
import { Badge, Card, PageStatus, Table, queryPath, usePage } from './OperatorUI.jsx';
import { formatMessage, operatorTimeInput, utcInstant } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const historyPath = '/v1/admin/chat';
const removalPath = '/v1/admin/chat/removals';
const scopes = new Set(['world', 'room', 'guild', 'party', 'direct']);
const blankFilters = { scope: '', channel: '', sender_id: '' };
const blankDraft = { ...blankFilters, first: '', second: '' };
const accountInput = { pattern: '[A-Za-z0-9_.\\u002d]+', maxLength: 64, autoComplete: 'off', spellCheck: false };
const rangeInput = { ...operatorTimeInput, min: '0001-01-01T00:00', step: '1', required: true };

function sameChannel(first, second) {
  return first?.scope === second?.scope && first?.channel === second?.channel;
}

function scopeMessage(scope) {
  return scopes.has(scope) ? { key: 'chat.scope.' + scope } : scope;
}

function channelMessage({ scope, channel }) {
  const label = scopeMessage(scope);
  return scope === 'world' ? label : { key: 'chat.channelName', values: { scope: label, channel } };
}

function ChatFilters({ draft, update, privateAccess, submit, reset, error }) {
  const { t } = useLocale();
  const channelInput = ['room', 'guild', 'party'].includes(draft.scope);
  const field = (name) => ({ value: draft[name], onChange: (event) => update({ ...draft, [name]: event.target.value }) });
  return <form className="details chat-filter" onSubmit={submit}>
    <div className="storage-fields chat-filter-fields">
      <label>{t('chat.scope')}<select value={draft.scope} onChange={(event) => update({ ...blankDraft, sender_id: draft.sender_id, scope: event.target.value })}>
        <option value="">{t('chat.allPublic')}</option>
        {[...scopes].filter((scope) => privateAccess || scope !== 'direct')
          .map((scope) => <option key={scope} value={scope}>{t('chat.scope.' + scope)}</option>)}
      </select></label>
      {channelInput && <label>{t('chat.channelId')}<input {...field('channel')} {...accountInput} /></label>}
      {draft.scope === 'direct' && <>
        <label>{t('chat.participantOne')}<input {...field('first')} {...accountInput} required /></label>
        <label>{t('chat.participantTwo')}<input {...field('second')} {...accountInput} required /></label>
      </>}
      <label>{t('chat.senderId')}<input {...field('sender_id')} {...accountInput} /></label>
    </div>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row"><button className="primary">{t('chat.search')}</button>
      {Object.values(draft).some(Boolean) && <button className="secondary" type="button" onClick={reset}>{t('chat.reset')}</button>}
    </div>
  </form>;
}

function RemovalForm({ target, action, close, complete }) {
  const { t, number, time } = useLocale();
  const [error, setError] = useState('');
  const range = !target.ids;
  const titleKey = range ? 'chat.purgeTitle' : 'chat.removeTitle';
  const channel = target.scope === 'direct' ? scopeMessage('direct') : channelMessage(target);

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason') ?? '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }
    const body = { scope: target.scope, channel: target.channel, reason };
    let summary;
    if (range) {
      try {
        body.from = utcInstant(fields.get('from'));
        body.before = utcInstant(fields.get('before'));
      } catch {
        setError('chat.invalidRange');
        return;
      }
      if (!body.from || !body.before || body.from >= body.before) {
        setError('chat.invalidRange');
        return;
      }
      summary = { key: 'chat.purgeEffect', values: { channel, from: time(body.from, true), before: time(body.before, true) } };
    } else {
      body.ids = target.ids;
      summary = target.ids.length === 1
        ? { key: 'chat.removeOneEffect', values: { channel, id: target.ids[0] } }
        : { key: 'chat.removeManyEffect', values: { channel, count: number(target.ids.length) } };
    }
    setError('');
    action({
      title: { key: titleKey },
      target: summary,
      path: removalPath,
      method: 'POST',
      body,
      destructive: true,
      requestKey: crypto.randomUUID(),
      refreshGlobal: false,
      onSuccess: (receipt) => {
        complete(receipt.more);
        return { key: receipt.more ? 'chat.removedMore' : receipt.removed === 1 ? 'chat.removedOne' : 'chat.removed',
          values: { count: number(receipt.removed) } };
      },
    });
  }

  return <Card title={t(titleKey)}><form className="details chat-removal" onSubmit={submit}>
    <p className="identifier">{formatMessage(t, channel)}</p>
    {range && <div className="storage-fields chat-filter-fields">
      <label>{t('chat.fromUTC')}<input name="from" {...rangeInput} autoFocus /></label>
      <label>{t('chat.beforeUTC')}<input name="before" {...rangeInput} /></label>
    </div>}
    <label>{t('chat.reason')}<input name="reason" maxLength={320} required autoFocus={!range} /></label>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row"><button className="danger">{t('chat.reviewRemoval')}</button>
      <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button>
    </div>
  </form></Card>;
}

export function ChatReview({ api, canDelete, canReadPrivate, canPurge, action, refreshKey }) {
  const { t, number, time } = useLocale();
  const [draft, setDraft] = useState(blankDraft);
  const [filters, setFilters] = useState(blankFilters);
  const [cursor, setCursor] = useState(null);
  const [filterError, setFilterError] = useState('');
  const [selection, setSelection] = useState(null);
  const [removal, setRemoval] = useState(null);
  const removalTrigger = useRef(null);
  const page = usePage(api, queryPath(historyPath, { ...filters, [cursor?.direction ?? 'before']: cursor?.value, limit: 50 }), refreshKey);

  function apply(next) {
    if (!cursor && Object.keys(next).every((key) => filters[key] === next[key])) page.refresh();
    setFilters(next);
    setCursor(null);
    setSelection(null);
    setRemoval(null);
    setFilterError('');
  }

  function search(event) {
    event.preventDefault();
    const next = { scope: draft.scope, channel: draft.channel.trim(), sender_id: draft.sender_id.trim() };
    if (next.scope === 'world') next.channel = 'global';
    if (next.scope === 'direct') {
      if (!canReadPrivate) return;
      const accounts = [draft.first.trim(), draft.second.trim()].sort();
      if (!accounts[0] || !accounts[1] || accounts[0] === accounts[1]) {
        setFilterError('chat.twoAccounts');
        return;
      }
      next.channel = accounts.join('/');
    }
    apply(next);
  }

  function openChannel({ scope, channel }) {
    const [first, second] = scope === 'direct' ? channel.split('/') : ['', ''];
    setDraft({ scope, channel, sender_id: '', first, second });
    apply({ scope, channel, sender_id: '' });
  }

  function move(direction, value) {
    setCursor(direction ? { direction, value } : null);
    setSelection(null);
    setRemoval(null);
  }

  function selectMessage({ id, scope, channel }) {
    setRemoval(null);
    setSelection((current) => {
      if (!current) return { scope, channel, ids: [id] };
      if (!sameChannel(current, { scope, channel })) return current;
      const ids = current.ids.includes(id) ? current.ids.filter((entry) => entry !== id) : [...current.ids, id];
      return ids.length > 0 ? { ...current, ids } : null;
    });
  }

  function startRemoval(event, target) {
    removalTrigger.current = event.currentTarget;
    setRemoval(target);
  }

  function closeRemoval() {
    setRemoval(null);
    removalTrigger.current?.focus();
  }

  const exactChannel = filters.scope && filters.channel;
  const allowRange = Boolean(canDelete && canPurge && exactChannel);
  const pageTitle = exactChannel ? formatMessage(t, channelMessage(filters)) : t('chat.history');
  const headers = ['chat.whenUTC', 'chat.sender', 'chat.channel', 'chat.message', ...(canDelete ? ['chat.actions'] : [])].map((key) => t(key));
  return <>
    <Card title={t('chat.filters')}><ChatFilters draft={draft} update={(next) => {
      setDraft(next);
      setFilterError('');
    }} privateAccess={canReadPrivate} submit={search} reset={() => { setDraft(blankDraft); apply(blankFilters); }} error={filterError} /></Card>
    <Card title={pageTitle} className="chat-history"
      action={allowRange && <button className="danger" onClick={(event) => startRemoval(event, filters)}>{t('chat.purge')}</button>}>
      {canDelete && selection && <div className="details"><div className="button-row">
        <button className="danger" onClick={(event) => startRemoval(event, selection)}>
          {t('chat.removeSelected', { count: number(selection.ids.length) })}
        </button>
        <button className="secondary" onClick={() => { setSelection(null); setRemoval(null); }}>{t('chat.deselect')}</button>
      </div></div>}
      <PageStatus page={page} />
      {page.data && <Table headers={headers} empty={t('chat.empty')} rows={page.data.messages.map((message) => {
        const checked = Boolean(selection?.ids.includes(message.id));
        return <tr key={message.id} className={checked ? 'selected' : ''}>
          <td><time dateTime={message.created_at}>{time(message.created_at, true)}</time>
            {message.edited_at && <small title={time(message.edited_at, true)}>{t('chat.edited')}</small>}</td>
          <td><b>{message.sender_name}</b><small className="mono identifier">{message.sender_id}</small></td>
          <td><Badge>{formatMessage(t, scopeMessage(message.scope))}</Badge>
            {message.scope !== 'direct' && <small className="mono identifier">{message.channel}</small>}
            {(!sameChannel(filters, message) || filters.sender_id) &&
              <button className="secondary chat-channel-open" onClick={() => openChannel(message)}>{t('chat.openChannel')}</button>}</td>
          <td className="message-body"><span>{message.body}</span><small className="mono identifier">#{message.id}</small></td>
          {canDelete && <td><div className="button-row chat-row-controls">
            <label className="chat-checkbox"><input type="checkbox" checked={checked}
              disabled={Boolean(selection && !sameChannel(selection, message))}
              aria-label={t('chat.selectMessage', { id: message.id })} onChange={() => selectMessage(message)} />{t('chat.select')}</label>
            <button className="danger" aria-label={t('chat.removeMessage', { id: message.id })}
              onClick={(event) => startRemoval(event, { scope: message.scope, channel: message.channel, ids: [message.id] })}>
              {t('chat.remove')}</button>
          </div></td>}
        </tr>;
      })} />}
      {page.data && (page.data.newer || page.data.older || cursor) && <div className="details chat-pages"><div className="button-row">
        {cursor && <button className="secondary" onClick={() => move(null)}>{t('chat.latest')}</button>}
        {page.data.newer && <button className="secondary" onClick={() => move('after', page.data.newer)}>{t('chat.newer')}</button>}
        {page.data.older && <button className="secondary" onClick={() => move('before', page.data.older)}>{t('chat.older')}</button>}
      </div></div>}
    </Card>
    {removal && canDelete && (removal.ids || allowRange) && <RemovalForm
      key={[removal.scope, removal.channel, removal.ids?.join(',') ?? 'range'].join(':')}
      target={removal} action={action} close={closeRemoval}
      complete={(more) => {
        setSelection(null);
        if (!more) setRemoval(null);
        page.refresh();
      }} />}
  </>;
}
