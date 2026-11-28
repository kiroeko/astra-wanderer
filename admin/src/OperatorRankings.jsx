import React, { useState } from 'react';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';

const boardsPath = '/v1/admin/scoreboards';
const tournamentsPath = '/v1/admin/tournaments';
const tournamentCatalogPath = '/v1/admin/rankings/tournaments';
const keyPattern = '[A-Za-z0-9_.\\u002d]+';
const orders = { descending: '高分优先', ascending: '低分优先' };
const rules = { best: '保留最佳成绩', replace: '以新成绩替换', increment: '累计加分', decrement: '累计扣分' };
const timeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'short' });
const windowTimeFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' });
const formatTime = (value) => value ? timeFormat.format(new Date(value)) : '—';

function writeReason(value) {
  const reason = String(value).trim();
  if (!reason || [...reason].length > 160) throw new Error('操作原因需要 1 至 160 个字符。');
  return reason;
}

function exactScore(value) {
  const text = String(value).trim();
  const score = Number(text);
  if (!/^-?\d+$/.test(text) || !Number.isSafeInteger(score)) throw new Error('分数必须是有效的安全范围整数。');
  return score;
}

function exactWins(value) {
  const wins = String(value).trim();
  if (!/^\d{1,20}$/.test(wins) || BigInt(wins) > (1n << 64n) - 1n) throw new Error('胜场必须是有效的非负整数。');
  return BigInt(wins).toString();
}

function CreateBoard({ action, close, created }) {
  const [schedule, setSchedule] = useState('none');
  const [error, setError] = useState('');
  function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    try {
      const reason = writeReason(form.get('reason'));
      const name = String(form.get('name')).trim();
      if (!name || [...name].length > 32) throw new Error('榜单名称需要 1 至 32 个字符。');
      const resetSeconds = Number(form.get('reset_seconds'));
      const offset = Number(form.get('reset_offset_seconds'));
      if (offset > 0 && offset >= resetSeconds) throw new Error('周期偏移必须小于重置周期。');
      setError('');
      action({
        title: '创建普通榜', target: name, path: boardsPath, method: 'POST', requestKey: crypto.randomUUID(),
        body: { key: form.get('key'), name, order: form.get('order'), rule: form.get('rule'), reason,
          reset_seconds: resetSeconds, reset_offset_seconds: offset, reset_cron: String(form.get('reset_cron') ?? '').trim(),
          max_submissions: Number(form.get('max_submissions')) },
        onSuccess: (board) => { created(board); return `已创建榜单「${board.name}」。`; },
      });
    } catch (failure) { setError(failure.message); }
  }
  return <Card title="创建普通榜"><form className="ranking-form details" onSubmit={submit}>
    <div className="ranking-fields">
      <label>榜单键<input name="key" pattern={keyPattern} maxLength={64} required autoFocus /></label>
      <label>榜单名称<input name="name" maxLength={64} required /></label>
      <label>排序方式<select aria-label="排序方式" name="order">
        {Object.entries(orders).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
      </select></label>
      <label>提交规则<select aria-label="提交规则" name="rule">
        {Object.entries(rules).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
      </select></label>
      <label>每窗口提交上限（0 为不限）<input name="max_submissions" type="number" min="0" max="4294967295" defaultValue="0" required /></label>
      <label>重置方式<select aria-label="重置方式" value={schedule} onChange={(event) => setSchedule(event.target.value)}>
        <option value="none">永久</option><option value="interval">固定周期</option><option value="cron">Cron（UTC）</option>
      </select></label>
      {schedule === 'interval' && <><label>重置周期（秒）<input name="reset_seconds" type="number" min="1" max="4294967295" required /></label>
        <label>周期偏移（秒）<input name="reset_offset_seconds" type="number" min="0" max="4294967295" defaultValue="0" required /></label></>}
      {schedule === 'cron' && <label>五字段 Cron（UTC）<input name="reset_cron" placeholder="0 0 * * *" maxLength={128} required /></label>}
    </div>
    <label>操作原因<input name="reason" maxLength={320} required /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row"><button className="primary">提交创建</button>
      <button className="secondary" type="button" onClick={close}>取消</button></div>
  </form></Card>;
}

function ScoreboardDirectory({ page, pager, selected, choose }) {
  return <><PageStatus page={page} />{page.data && <>
    <Table headers={['普通榜', '排序', '提交规则', '重置', '操作']} rows={(page.data.boards ?? []).map((board) => <tr
      key={board.id} className={board.id === selected?.id ? 'selected' : undefined}>
      <td><b>{board.name}</b><small className="mono">{board.key}</small></td><td>{orders[board.order]}</td><td>{rules[board.rule]}</td>
      <td>{board.reset_cron ? `${board.reset_cron} UTC` : board.reset_seconds ? `每 ${board.reset_seconds} 秒` : '永久'}</td>
      <td><button className="secondary" onClick={() => choose(board)} aria-label={`查看普通榜 ${board.name}`}>查看榜单</button></td>
    </tr>)} />
    {(pager.previous || page.data.next_key) && <div className="ranking-pagination details"><Pagination pager={pager} next={page.data.next_key} /></div>}
  </>}</>;
}

function TournamentDirectory({ page, pager, selected, choose }) {
  return <><PageStatus page={page} />{page.data && <>
    <Table headers={['赛事', '开赛时间', '结束时间', '报名', '操作']} rows={(page.data.tournaments ?? []).map((tournament) => <tr
      key={tournament.id} className={tournament.id === selected?.id ? 'selected' : undefined}>
      <td><b>{tournament.name}</b><small className="mono">{tournament.mode}{tournament.canceled_at ? ' · 已取消' : ''}</small></td><td>{formatTime(tournament.starts_at)}</td>
      <td>{formatTime(tournament.ends_at)}</td><td>{tournament.entrant_count}</td>
      <td><button className="secondary" onClick={() => choose(tournament)} aria-label={`查看赛事榜 ${tournament.name}`}>查看榜单</button></td>
    </tr>)} />
    {(pager.previous || page.data.next_cursor) && <div className="ranking-pagination details"><Pagination pager={pager} next={page.data.next_cursor} /></div>}
  </>}</>;
}

function ScoreWindows({ page, pager, selected, choose }) {
  const closed = page.data?.closed ?? [];
  const options = selected && !closed.some((window) => window.id === selected.id) ? [selected, ...closed] : closed;
  return <><PageStatus page={page} />{page.data && <div className="ranking-window-picker">
    <label>榜单窗口<select aria-label="榜单窗口" value={selected?.id ?? ''} onChange={(event) =>
      choose(options.find((window) => String(window.id) === event.target.value) ?? null)}>
      <option value="">当前窗口</option>{options.map((window) => <option key={window.id} value={window.id}>
        {windowTimeFormat.format(new Date(window.starts_at))} 至 {windowTimeFormat.format(new Date(window.ends_at))}（{window.id}）
      </option>)}
    </select></label>
    <Pagination pager={pager} next={page.data.next_before} label="更早窗口" previousLabel="较新窗口" />
  </div>}</>;
}

function CharacterFilter({ selected, filter }) {
  const [value, setValue] = useState(selected);
  return <form className="inline-form ranking-filter" onSubmit={(event) => { event.preventDefault(); filter(value.trim()); }}>
    <label>角色 ID<input value={value} placeholder="按完整 ID 查询" maxLength={64} pattern={keyPattern}
      onChange={(event) => setValue(event.target.value)} /></label>
    <button className="secondary">查询成绩</button>
    {selected && <button className="secondary" type="button" onClick={() => { setValue(''); filter(''); }}>清除筛选</button>}
  </form>;
}

const editorTitles = {
  score: '修正普通榜成绩', 'tournament-score': '修正赛事成绩', wins: '修正赛事胜场', remove: '移除榜单记录', disqualify: '取消参赛资格', retire: '下架普通榜',
};
const destructiveEffects = {
  remove: '该角色的成绩将从当前窗口移除。',
  disqualify: '该角色将退出赛事排名，且无法重新报名本场赛事。',
  retire: '该榜单与所有窗口的成绩将永久删除。',
};
const historicalTitles = {
  score: '修正历史展示分数', 'tournament-score': '修正已结算赛事展示成绩', wins: '修正已结算赛事展示胜场',
  remove: '隐藏历史榜单成绩', disqualify: '隐藏已结算赛事成绩',
};
const historicalRetention = '系统保留原始成绩和已结算的奖励记录。';

function editableEntry(row) {
  return row?.revision && !row.disqualified && !row.historical_hidden;
}

function RankingEditor({ draft, action, close, changed, conflict }) {
  const [error, setError] = useState('');
  const { kind, target, path, revision, windowID, row, historical } = draft;
  const destructive = Boolean(destructiveEffects[kind]);
  const editScores = kind === 'score' || kind === 'tournament-score';
  const title = historical ? historicalTitles[kind] : editorTitles[kind];
  const effect = historical ? (destructive ? '该角色的成绩将从公开榜单隐藏。' : '将更新公开榜单显示的成绩和名次。') + historicalRetention :
    destructiveEffects[kind];
  function submit(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    try {
      const body = { reason: writeReason(form.get('reason')) };
      if (revision !== undefined) body.revision = revision;
      if (windowID !== undefined) body.window_id = windowID;
      if (historical) body.historical = true;
      if (editScores) {
        body.score = exactScore(form.get('score'));
        body.secondary_score = exactScore(form.get('secondary_score'));
      }
      if (kind === 'wins') {
        body.wins = exactWins(form.get('wins'));
        if (BigInt(body.wins) > BigInt(row.attempts_used)) throw new Error('胜场不能超过已用次数。');
      }
      setError('');
      action({
        title, target: effect ? `${target}。${effect}` : target,
        path, body, method: destructive ? 'DELETE' : 'PUT', destructive,
        requestKey: crypto.randomUUID(),
        onSuccess: () => { changed(kind); return `${title}成功。`; },
        onError: (failure) => {
          if (failure.status !== 404 && failure.status !== 409) return false;
          conflict('榜单状态已经变化。已重新加载，请重新选择操作对象。');
          return true;
        },
      });
    } catch (failure) { setError(failure.message); }
  }
  return <Card title={title}><form className="ranking-form details" onSubmit={submit}>
    <p className="ranking-identifier">{target}</p>
    {editScores && <div className="ranking-fields"><label>分数<input name="score" defaultValue={row.score} required autoFocus /></label>
      <label>次分<input name="secondary_score" defaultValue={row.secondary_score} required /></label></div>}
    {kind === 'wins' && <label>胜场<input name="wins" inputMode="numeric" defaultValue={row.wins} required autoFocus /></label>}
    <label>操作原因<input name="reason" maxLength={320} required autoFocus={destructive} /></label>
    {error && <p className="notice error" role="alert">{error}</p>}
    <div className="button-row"><button className={destructive ? 'danger' : 'primary'}>提交操作</button>
      <button className="secondary" type="button" onClick={close}>取消</button></div>
  </form></Card>;
}

function Results({ api, action, writable, deletable, refreshKey, selection, tournament, retired }) {
  const [character, setCharacter] = useState('');
  const [window, setWindow] = useState(null);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState('');
  const pager = usePager();
  const windowsPager = usePager();
  const readPath = tournament ? `${tournamentsPath}/${encodeURIComponent(selection.id)}/rankings` : `${boardsPath}/${encodeURIComponent(selection.key)}`;
  const page = usePage(api, queryPath(readPath, { character_id: character, after: pager.cursor, window: window?.id }), refreshKey);
  const windowsPath = tournament ? null : queryPath(`${readPath}/windows`, { before: windowsPager.cursor });
  const windowsPage = usePage(api, windowsPath, refreshKey);
  const scoreTournament = tournament && (page.data?.tournament ?? selection).scoring === 'score';
  const sameBoard = !tournament && page.data?.board?.id === selection.id;
  const activeEditable = tournament ? page.data?.editable : sameBoard && !page.data.window.closed;
  const historical = !activeEditable && (tournament ? page.data?.historical_editable : sameBoard && page.data.window.closed);
  const showActions = (activeEditable || historical) && (writable || deletable);
  const historicalEntry = draft?.historical && page.data?.entries?.find((row) => row.character_id === draft.row.character_id);
  const showEditor = draft && (draft.historical ? historical && editableEntry(historicalEntry) && (!tournament || historicalEntry.ranked) : activeEditable) &&
    (tournament || !draft.row || page.data?.window.id === draft.windowID) &&
    (destructiveEffects[draft.kind] ? deletable : writable);
  const writePath = tournament ? readPath : `${boardsPath}/${encodeURIComponent(selection.id)}`;
  const context = tournament ? selection.name : `${selection.name}（${selection.key}）`;
  function clear() { setDraft(null); setMessage(''); }
  function selectContext(update) { update(); pager.reset(); clear(); }
  function start(kind, row) {
    clear();
    const path = row ? `${writePath}${tournament ? '' : '/entries'}/${encodeURIComponent(row.character_id)}` : writePath;
    const windowID = row && !tournament ? page.data.window.id : undefined;
    const scope = historical && windowID !== undefined ? `${context} · 历史窗口 ${windowID}` : context;
    setDraft({ kind, row, target: row ? `${scope} · ${row.name || row.character_id}（${row.character_id}）` : scope,
      path, revision: row?.revision, windowID, historical: Boolean(row && historical) });
  }
  function updated(kind) {
    clear();
    pager.reset();
    if (kind === 'retire') retired();
  }
  const headers = tournament ? ['名次', '角色', ...(scoreTournament ? ['分数', '次分'] : ['胜场']), '已用次数', '额外次数', '参赛状态'] : ['名次', '角色', '分数', '次分', '提交次数'];
  const isWins = tournament && !scoreTournament;
  const editKind = isWins ? 'wins' : scoreTournament ? 'tournament-score' : 'score';
  const editLabel = historical ? (isWins ? '修正展示胜场' : '修正展示分数') : (isWins ? '修正胜场' : '修正分数');
  const deleteLabel = historical ? '隐藏公开成绩' : (tournament ? '取消参赛资格' : '移除记录');
  return <>
    <Card title={context} action={page.data && <Badge tone={activeEditable ? 'green' : 'neutral'}>
      {activeEditable ? '当前榜单' : historical ? '历史展示' : '只读'}
    </Badge>}>
      <div className="details ranking-controls">
        {!tournament && <ScoreWindows page={windowsPage} pager={windowsPager} selected={window}
          choose={(selected) => selectContext(() => setWindow(selected))} />}
        <CharacterFilter selected={character} filter={(value) => selectContext(() => setCharacter(value))} />
        <div className="button-row">
          <button className="secondary" onClick={() => { pager.reset(); windowsPager.reset(); page.refresh(); if (!tournament) windowsPage.refresh(); clear(); }}>刷新成绩</button>
          {!tournament && activeEditable && deletable && <button className="danger" onClick={() => start('retire')}>下架普通榜</button>}
        </div>
        {message && <p className="notice error" role="alert">{message}</p>}
      </div>
      <PageStatus page={page} />{page.data && <>
        <Table headers={showActions ? [...headers, '操作'] : headers} rows={(page.data.entries ?? []).map((row) => <tr key={row.character_id}>
          <td>{row.rank || '—'}</td><td><b>{row.name}</b><small className="mono">{row.character_id}</small></td>
          {tournament ? <>{scoreTournament ? <><td>{row.score ?? '—'}</td><td>{row.secondary_score ?? '—'}</td></> : <td>{row.wins}</td>}<td>{row.attempts_used}</td><td>{row.extra_attempts}</td>
            <td>{row.disqualified ? <Badge tone="red">资格已取消</Badge> :
              row.historical_hidden ? <Badge>历史成绩已隐藏</Badge> : row.ranked ? '有效' : '暂无成绩'}</td></> :
            <><td>{row.score}</td><td>{row.secondary_score}</td><td>{row.submissions}</td></>}
          {showActions && <td>{editableEntry(row) && <div className="button-row">
            {writable && (!tournament || row.ranked) && <button className="secondary" onClick={() => start(editKind, row)}>{editLabel}</button>}
            {deletable && (!historical || !tournament || row.ranked) && <button className="danger" onClick={() => start(tournament ? 'disqualify' : 'remove', row)}>{deleteLabel}</button>}
          </div>}</td>}
        </tr>)} empty={character ? '未找到该角色的成绩' : '暂无成绩'} />
        {(pager.previous || page.data.next_cursor) && <div className="ranking-pagination details"><Pagination pager={pager} next={page.data.next_cursor} onMove={clear} /></div>}
      </>}
    </Card>
    {showEditor && <RankingEditor key={`${draft.kind}:${draft.row?.character_id ?? ''}`} draft={draft} action={action}
      close={clear} changed={updated} conflict={(notice) => { setDraft(null); setMessage(notice); pager.reset(); page.refresh(); if (!tournament) windowsPage.refresh(); }} />}
  </>;
}

function RankingCatalog({ tournament, api, action, writable, deletable, refreshKey }) {
  const [selected, setSelected] = useState(null);
  const [creating, setCreating] = useState(false);
  const pager = usePager();
  const page = usePage(api, queryPath(tournament ? tournamentCatalogPath : boardsPath, { after: pager.cursor }), refreshKey);
  const showCreate = creating && writable;
  const directory = { page, pager, selected, choose: (item) => { setCreating(false); setSelected(item); } };
  return <>
    <Card title={tournament ? '赛事榜目录' : '普通榜目录'} action={!tournament && writable && !showCreate &&
      <button className="primary" onClick={() => setCreating(true)}>创建普通榜</button>}>
      {tournament ? <TournamentDirectory {...directory} /> : <ScoreboardDirectory {...directory} />}
    </Card>
    {showCreate && <CreateBoard action={action} close={() => setCreating(false)} created={(board) => {
      setCreating(false); setSelected(board); pager.reset();
    }} />}
    {!showCreate && selected && <Results key={selected.id} api={api} action={action} writable={writable} deletable={deletable}
      refreshKey={refreshKey} selection={selected} tournament={tournament} retired={() => { setSelected(null); pager.reset(); }} />}
  </>;
}

function ModeWinResults({ mode, api, refreshKey }) {
  const [season, setSeason] = useState(null);
  const [character, setCharacter] = useState('');
  const pager = usePager();
  const seasonsPager = usePager();
  const path = `/v1/admin/rankings/modes/${encodeURIComponent(mode.key)}`;
  const seasons = usePage(api, queryPath(`${path}/seasons`, { after: seasonsPager.cursor }), refreshKey);
  const wins = usePage(api, queryPath(`${path}/wins`, {
    season: season?.id, character_id: character, after: pager.cursor,
  }), refreshKey);
  const listed = seasons.data?.seasons ?? [];
  const options = season && !listed.some((item) => item.id === season.id) ? [season, ...listed] : listed;

  return <>
    <div className="details ranking-controls">
      <div className="ranking-window-picker">
        <label>统计范围<select value={season?.id ?? ''} onChange={(event) => {
          setSeason(options.find((item) => item.id === event.target.value) ?? null);
          pager.reset();
        }}>
          <option value="">累计胜场</option>
          {options.map((item) => <option key={item.id} value={item.id}>
            {item.name}（{formatTime(item.starts_at)} 至 {formatTime(item.ends_at)}）
          </option>)}
        </select></label>
        <Pagination pager={seasonsPager} next={seasons.data?.next_cursor} label="较早赛季" previousLabel="较新赛季" />
      </div>
      <PageStatus page={seasons} />
      <CharacterFilter selected={character} filter={(value) => { setCharacter(value); pager.reset(); wins.refresh(); }} />
      <div className="button-row">
        <button className="secondary" onClick={() => { pager.reset(); wins.refresh(); }}>刷新胜场</button>
      </div>
    </div>
    <PageStatus page={wins} />
    {wins.data && <>
      <Table headers={['名次', '角色', '胜场']} empty={character ? '该角色在此榜单暂无成绩。' : '暂无胜场记录。'}
        rows={wins.data.entries.map((row) => <tr key={row.character_id}>
          <td>{row.rank ?? '—'}</td>
          <td><b>{row.name}</b><small className="mono identifier">{row.character_id}</small></td>
          <td>{row.wins}</td>
        </tr>)} />
      {!character && (pager.previous || wins.data.next_cursor) &&
        <div className="ranking-pagination details"><Pagination pager={pager} next={wins.data.next_cursor} /></div>}
    </>}
  </>;
}

function ModeWins({ modes, api, refreshKey }) {
  const [modeKey, setModeKey] = useState('');
  const ranked = modes?.filter((mode) => mode.ranked);
  const selected = ranked?.find((mode) => mode.key === modeKey) ?? ranked?.[0];

  return <Card title="模式胜场" action={selected && <label>排位模式<select value={selected.key}
    onChange={(event) => setModeKey(event.target.value)}>
    {ranked.map((mode) => <option key={mode.key} value={mode.key}>{mode.name || mode.key}</option>)}
  </select></label>}>
    {selected ? <ModeWinResults key={selected.key} mode={selected} api={api} refreshKey={refreshKey} /> :
      <p className="details" role="status">{ranked ? '暂无排位模式。' : '正在加载排位模式…'}</p>}
  </Card>;
}

export function OperatorRankings(props) {
  const [tab, setTab] = useState('boards');
  return <><div className="button-row" role="group" aria-label="榜单类型">
    <button className={tab === 'boards' ? 'primary' : 'secondary'} aria-pressed={tab === 'boards'} onClick={() => setTab('boards')}>普通榜</button>
    <button className={tab === 'tournaments' ? 'primary' : 'secondary'} aria-pressed={tab === 'tournaments'} onClick={() => setTab('tournaments')}>赛事榜</button>
    <button className={tab === 'wins' ? 'primary' : 'secondary'} aria-pressed={tab === 'wins'} onClick={() => setTab('wins')}>模式胜场</button>
  </div>{tab === 'wins' ? <ModeWins modes={props.modes} api={props.api} refreshKey={props.refreshKey} /> :
    <RankingCatalog key={tab} tournament={tab === 'tournaments'} {...props} />}</>;
}
