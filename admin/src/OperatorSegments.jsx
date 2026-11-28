import React, { useState } from 'react';
import { Card, formatTime, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const base = '/v1/admin/segments';

function SegmentMembers({ path, api, refreshKey }) {
  const pager = usePager();
  const page = usePage(api, queryPath(`${path}/members`, { after: pager.cursor }), refreshKey);
  return <section>
    <PageStatus page={page} />
    {page.data && <>
      <div className="details"><small>成员计算时间 {formatTime(page.data.as_of)}</small></div>
      <Table headers={['账号', '注册时间']} empty="没有匹配的账号" rows={page.data.members.map((member) =>
        <tr key={member.id}><td><b>{member.display_name}</b><small className="mono identifier">{member.id}</small></td>
          <td>{formatTime(member.created_at)}</td></tr>)} />
      {(pager.previous || page.data.next) && <div className="details account-pages">
        <Pagination pager={pager} next={page.data.next} label="下一页成员" previousLabel="上一页成员" />
      </div>}
    </>}
  </section>;
}

function SegmentDetails({ id, api, canReadMembers, refreshKey, close }) {
  const [membersOpen, setMembersOpen] = useState(false);
  const path = `${base}/${encodeURIComponent(id)}`;
  const count = usePage(api, `${path}/count`, refreshKey);
  return <Card title={id} action={<button className="secondary" onClick={close}>关闭分群详情</button>}>
    <PageStatus page={count} />
    {count.data && <div className="details">
      <dl className="key-values">
        <div><dt>匹配账号数</dt><dd>{count.data.count}</dd></div>
        <div><dt>计数时间</dt><dd>{formatTime(count.data.as_of)}</dd></div>
      </dl>
      <button className="secondary" onClick={count.refresh}>重新计数</button>
    </div>}
    {canReadMembers && <>
      <div className="details"><button className="secondary" aria-expanded={membersOpen}
        onClick={() => setMembersOpen(!membersOpen)}>{membersOpen ? '收起成员' : '查看成员'}</button></div>
      {membersOpen && <SegmentMembers path={path} api={api} refreshKey={refreshKey} />}
    </>}
  </Card>;
}

export function OperatorSegments({ api, canReadMembers, refreshKey }) {
  const [selected, setSelected] = useState('');
  const catalog = usePage(api, base, refreshKey);
  const removed = catalog.data && !catalog.data.segments.some(({ id }) => id === selected);
  const active = removed ? '' : selected;
  return <div className={active ? 'split' : undefined}>
    <Card title="分群列表">
      <PageStatus page={catalog} />
      {catalog.data && <Table headers={['分群键', '规则说明', '操作']} empty="服务器未登记分群" rows={catalog.data.segments.map((segment) =>
        <tr key={segment.id} className={segment.id === active ? 'selected' : undefined}>
          <td className="mono identifier">{segment.id}</td><td className="message-body">{segment.description || '—'}</td>
          <td><button className="secondary" aria-label={`查询分群 ${segment.id}`} onClick={() => setSelected(segment.id)}>查询</button></td>
        </tr>)} />}
    </Card>
    {active && <SegmentDetails key={active} id={active} api={api} canReadMembers={canReadMembers}
      refreshKey={refreshKey} close={() => setSelected('')} />}
  </div>;
}
