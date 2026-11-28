import React, { useState } from 'react';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { Badge, Card, formatTime, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const auditPath = '/v1/admin/audit';
const pageSize = 20;
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const actions = {
  ban: '封禁账号', remove_ban: '解除封禁', change_role: '更改权限', kick: '移除席位', close_room: '关闭房间',
  inspect_account_relations: '查看账号关系', remove_account_relation: '移除账号关系',
  inspect_platform_identities: '查询账号渠道身份', unlink_platform_identity: '解除渠道身份绑定',
  add_account_note: '添加客服备注', remove_account_note: '删除客服备注',
  invoke_operation: '调用已登记接口',
  mutate_operation: '执行已登记的运营写入',
  room_admission: '调整房间准入', drain_node: '排空节点', remove_chat_batch: '移除聊天消息', purge_chat_range: '按时间清理聊天消息',
  start_host_cpu_profile: '开始宿主 CPU 采样', stop_host_cpu_profile: '停止宿主 CPU 采样', download_host_cpu_profile: '下载宿主 CPU 采样文件',
  create_season: '创建赛季', grant_assets: '补发资产', publish_config: '发布业务配置',
  append_asset_ledger_annotation: '添加资产流水备注',
  create_tournament: '创建赛事', cancel_tournament: '取消赛事', write_storage_object: '写入存档', delete_storage_object: '删除存档',
  grant_storage_collection: '授予存档集合权限', revoke_storage_collection: '撤销存档集合权限', import_storage_objects: '批量导入存档',
  write_account_save_slot: '写入账号存档槽', delete_account_save_slot: '删除账号存档槽',
  publish_announcement: '发布公告', delete_notification: '删除玩家通知',
  create_scoreboard: '创建普通榜', delete_scoreboard: '下架普通榜', correct_scoreboard_entry: '修正普通榜成绩',
  delete_scoreboard_entry: '移除榜单记录', correct_tournament_rank: '修正赛事胜场', disqualify_tournament_entry: '取消参赛资格',
  correct_historical_tournament_rank: '修正历史赛事胜场', hide_historical_tournament_entry: '隐藏历史赛事成绩',
  update_guild: '编辑公会资料', add_guild_members: '添加公会成员', update_guild_member: '修改公会成员角色',
  remove_guild_member: '移除公会成员', transfer_guild_owner: '转让会长', disband_guild: '强制解散公会',
  submit_guild_application: '代为提交入会申请', decide_guild_application: '处理入会申请',
  submit_guild_applications: '批量代为提交入会申请', decide_guild_applications: '批量处理入会申请',
  ban_guild_members: '封禁公会账号', unban_guild_member: '解除公会封禁',
};
const localizedActions = ['disconnect_game_session', 'revoke_game_session', 'revoke_game_sessions', 'set_mode_admission', 'set_runtime_setting'];

const outcomes = {
  success: { label: '成功', tone: 'green' },
  failed: { label: '失败', tone: 'red' },
  pending: { label: '待确认', tone: 'amber' },
};
const emptyFilter = { actor_id: '', action: '', target: '', from: '', until: '' };

function timestamp(value) {
  if (!value) return '';
  const time = new Date(value);
  if (!Number.isFinite(time.getTime())) throw new Error('请选择有效的筛选时间。');
  return time.toISOString();
}

function AuditActors({ api, refreshKey, choose, close }) {
  const [search, setSearch] = useState('');
  const pager = usePager();
  const page = usePage(api, queryPath(`${auditPath}/actors`, { search, after: pager.cursor }), refreshKey);

  return <Card title="历史操作者" action={<button className="secondary" onClick={close}>关闭查找</button>}>
    <form className="details audit-actor-search" onSubmit={(event) => {
      event.preventDefault();
      setSearch(String(new FormData(event.currentTarget).get('search')).trim());
      pager.reset();
    }}>
      <label>显示名或账号 ID<input name="search" maxLength={128} autoFocus /></label>
      <button className="primary">搜索</button>
    </form>
    <PageStatus page={page} />
    {page.data && <Table headers={['操作者', '账号 ID', '操作']} empty="未找到历史操作者"
      rows={page.data.actors.map((actor) => <tr key={actor.id}>
        <td>{actor.display_name || '账号已移除'}</td><td><span className="mono identifier">{actor.id}</span></td>
        <td><button className="secondary" onClick={() => choose(actor.id)}
          aria-label={`选择操作者 ${actor.display_name || actor.id}`}>选择</button></td>
      </tr>)} />}
    {(pager.previous || page.data?.next) && <div className="details audit-pages">
      <Pagination pager={pager} next={page.data?.next} label="下一页操作者" previousLabel="上一页操作者" />
    </div>}
  </Card>;
}

export function OperatorAudit({ api, refreshKey, open }) {
  const { t } = useLocale();
  const actionName = (key) => localizedActions.includes(key) ? t('audit.' + key) : actions[key] || key;
  const [draft, setDraft] = useState(emptyFilter);
  const [filters, setFilters] = useState(emptyFilter);
  const [error, setError] = useState('');
  const [showActors, setShowActors] = useState(false);
  const pager = usePager();
  const page = usePage(api, queryPath(auditPath, { ...filters, before: pager.cursor, limit: pageSize + 1 }), refreshKey);
  const entries = page.data?.slice(0, pageSize) ?? [];
  const next = page.data?.length > pageSize ? entries.at(-1).id : undefined;

  function update(event) {
    const { name, value } = event.target;
    setDraft((current) => ({ ...current, [name]: value }));
  }

  function apply(event) {
    event.preventDefault();
    try {
      const from = timestamp(draft.from);
      const until = timestamp(draft.until);
      if (from && until && from >= until) throw new Error('截止时间须晚于起始时间。');
      setFilters({ actor_id: draft.actor_id.trim(), action: draft.action.trim(), target: draft.target.trim(), from, until });
      setError('');
      pager.reset();
    } catch (failure) { setError(failure.message); }
  }

  function clear() {
    setDraft(emptyFilter);
    setFilters(emptyFilter);
    setError('');
    pager.reset();
  }

  return <>
    <Card title="审计筛选" action={<button className="secondary" type="button" aria-expanded={showActors}
      onClick={() => setShowActors(!showActors)}>查找操作者</button>}>
      <form className="details" onSubmit={apply}>
        <div className="audit-fields">
          <label>操作者 ID<input name="actor_id" value={draft.actor_id} maxLength={64} pattern={keyPattern} onChange={update} /></label>
          <label>动作<input name="action" value={draft.action} maxLength={64} pattern={keyPattern} list="audit-actions" onChange={update} /></label>
          <datalist id="audit-actions">{[...Object.keys(actions), ...localizedActions].map((key) =>
            <option key={key} value={key} label={actionName(key)} />)}</datalist>
          <label>目标<input name="target" value={draft.target} maxLength={160} onChange={update} /></label>
          <label>起始时间（本地）<input name="from" type="datetime-local" step="1" value={draft.from} onChange={update} /></label>
          <label>截止时间（本地）<input name="until" type="datetime-local" step="1" value={draft.until} onChange={update} /></label>
        </div>
        {error && <p className="notice error" role="alert">{error}</p>}
        <div className="button-row"><button className="primary">应用筛选</button>
          <button className="secondary" type="button" onClick={clear}>清除筛选</button></div>
      </form>
    </Card>
    {showActors && <AuditActors api={api} refreshKey={refreshKey} close={() => setShowActors(false)} choose={(actor_id) => {
      setDraft((current) => ({ ...current, actor_id }));
      setShowActors(false);
    }} />}
    <Card title="操作记录">
      <PageStatus page={page} />
      {page.data && <Table headers={['时间', '操作者', '动作', '目标', '结果', '详情']} empty="没有符合条件的记录"
        rows={entries.map((event) => <tr key={event.id}>
          <td>{formatTime(event.created_at)}</td><td>{event.actor || '账号已移除'}<small className="mono identifier">{event.actor_id}</small></td>
          <td>{actionName(event.action)}</td><td><span className="mono identifier">{event.target}</span></td>
          <td><Badge tone={outcomes[event.outcome]?.tone}>{outcomes[event.outcome]?.label || event.outcome}</Badge></td>
          <td><button className="secondary" onClick={() => open(event)}>查看</button></td>
        </tr>)} />}
      {(pager.previous || next) && <div className="details audit-pages">
        <Pagination pager={pager} next={next} label="更早记录" previousLabel="更新记录" />
      </div>}
    </Card>
  </>;
}
