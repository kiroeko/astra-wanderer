import React, { useState } from 'react';
import { X } from 'lucide-react';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { RoomInspection } from './RoomInspection.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const path = '/v1/admin/rooms';
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const roomLabel = /^([a-z0-9_.-]{1,24})=([A-Za-z0-9_.-]{1,48})$/;
const seatStates = { reserved: '已预留', connected: '已连接', reconnecting: '待重连' };

export function RoomStatus({ room }) {
  const { t } = useLocale();
  if (room.failure) return <Badge tone="red">{t('room.unavailable')}</Badge>;
  if (room.draining) return <Badge tone="amber">{t('room.draining')}</Badge>;
  return room.accepting ? <Badge tone="green">{t('room.open')}</Badge> : <Badge tone="amber">{t('room.locked')}</Badge>;
}

export function SeatMeter({ room }) {
  const { t, number } = useLocale();
  const used = room.connected + room.reserved + room.reconnecting;
  return <div className="seat-meter"><progress max={room.capacity} value={used} aria-label={t('room.seats')} /><span>{number(used)} / {number(room.capacity)}</span></div>;
}

function RoomVisibility({ room }) {
  if (room.parent_room_id) return <Badge>子房</Badge>;
  if (room.unlisted) return <Badge>不公开</Badge>;
  if (!room.listed) return <Badge tone="amber">目录待发布</Badge>;
  return <Badge tone="green">公开</Badge>;
}

function RegionHotspots({ region }) {
  const [ranking, setRanking] = useState('subscribed_hot_cells');
  return <section aria-label="空间热点">
    <div className="card-heading"><h2>空间热点</h2>
      <select aria-label="热点排序" value={ranking} onChange={(event) => setRanking(event.target.value)}>
        <option value="subscribed_hot_cells">按订阅人数</option><option value="hot_cells">按所在格人数</option>
      </select>
    </div>
    <div className="details">
      <dl className="key-values"><div><dt>采样 tick</dt><dd>{region.tick}</dd></div>
        <div><dt>活跃区块</dt><dd>{region.active_chunks}</dd></div>
        <div><dt>待发分片席位</dt><dd>{region.transferring_seats} / {region.connected_seats}</dd></div>
        <div><dt>近 {region.window_ticks} tick 入队</dt><dd>{(region.patch_bytes / 1024).toFixed(1)} KiB</dd></div>
        <div><dt>背压席位 tick</dt><dd>{region.backpressured_seat_ticks}</dd></div></dl>
    </div>
    <Table headers={['空间 / 格坐标', '玩家', '订阅', '记录', '事件']} empty="当前没有热点格子"
      rows={(region[ranking] ?? []).map((cell) => <tr key={`${cell.space}/${cell.x}/${cell.z}`}>
        <td className="mono">{cell.space} / ({cell.x}, {cell.z})</td><td>{cell.players}</td>
        <td>{cell.subscribers}</td><td>{cell.records}</td><td>{cell.events}</td></tr>)} />
  </section>;
}

function RoomDetails({ selected, api, can, action, refreshKey, close }) {
  const roomPath = `${path}/${encodeURIComponent(selected.id)}`;
  const page = usePage(api, roomPath, refreshKey);
  const room = page.data;
  return <Card title={room?.name ?? selected.name} action={<div className="button-row">
    <button className="secondary" disabled={page.loading} onClick={page.refresh}>刷新详情</button>
    <button className="icon-button" onClick={close} aria-label="关闭房间详情"><X size={18} /></button>
  </div>}>
    <PageStatus page={page} />
    {room && <>
      <div className="details"><span className="mono identifier">{room.id}</span><span>{room.node.id}</span><RoomStatus room={room} />
        {room.parent_room_id && <p>上层房间 <span className="mono identifier">{room.parent_room_id}</span></p>}
        <dl className="key-values"><div><dt>权威 tick</dt><dd>{room.metrics.tick}</dd></div>
          <div><dt>峰值耗时</dt><dd>{room.metrics.peak_step_ms.toFixed(2)} ms</dd></div>
          <div><dt>输入队列</dt><dd>{room.metrics.input_queue}</dd></div><div><dt>慢帧</dt><dd>{room.metrics.slow_steps}</dd></div></dl>
        {(can('rooms.admission') || can('rooms.close')) && <div className="button-row">
          {can('rooms.admission') && <button className="secondary" disabled={room.draining && !room.accepting}
            onClick={() => action({ title: room.accepting ? '暂停接收新玩家' : '恢复接收新玩家', target: room.name,
              path: `${roomPath}/admission`, method: 'PATCH', body: { accepting: !room.accepting } })}>
            {room.accepting ? '暂停接收' : '恢复接收'}</button>}
          {can('rooms.close') && <button className="danger" onClick={() => action({
            title: '关闭房间', target: room.name, path: roomPath, method: 'DELETE', destructive: true,
          }, true)}>关闭房间</button>}
        </div>}
      </div>
      <Table headers={['角色', '席位', ...(can('rooms.kick') ? ['操作'] : [])]} empty="本房间当前没有席位"
        rows={room.members.map((member) => <tr key={member.character_id}>
          <td><span className="mono identifier">{member.character_id}</span><small>{member.actor_id ? `Actor ${member.actor_id}` : '尚未入房'}</small></td>
          <td>{seatStates[member.state] ?? member.state}</td>
          {can('rooms.kick') && <td><button className="danger" onClick={() => action({
            title: '移除席位', target: member.character_id, path: `${roomPath}/kick`, method: 'POST', body: { character_id: member.character_id },
          })}>踢出</button></td>}
        </tr>)} />
      {room.metrics.region && <RegionHotspots region={room.metrics.region} />}
      <RoomInspection roomId={room.id} canReadState={can('rooms.inspect')} api={api} />
    </>}
  </Card>;
}

export function OperatorRoomDirectory({ nodes, can, action, api, refreshKey }) {
  const [filter, setFilter] = useState({});
  const [selected, setSelected] = useState(null);
  const [error, setError] = useState('');
  const [detailRefresh, setDetailRefresh] = useState(0);
  const pager = usePager();
  const page = usePage(api, queryPath(path, { ...filter, after: pager.cursor }), refreshKey);

  function setSearch(next) {
    setFilter(next);
    setError('');
    setSelected(null);
    pager.reset();
    page.refresh();
  }

  function apply(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const filters = {};
    for (const field of ['id', 'node', 'mode', 'name', 'visibility', 'min_connected', 'max_connected']) {
      filters[field] = String(fields.get(field)).trim();
    }
    if (filters.min_connected !== '' && filters.max_connected !== '' && Number(filters.min_connected) > Number(filters.max_connected)) {
      setError('最少连接人数须小于或等于最多连接人数。');
      return;
    }
    const labels = String(fields.get('labels')).trim();
    if (labels) {
      const terms = labels.split(',');
      if (terms.length > 8) {
        setError('最多填写 8 个标签。');
        return;
      }
      for (const term of terms) {
        const match = roomLabel.exec(term.trim());
        if (!match || Object.hasOwn(filters, `label.${match[1]}`)) {
          setError('每个标签用键=值填写，多个标签用逗号隔开，键不能重复。');
          return;
        }
        filters[`label.${match[1]}`] = match[2];
      }
    }
    setSearch(filters);
  }

  function roomAction(operation, closesRoom = false) {
    action({ ...operation, onSuccess: () => {
      page.refresh();
      if (closesRoom) setSelected(null);
      else setDetailRefresh((previous) => previous + 1);
      return `${operation.title}成功。`;
    } });
  }

  return <>
    <Card title="房间筛选">
      <form className="details" onSubmit={apply} onReset={() => setSearch({})}>
        <div className="storage-fields">
          <label>房间 ID<input name="id" maxLength={64} pattern={keyPattern} /></label>
          <label>房间名称<input name="name" maxLength={64} /></label>
          <label>宿主 ID<input name="node" maxLength={64} list="room-host-ids" pattern={keyPattern} /></label>
          <datalist id="room-host-ids">{nodes.filter(({ role }) => role !== 'matchmaker').map(({ id }) => <option key={id} value={id} />)}</datalist>
          <label>玩法<input name="mode" maxLength={64} pattern={keyPattern} /></label>
          <label>可见性<select name="visibility" aria-label="可见性">
            <option value="">全部</option><option value="public">公开根房</option><option value="unlisted">不公开根房</option><option value="child">子房</option>
          </select></label>
          <label>最少连接人数<input type="number" name="min_connected" min="0" max="64" step="1" /></label>
          <label>最多连接人数<input type="number" name="max_connected" min="0" max="64" step="1" /></label>
          <label>标签条件<input name="labels" maxLength={600} placeholder="phase=waiting,zone=east" /></label>
        </div>
        {error && <p className="notice error" role="alert">{error}</p>}
        <div className="button-row"><button className="primary">应用筛选</button>
          <button className="secondary" type="reset">清除筛选</button></div>
      </form>
    </Card>
    <div className={selected ? 'split' : undefined}>
      <Card title="房间列表">
        <PageStatus page={page} />
        {page.data && <Table headers={['房间', '宿主', '可见性', '状态', '席位', '详情']} empty="没有符合条件的房间"
          rows={page.data.rooms.map((room) => <tr key={room.id} className={room.id === selected?.id ? 'selected' : undefined}>
            <td><b>{room.name}</b><small>{room.mode}</small><small className="mono identifier">{room.id}</small>
              <small>{Object.entries(room.labels ?? {}).map(([key, value]) => `${key}=${value}`).join(' · ')}</small></td>
            <td className="mono identifier">{room.node.id}</td><td><RoomVisibility room={room} /></td>
            <td><RoomStatus room={room} /></td><td><SeatMeter room={room} />
              <small>在线 {room.connected} · 预留 {room.reserved} · 重连 {room.reconnecting}</small></td>
            <td><button className="secondary" onClick={() => setSelected(room)} aria-label={`查看房间 ${room.id}`}>查看</button></td>
          </tr>)} />}
        {(pager.previous || page.data?.next) && <div className="details storage-pagination">
          <Pagination pager={pager} next={page.data?.next} onMove={() => setSelected(null)} />
        </div>}
      </Card>
      {selected && <RoomDetails key={selected.id} selected={selected} api={api} can={can}
        action={roomAction} refreshKey={`${refreshKey}/${detailRefresh}`} close={() => setSelected(null)} />}
    </div>
  </>;
}
