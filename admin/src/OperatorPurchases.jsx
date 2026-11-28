import React, { useState } from 'react';
import { Card, formatTime, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const purchasePath = '/v1/admin/platform-purchases';
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const purchaseKey = (order) => `${order.provider}/${order.order_id}`;
const purchaseAmount = (order) => `${order.amount} ${order.currency}`;

function PurchaseDetails({ api, selected, close, refreshKey }) {
  const path = `${purchasePath}/${encodeURIComponent(selected.provider)}/${encodeURIComponent(selected.order_id)}`;
  const page = usePage(api, path, refreshKey);
  const order = page.data;
  return <Card title="订单详情" action={<button className="secondary" onClick={close}>关闭详情</button>}>
    <PageStatus page={page} />
    {order && <div className="details">
      <dl className="key-values">
        <div><dt>渠道</dt><dd>{order.provider}</dd></div>
        <div><dt>订单号</dt><dd className="mono identifier">{order.order_id}</dd></div>
        <div><dt>账号 ID</dt><dd className="mono identifier">{order.account_id}</dd></div>
        <div><dt>角色 ID</dt><dd className="mono identifier">{order.character_id}</dd></div>
        <div><dt>商品键</dt><dd>{order.product}</dd></div>
        <div><dt>金额（平台最小单位）</dt><dd className="mono">{purchaseAmount(order)}</dd></div>
        <div><dt>发货记录时间</dt><dd>{formatTime(order.recorded_at)}</dd></div>
        <div><dt>金币</dt><dd>{order.gold}</dd></div>
        <div><dt>道具</dt><dd>{order.item.key ? `${order.item.key} × ${order.item.quantity}` : '—'}</dd></div>
        <div><dt>关联资产流水 ID</dt><dd className="mono identifier">{order.ledger_id || '—'}</dd></div>
      </dl>
    </div>}
  </Card>;
}

export function OperatorPurchases({ api, refreshKey }) {
  const [filters, setFilters] = useState({});
  const [selected, setSelected] = useState(null);
  const [error, setError] = useState('');
  const pager = usePager();
  const page = usePage(api, queryPath(purchasePath, { ...filters, after: pager.cursor }), refreshKey);

  function apply(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    try {
      const from = fields.get('from') ? new Date(fields.get('from')).toISOString() : '';
      const until = fields.get('until') ? new Date(fields.get('until')).toISOString() : '';
      if (from && until && from >= until) {
        setError('截止时间须晚于起始时间。');
        return;
      }
      setFilters({
        provider: String(fields.get('provider')).trim(), account_id: String(fields.get('account_id')).trim(),
        order_id: String(fields.get('order_id')).trim(), from, until,
      });
      setError('');
      setSelected(null);
      pager.reset();
    } catch {
      setError('请选择有效的筛选时间。');
    }
  }

  function clear() {
    setFilters({});
    setError('');
    setSelected(null);
    pager.reset();
  }

  return <>
    <Card title="订单筛选">
      <form className="details" onSubmit={apply} onReset={clear}>
        <div className="storage-fields">
          <label>渠道<input name="provider" maxLength={24} pattern={keyPattern} placeholder="如 steam" /></label>
          <label>账号 ID<input name="account_id" maxLength={64} pattern={keyPattern} /></label>
          <label>订单号<input name="order_id" maxLength={64} pattern={keyPattern} /></label>
          <label>起始时间（本地）<input name="from" type="datetime-local" step="1" /></label>
          <label>截止时间（本地）<input name="until" type="datetime-local" step="1" /></label>
        </div>
        {error && <p className="notice error" role="alert">{error}</p>}
        <div className="button-row"><button className="primary">应用筛选</button>
          <button className="secondary" type="reset">清除筛选</button></div>
      </form>
    </Card>
    <div className={selected ? 'split' : undefined}>
      <Card title="已发货订单">
        <PageStatus page={page} />
        {page.data && <Table headers={['发货记录时间', '渠道与订单号', '账号 ID', '商品键', '金额（平台最小单位）', '操作']}
          empty="没有符合条件的订单" rows={page.data.purchases.map((order) => <tr key={purchaseKey(order)}
            className={selected && purchaseKey(selected) === purchaseKey(order) ? 'selected' : undefined}>
            <td>{formatTime(order.recorded_at)}</td><td>{order.provider}<small className="mono identifier">{order.order_id}</small></td>
            <td><span className="mono identifier">{order.account_id}</span></td><td>{order.product}</td>
            <td className="mono">{purchaseAmount(order)}</td>
            <td><button className="secondary" onClick={() => setSelected(order)}
              aria-label={`查看订单 ${order.provider} ${order.order_id}`}>查看</button></td>
          </tr>)} />}
        {(pager.previous || page.data?.next) && <div className="details storage-pagination">
          <Pagination pager={pager} next={page.data?.next} onMove={() => setSelected(null)} />
        </div>}
      </Card>
      {selected && <PurchaseDetails api={api} selected={selected} close={() => setSelected(null)} refreshKey={refreshKey} />}
    </div>
  </>;
}
