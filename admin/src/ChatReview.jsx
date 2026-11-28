import React, { useEffect, useState } from 'react';
import { Badge, Card, Table } from './OperatorUI.jsx';

const historyPath = '/v1/admin/chat';
const removalPath = '/v1/admin/chat/removals';
const scopes = { world: '全局', room: '房间', guild: '公会', party: '队伍', direct: '私聊' };
const blankFilters = { scope: '', channel: '', sender_id: '' };
const blankDraft = { ...blankFilters, first: '', second: '' };
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const timeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium', timeZone: 'UTC' });
const formatTime = (value) => timeFormat.format(new Date(value));

function useChatPage(api, path, refreshKey) {
  const [result, setResult] = useState(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let active = true;
    api(path).then((data) => {
      if (active) setResult({ path, refreshKey, attempt, data });
    }).catch((error) => {
      if (active) setResult({ path, refreshKey, attempt, error: error.message });
    });
    return () => { active = false; };
  }, [api, path, refreshKey, attempt]);
  const current = result?.path === path && result.refreshKey === refreshKey && result.attempt === attempt;
  return { ...(current ? result : {}), loading: !current, retry: () => setAttempt((previous) => previous + 1) };
}

function sameChannel(first, second) {
  return first?.scope === second?.scope && first?.channel === second?.channel;
}

function channelName({ scope, channel }) {
  return `${scopes[scope]} · ${channel}`;
}

function ChatFilters({ draft, update, privateAccess, submit, reset, error }) {
  const channelInput = ['room', 'guild', 'party'].includes(draft.scope);
  const field = (name) => ({ value: draft[name], onChange: (event) => update({ ...draft, [name]: event.target.value }) });
  return <form className="details chat-filter" onSubmit={submit}>
    <div className="storage-fields chat-filter-fields">
      <label>范围<select aria-label="范围" value={draft.scope} onChange={(event) => update({ ...blankDraft, sender_id: draft.sender_id, scope: event.target.value })}>
        <option value="">所有非私聊频道</option>
        {Object.entries(scopes).filter(([scope]) => privateAccess || scope !== 'direct')
          .map(([scope, name]) => <option key={scope} value={scope}>{name}</option>)}
      </select></label>
      {channelInput && <label>频道 ID<input {...field('channel')} pattern={keyPattern} maxLength={64} /></label>}
      {draft.scope === 'direct' && <>
        <label>参与账号一<input {...field('first')} pattern={keyPattern} maxLength={64} required /></label>
        <label>参与账号二<input {...field('second')} pattern={keyPattern} maxLength={64} required /></label>
      </>}
      <label>发送者账号 ID<input {...field('sender_id')} pattern={keyPattern} maxLength={64} /></label>
    </div>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row"><button className="primary">查询消息</button>
      {Object.values(draft).some(Boolean) && <button className="secondary" type="button" onClick={reset}>清除筛选</button>}
    </div>
  </form>;
}

function RemovalForm({ target, action, close, complete }) {
  const [error, setError] = useState('');
  const range = !target.ids;
  const title = range ? '按时间清理聊天消息' : '移除聊天消息';
  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason')).trim();
    if (!reason || [...reason].length > 160) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    const body = { scope: target.scope, channel: target.channel, reason };
    let summary = channelName(target);
    if (range) {
      const from = new Date(`${fields.get('from')}Z`);
      const before = new Date(`${fields.get('before')}Z`);
      if (!(from < before)) {
        setError('开始时间必须早于截止时间。');
        return;
      }
      body.from = from.toISOString();
      body.before = before.toISOString();
      summary += `。将移除整个频道从 ${formatTime(body.from)}（含）到 ${formatTime(body.before)} 的消息（UTC）。每批最多 100 条。`;
    } else {
      body.ids = target.ids;
      summary += target.ids.length === 1 ? `。将移除消息 #${target.ids[0]}。` : `。将移除所选 ${target.ids.length} 条消息。`;
    }
    setError('');
    action({ title, target: summary, path: removalPath, method: 'POST', body, destructive: true,
      requestKey: crypto.randomUUID(),
      onSuccess: (receipt) => {
        complete(receipt.more);
        const count = `已移除 ${receipt.removed} 条消息。`;
        return receipt.more ? `${count}该时段仍有消息，可再次核对并提交下一批。` : count;
      },
    });
  }
  return <Card title={title}><form className="details chat-removal" onSubmit={submit}>
    <p className="identifier">{channelName(target)}</p>
    {range && <div className="storage-fields chat-filter-fields">
      <label>开始时间（UTC，含）<input name="from" type="datetime-local" step="1" required autoFocus /></label>
      <label>截止时间（UTC）<input name="before" type="datetime-local" step="1" required /></label>
    </div>}
    <label>操作原因<input name="reason" maxLength={320} required autoFocus={!range} /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row"><button className="danger">核对移除</button>
      <button className="secondary" type="button" onClick={close}>取消</button>
    </div>
  </form></Card>;
}

export function ChatReview({ api, canDelete, canReadPrivate, canPurge, action, refreshKey }) {
  const [draft, setDraft] = useState(blankDraft);
  const [filters, setFilters] = useState(blankFilters);
  const [cursor, setCursor] = useState(null);
  const [filterError, setFilterError] = useState('');
  const [selection, setSelection] = useState(null);
  const [removal, setRemoval] = useState(null);
  const query = new URLSearchParams({ limit: '50' });
  for (const [key, value] of Object.entries(filters)) if (value) query.set(key, value);
  if (cursor) query.set(cursor.direction, cursor.value);
  const page = useChatPage(api, `${historyPath}?${query}`, refreshKey);

  function apply(next) {
    if (!cursor && Object.keys(next).every((key) => filters[key] === next[key])) page.retry();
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
      const accounts = [draft.first.trim(), draft.second.trim()].sort();
      if (!accounts[0] || !accounts[1] || accounts[0] === accounts[1]) {
        setFilterError('请选择两个不同的账号。');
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

  const exactChannel = filters.scope && filters.channel;
  const allowRange = Boolean(canDelete && canPurge && exactChannel);
  const pageTitle = exactChannel ? channelName(filters) : '聊天历史';
  const headers = ['时间（UTC）', '发送者', '频道', '消息'];
  if (canDelete) headers.push('操作');
  return <>
    <Card title="消息查询"><ChatFilters draft={draft} update={setDraft} privateAccess={canReadPrivate}
      submit={search} reset={() => { setDraft(blankDraft); apply(blankFilters); }} error={filterError} /></Card>
    <Card title={pageTitle} className="chat-history"
      action={allowRange && <button className="danger" onClick={() => setRemoval({ scope: filters.scope, channel: filters.channel })}>按时间清理</button>}>
      {canDelete && selection && <div className="details"><div className="button-row">
        <button className="danger" onClick={() => setRemoval(selection)}>移除所选（{selection.ids.length}）</button>
        <button className="secondary" onClick={() => { setSelection(null); setRemoval(null); }}>取消选择</button>
      </div></div>}
      {page.loading && <p className="details" role="status">正在读取消息…</p>}
      {page.error && <div className="details"><p className="notice error" role="alert">{page.error}</p>
        <button className="secondary" onClick={page.retry}>重试</button></div>}
      {page.data && <Table headers={headers} empty="没有符合条件的消息" rows={page.data.messages.map((message) => {
        const checked = Boolean(selection?.ids.includes(message.id));
        return <tr key={message.id} className={checked ? 'selected' : ''}>
          <td><time dateTime={message.created_at}>{formatTime(message.created_at)}</time>
            {message.edited_at && <small title={formatTime(message.edited_at)}>已编辑</small>}</td>
          <td><b>{message.sender_name}</b><small className="mono identifier">{message.sender_id}</small></td>
          <td><Badge>{scopes[message.scope]}</Badge><small className="mono identifier">{message.channel}</small>
            {(!sameChannel(filters, message) || filters.sender_id) &&
              <button className="secondary chat-channel-open" onClick={() => openChannel(message)}>查看频道</button>}</td>
          <td className="message-body"><span>{message.body}</span><small className="mono identifier">#{message.id}</small></td>
          {canDelete && <td><div className="button-row chat-row-controls">
            <label className="chat-checkbox"><input type="checkbox" checked={checked}
              disabled={Boolean(selection && !sameChannel(selection, message))}
              aria-label={`选择消息 ${message.id}`} onChange={() => selectMessage(message)} />选择</label>
            <button className="danger" onClick={() => setRemoval({ scope: message.scope, channel: message.channel, ids: [message.id] })}>移除</button>
          </div></td>}
        </tr>;
      })} />}
      {page.data && (page.data.newer || page.data.older || cursor) && <div className="details chat-pages"><div className="button-row">
        {cursor && <button className="secondary" onClick={() => move(null)}>最新消息</button>}
        {page.data.newer && <button className="secondary" onClick={() => move('after', page.data.newer)}>较新消息</button>}
        {page.data.older && <button className="secondary" onClick={() => move('before', page.data.older)}>更早消息</button>}
      </div></div>}
    </Card>
    {removal && canDelete && (removal.ids || allowRange) && <RemovalForm
      key={`${removal.scope}:${removal.channel}:${removal.ids?.join(',') ?? 'range'}`}
      target={removal} action={action} close={() => setRemoval(null)}
      complete={(more) => { setSelection(null); if (!more) setRemoval(null); }} />}
  </>;
}
