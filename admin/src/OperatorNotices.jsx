import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Badge, Card, Table } from './OperatorUI.jsx';

const announcementsPath = '/v1/admin/announcements';
const notificationsPath = '/v1/admin/notifications';
const accountPattern = '[A-Za-z0-9_.\\u002d]+';
const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
const numberFormat = new Intl.NumberFormat('zh-CN');
const statusLabels = {
  queued: ['neutral', '待投递'], sending: ['amber', '投递中'], complete: ['green', '投递完成'],
};
const kindLabels = {
  announcement: '运营公告', direct_message: '私聊', friend_request: '好友申请', friend_accepted: '好友确认',
  guild_invite: '公会邀请', party_invite: '组队邀请', asset_grant: '补发资产', tournament_reward: '赛事奖励',
};
const formatDate = (value) => value ? dateFormat.format(new Date(value)) : '—';
const targetLabel = (record) => record.audience === 'all' ? '全部现有账号' : record.account_id;
const itemPath = (base, id) => `${base}/${encodeURIComponent(id)}`;

function useNoticeList(api, base, collection, refreshKey, account = '') {
  const [page, setPage] = useState({ items: [], next: '', busy: true, error: '' });
  const request = useRef(0);

  const load = useCallback(async (before = '') => {
    const version = ++request.current;
    setPage((current) => ({
      items: before ? current.items : [], next: before, busy: true, error: '',
    }));
    const params = new URLSearchParams();
    if (before) params.set('before', before);
    if (account) params.set('account_id', account);
    try {
      const result = await api(params.size ? `${base}?${params}` : base);
      if (version !== request.current) return;
      setPage((current) => ({
        items: before ? [...current.items, ...result[collection]] : result[collection],
        next: result.next || '', busy: false, error: '',
      }));
    } catch (error) {
      if (version === request.current) setPage((current) => ({ ...current, busy: false, error: error.message }));
    }
  }, [api, base, collection, account]);

  useEffect(() => {
    load();
    return () => { request.current++; };
  }, [load, refreshKey]);
  return { page, more: () => load(page.next) };
}

function useNoticeDetail(api, base, id, refreshKey, follow = false) {
  const [detail, setDetail] = useState(null);
  useEffect(() => {
    if (!id) return undefined;
    let active = true;
    let timer;
    setDetail(null);
    async function read() {
      try {
        const item = await api(itemPath(base, id));
        if (!active) return;
        setDetail({ id, item });
        if (follow && (item.status === 'queued' || item.status === 'sending')) timer = setTimeout(read, 1500);
      } catch (error) {
        if (active) setDetail({ id, error: error.message });
      }
    }
    read();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [api, base, id, refreshKey, follow]);
  return detail?.id === id ? detail : null;
}

function ListControls({ page, more }) {
  return (page.error || page.next) && <div className="details operator-message-footer">
    {page.error && <p className="notice error" role="alert">{page.error}</p>}
    {page.next && <button className="secondary" disabled={page.busy} onClick={more}>加载更早记录</button>}
  </div>;
}

function DetailCard({ id, detail, close, children }) {
  const panel = useRef(null);
  useEffect(() => {
    panel.current?.focus({ preventScroll: true });
    panel.current?.scrollIntoView({ block: 'nearest' });
  }, [id]);

  return <Card title="详情" action={<button className="secondary" onClick={close}>关闭详情</button>}>
    <div className="details operator-message-detail" ref={panel} tabIndex={-1}>
      {detail?.error ? <p className="notice error" role="alert">{detail.error}</p> :
        detail?.item ? children(detail.item) : <p role="status">正在读取详情…</p>}
    </div>
  </Card>;
}

function AnnouncementStatus({ status }) {
  const [tone, label] = statusLabels[status] ?? ['neutral', status];
  return <Badge tone={tone}>{label}</Badge>;
}

function AnnouncementComposer({ action, published, cancel }) {
  const [audience, setAudience] = useState('account');
  const [error, setError] = useState('');

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const title = String(fields.get('title')).trim();
    const body = String(fields.get('body')).trim();
    if (!title || !body || [...title].length > 100 || [...body].length > 2000) {
      setError('请填写标题和正文。标题最多 100 字，正文最多 2000 字。');
      return;
    }
    setError('');
    const everyone = audience === 'all';
    const account_id = String(fields.get('account_id') ?? '').trim();
    action({
      title: everyone ? '确认发布全服公告' : '确认发布公告',
      target: everyone ? `《${title}》将写入发布时全部现有账号的收件箱，包括离线账号。` :
        `《${title}》将写入账号 ${account_id} 的收件箱。`,
      path: announcementsPath, method: 'POST', requestKey: crypto.randomUUID(),
      body: everyone ? { audience, title, body } : { audience, account_id, title, body },
      onSuccess: (record) => {
        published(record.id);
        return record.status === 'complete' ? '公告已投递。' : '公告已受理，可在详情中查看投递进度。';
      },
    });
  }

  return <Card title="发布公告" action={<button className="secondary" onClick={cancel}>取消发布</button>}>
    <form className="details operator-message-form" onSubmit={submit}>
      <div className="operator-message-fields">
        <label>受众<select name="audience" aria-label="受众" value={audience} onChange={(event) => setAudience(event.target.value)}>
          <option value="account">指定账号</option><option value="all">全部现有账号</option>
        </select></label>
        {audience === 'account' && <label>收件账号 ID<input name="account_id" required pattern={accountPattern} maxLength={64} /></label>}
      </div>
      {audience === 'all' && <p className="operator-message-help">在线和离线账号都将在收件箱收到公告。</p>}
      <label>标题<input name="title" required maxLength={200} /></label>
      <label>正文<textarea aria-label="正文" name="body" required rows={6} maxLength={4000} /></label>
      {error && <p className="notice error" role="alert">{error}</p>}
      <button className="primary">发布公告</button>
    </form>
  </Card>;
}

export function AnnouncementsPanel({ api, action, writable, refreshKey }) {
  const [composing, setComposing] = useState(false);
  const [selected, setSelected] = useState('');
  const { page, more } = useNoticeList(api, announcementsPath, 'announcements', refreshKey);
  const detail = useNoticeDetail(api, announcementsPath, selected, refreshKey, true);

  return <>
    {composing && writable && <AnnouncementComposer action={action} cancel={() => setComposing(false)} published={(id) => {
      setSelected(id);
      setComposing(false);
    }} />}
    <div className={selected ? 'split' : ''}>
      <Card title="公告记录" action={writable && !composing &&
        <button className="primary" onClick={() => setComposing(true)}>新建公告</button>}>
        <Table headers={['公告', '受众', '投递状态', '写入收件箱', '操作']}
          empty={page.busy ? '正在读取公告…' : '暂无公告'} rows={page.items.map((listed) => {
            const record = selected === listed.id && detail?.item ? detail.item : listed;
            return <tr key={listed.id} className={selected === listed.id ? 'selected' : undefined}>
              <td className="operator-message-title"><b>{record.title}</b><small>{formatDate(record.created_at)}</small></td>
              <td className={record.audience === 'account' ? 'mono identifier' : undefined}>{targetLabel(record)}</td>
              <td><AnnouncementStatus status={record.status} /></td>
              <td>{numberFormat.format(record.delivered)}</td>
              <td><button className="secondary" onClick={() => setSelected(record.id)}
                aria-label={`查看公告 ${record.id}`}>查看</button></td>
            </tr>;
          })} />
        <ListControls page={page} more={more} />
      </Card>
      {selected && <DetailCard id={selected} detail={detail} close={() => setSelected('')}>{(record) => <>
        <div className="button-row"><h3>{record.title}</h3><AnnouncementStatus status={record.status} /></div>
        <p className="operator-message-body">{record.body}</p>
        <dl className="key-values">
          <div><dt>公告 ID</dt><dd className="mono">{record.id}</dd></div>
          <div><dt>受众</dt><dd>{targetLabel(record)}</dd></div>
          <div><dt>已写入收件箱</dt><dd>{numberFormat.format(record.delivered)}</dd></div>
          <div><dt>发布者账号</dt><dd className="mono identifier">{record.created_by}</dd></div>
          <div><dt>发布于</dt><dd>{formatDate(record.created_at)}</dd></div>
          {record.completed_at && <div><dt>完成于</dt><dd>{formatDate(record.completed_at)}</dd></div>}
        </dl>
      </>}</DetailCard>}
    </div>
  </>;
}

function InboxStatus({ record }) {
  if (record.deleted_at) return <Badge tone="red">已删除</Badge>;
  return record.read_at ? <Badge>已读</Badge> : <Badge tone="amber">未读</Badge>;
}

function RemoveNotification({ record, action, removed }) {
  const [error, setError] = useState('');
  return <form className="operator-message-form" onSubmit={(event) => {
    event.preventDefault();
    const reason = String(new FormData(event.currentTarget).get('reason')).trim();
    if (!reason || [...reason].length > 160) {
      setError('请输入 1 至 160 字的删除原因。');
      return;
    }
    setError('');
    action({
      title: '删除玩家通知', target: `从账号 ${record.account_id} 的收件箱删除通知 ${record.id}。`,
      path: itemPath(notificationsPath, record.id), method: 'DELETE', destructive: true, body: { reason },
      onSuccess: () => {
        removed();
        return '通知已从玩家收件箱移除。';
      },
    });
  }}>
    <label>删除原因<input name="reason" required maxLength={320} /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <button className="danger">删除通知</button>
  </form>;
}

export function NotificationsPanel({ api, action, deletable, refreshKey }) {
  const [account, setAccount] = useState('');
  const [selected, setSelected] = useState('');
  const [updated, setUpdated] = useState(0);
  const revision = refreshKey + updated;
  const { page, more } = useNoticeList(api, notificationsPath, 'notifications', revision, account);
  const detail = useNoticeDetail(api, notificationsPath, selected, revision);

  return <div className={selected ? 'split' : ''}>
    <Card title="玩家收件箱">
      <div className="operator-message-search">
        <form className="inline-form" onSubmit={(event) => {
          event.preventDefault();
          setAccount(String(new FormData(event.currentTarget).get('account_id')).trim());
          setSelected('');
          setUpdated((value) => value + 1);
        }}>
          <label>收件账号 ID<input name="account_id" pattern={accountPattern} maxLength={64} placeholder="全部账号" /></label>
          <button className="secondary" disabled={page.busy}>筛选收件人</button>
        </form>
        <form className="inline-form" onSubmit={(event) => {
          event.preventDefault();
          const id = String(new FormData(event.currentTarget).get('id'));
          if (id === selected) setUpdated((value) => value + 1);
          else setSelected(id);
        }}>
          <label>通知 ID<input name="id" inputMode="numeric" pattern="[1-9][0-9]*" maxLength={19} required /></label>
          <button className="secondary">查看通知 ID</button>
        </form>
      </div>
      <Table headers={['通知', '收件账号', '状态', '操作']}
        empty={page.busy ? '正在读取通知…' : '暂无匹配通知'} rows={page.items.map((record) =>
          <tr key={record.id} className={selected === record.id ? 'selected' : undefined}>
            <td className="operator-message-title"><b>{kindLabels[record.kind] ?? record.kind}</b>
              <small>{formatDate(record.created_at)}</small><small className="mono">ID {record.id}</small></td>
            <td className="mono identifier">{record.account_id}</td>
            <td><InboxStatus record={record} /></td>
            <td><button className="secondary" onClick={() => setSelected(record.id)}
              aria-label={`查看通知 ${record.id}`}>查看</button></td>
          </tr>)} />
      <ListControls page={page} more={more} />
    </Card>
    {selected && <DetailCard id={selected} detail={detail} close={() => setSelected('')}>{(record) => {
      const announcement = record.kind === 'announcement' ? record.data?.data : null;
      return <>
        <div className="button-row"><h3>{kindLabels[record.kind] ?? record.kind}</h3><InboxStatus record={record} /></div>
        <dl className="key-values">
          <div><dt>通知 ID</dt><dd className="mono">{record.id}</dd></div>
          <div><dt>收件账号</dt><dd className="mono identifier">{record.account_id}</dd></div>
          <div><dt>写入于</dt><dd>{formatDate(record.created_at)}</dd></div>
          {record.read_at && <div><dt>阅读于</dt><dd>{formatDate(record.read_at)}</dd></div>}
          {record.deleted_at && <div><dt>删除于</dt><dd>{formatDate(record.deleted_at)}</dd></div>}
        </dl>
        {announcement ? <><b>{announcement.title}</b><p className="operator-message-body">{announcement.body}</p></> :
          <pre className="operator-message-data">{JSON.stringify(record.data, null, 2)}</pre>}
        {deletable && !record.deleted_at && <RemoveNotification key={record.id} record={record} action={action}
          removed={() => setUpdated((value) => value + 1)} />}
      </>;
    }}</DetailCard>}
  </div>;
}
