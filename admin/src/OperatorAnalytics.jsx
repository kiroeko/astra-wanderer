import React, { useCallback, useState } from 'react';
import { Card, formatTime, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const empty = { kind: '', mode: '', room: '' };
const namePattern = '[A-Za-z0-9_.\\-]+';
const names = {
  'room.created': '创建房间', 'room.removed': '移除房间', 'seat.joined': '加入席位', 'seat.resumed': '恢复席位', 'seat.left': '离开席位',
};

export function OperatorAnalytics({ api, refreshKey, showAccounts }) {
  const [filters, setFilters] = useState(empty);
  const pager = usePager();
  const read = useCallback(async (path) => {
    const raw = await api(path, { responseType: 'text' });
    return JSON.parse(raw, (_key, value, context) => typeof value === 'number' && typeof JSON.rawJSON === 'function'
      ? JSON.rawJSON(context.source) : value);
  }, [api]);
  const page = usePage(read, queryPath('/v1/admin/analytics', { ...filters, after: pager.cursor }), refreshKey);
  const headers = ['记录时间', '事件', '模式 / 房间', ...(showAccounts ? ['关联账号'] : []), '属性'];

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    setFilters(Object.fromEntries(Object.keys(empty).map(key => [key, String(fields.get(key)).trim()])));
    pager.reset();
  }

  return <Card title="分析事件" action={<button className="secondary" onClick={page.refresh}>刷新事件</button>}>
    <form className="details filter-grid" onSubmit={submit}>
      <label>事件类型<input name="kind" maxLength={64} pattern={namePattern} list="analytics-event-kinds" /></label>
      <datalist id="analytics-event-kinds">{Object.keys(names).map(kind => <option key={kind} value={kind}>{names[kind]}</option>)}</datalist>
      <label>模式<input name="mode" maxLength={64} pattern={namePattern} /></label>
      <label>房间 ID<input name="room" maxLength={64} pattern={namePattern} /></label>
      <div className="button-row"><button className="primary">筛选</button><button type="reset" className="secondary" onClick={() => {
        setFilters(empty);
        pager.reset();
      }}>清空筛选</button></div>
    </form>
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={headers} empty="没有符合条件的分析事件" rows={page.data.events.map(event => <tr key={event.sequence}>
        <td>{formatTime(event.recorded_at)}</td>
        <td><b>{names[event.kind] ?? event.kind}</b>{names[event.kind] && <small className="mono">{event.kind}</small>}</td>
        <td>{event.mode || '—'}{event.room && <small className="mono identifier">{event.room}</small>}</td>
        {showAccounts && <td className="mono identifier">{event.account_id || '—'}</td>}
        <td><details><summary>查看属性</summary><pre>{JSON.stringify(event.properties, null, 2)}</pre></details></td>
      </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details">
        <Pagination pager={pager} next={page.data.next_cursor} label="下一页事件" previousLabel="上一页事件" />
      </div>}
    </>}
  </Card>;
}
