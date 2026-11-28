import React, { useState } from 'react';
import { Badge, Card, formatTime, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const states = { friend: '好友', incoming: '收到的申请', outgoing: '发出的申请', blocked: '已屏蔽' };

function RelationRemoval({ account, counterpart, path, state, action, done, close }) {
  const [error, setError] = useState('');
  return <form className="details account-editor" onSubmit={(event) => {
    event.preventDefault();
    const reason = String(new FormData(event.currentTarget).get('reason')).trim();
    if (!reason || [...reason].length > 160) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    setError('');
    const title = state === 'friend' ? '移除好友关系' : '撤销好友申请';
    action({ title, target: `${account.display_name} · ${counterpart.display_name}（${counterpart.id}）`,
      path: `${path}/${encodeURIComponent(counterpart.id)}`, method: 'DELETE', body: { reason },
      destructive: true, requestKey: crypto.randomUUID(),
      onSuccess: () => { done(); return `${title}成功。`; } });
  }}>
    <p>{account.display_name} · {counterpart.display_name}</p>
    <label>操作原因<input name="reason" maxLength={320} required autoFocus /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row">
      <button className="danger">核对关系操作</button>
      <button className="secondary" type="button" onClick={close}>取消</button>
    </div>
  </form>;
}

export function AccountRelations({ account, api, action, canWrite, refreshKey }) {
  const [state, setState] = useState('friend');
  const [open, setOpen] = useState(false);
  const [removal, setRemoval] = useState(null);
  const pager = usePager();
  const path = `/v1/admin/accounts/${encodeURIComponent(account.id)}/relations`;
  const page = usePage(api, open ? queryPath(path, { state, after: pager.cursor }) : null, refreshKey);
  const canRemove = canWrite && state !== 'blocked';
  return <Card title="好友与屏蔽关系" action={!open &&
    <button className="secondary" onClick={() => setOpen(true)}>查看关系</button>}>
    {open && <>
      <div className="details"><label><span id="account-relation-state">关系状态</span>
        <select aria-labelledby="account-relation-state" value={state} onChange={(event) => {
          setState(event.target.value);
          setRemoval(null);
          pager.reset();
        }}>
          {Object.entries(states).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
        </select></label></div>
      {canRemove && removal && <RelationRemoval key={`${state}/${removal.id}`} account={account} counterpart={removal}
        path={path} state={state} action={action} close={() => setRemoval(null)}
        done={() => { setRemoval(null); pager.reset(); }} />}
      <PageStatus page={page} />
      {page.data && <>
        <Table headers={['关联账号', '关系建立时间', ...(state === 'friend' ? ['在线状态'] : []), ...(canRemove ? ['操作'] : [])]}
          empty={`暂无${states[state]}`} rows={page.data.relations.map(({ account: counterpart, created_at }) =>
            <tr key={counterpart.id}>
              <td><b>{counterpart.display_name}</b><small className="mono identifier">{counterpart.id}</small></td>
              <td>{formatTime(created_at)}</td>
              {state === 'friend' && <td><Badge tone={counterpart.online ? 'green' : 'neutral'}>{counterpart.online ? '在线' : '离线'}</Badge></td>}
              {canRemove && <td><button className="danger" onClick={() => setRemoval(counterpart)}>
                {state === 'friend' ? '移除好友' : '撤销申请'}</button></td>}
            </tr>)} />
        {(pager.previous || page.data.next_cursor) && <div className="details account-pages">
          <Pagination pager={pager} next={page.data.next_cursor} label="下一页关系" previousLabel="上一页关系"
            onMove={() => setRemoval(null)} />
        </div>}
      </>}
    </>}
  </Card>;
}
