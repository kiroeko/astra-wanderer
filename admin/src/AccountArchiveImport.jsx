import React, { useRef, useState } from 'react';
import { Card } from './OperatorUI.jsx';

const maxArchiveBytes = 40 * 1024 * 1024;
const archiveRequestTimeout = 50_000;
const archiveLabels = {
  platform_identities: '渠道绑定', worlds: '世界记录', asset_ledger: '资产流水',
  room_rewards: '房间奖励', platform_purchases: '渠道订单', trades: '交易记录',
  leaderboard_scores: '胜场成绩', scoreboard_entries: '分数榜成绩', tournament_entries: '赛事成绩',
  friends: '好友', friend_requests: '好友申请', blocked_accounts: '屏蔽关系',
  guild_memberships: '公会成员关系', guild_invites: '公会邀请', guild_applications: '公会申请', guild_bans: '公会禁入',
  party_memberships: '队伍成员关系', party_invites: '队伍邀请', party_join_requests: '入队申请', party_data: '队伍数据',
  messages: '聊天记录', notifications: '通知', presence_statuses: '在线状态', presence_follows: '在线关注',
  game_data: '玩法记录', farm_world: '自有农场', exploration_drops: '探索掉落', farm_actions: '农场操作记录',
  'game_data.farm_world': '自有农场',
  'game_data.farm_world.visitor_plots': '访客作物',
  'game_data.exploration_drops': '探索掉落',
  'game_data.farm_actions': '农场操作记录',
};

function archiveBody(archive, metadata = {}) {
  const fields = JSON.stringify(metadata);
  return `{"archive":${archive}${fields.length > 2 ? `,${fields.slice(1, -1)}` : ''}}`;
}

function archiveError(error, account) {
  if (error.status === 413) return '归档超出单次导入的大小上限。';
  if (error.status === 422) return '归档与此服务器的角色、存档或资产规则不匹配。';
  if (error.status === 400) return '请检查归档格式及填写的内容。';
  if (error.code === 'account_import_active') return '目标账号仍在房间中或排队匹配。请先退出房间或结束排队，再重试导入。';
  if (error.status === 409) return account
    ? '目标账号的状态与导入冲突。请核对角色、存档和房间状态。'
    : '新账号与现有记录冲突。请核对登录邮箱及归档。';
  return error.message;
}

export function AccountArchiveImport({ accountsPath, account, api, action, onClose, onImported }) {
  const [file, setFile] = useState(null);
  const [previewing, setPreviewing] = useState(false);
  const [prepared, setPrepared] = useState(null);
  const [error, setError] = useState('');
  const lastIntent = useRef(null);

  async function previewFile(event) {
    event.preventDefault();
    if (!file || previewing) return;
    if (file.size > maxArchiveBytes) {
      setError('归档超出单次导入的大小上限。');
      return;
    }
    setPreviewing(true);
    setPrepared(null);
    setError('');
    try {
      let archive;
      try {
        archive = new TextDecoder('utf-8', { fatal: true }).decode(await file.arrayBuffer());
        const parsed = JSON.parse(archive);
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error();
      } catch {
        setError('请选择有效的 UTF-8 JSON 账号归档。');
        return;
      }
      // The parse only checks the JSON boundary. Retain the original numeric literals in both requests.
      const preview = await api(`${accountsPath}/import/preview`, {
        method: 'POST', rawBody: archiveBody(archive), timeoutMs: archiveRequestTimeout,
      });
      setPrepared({ archive, preview });
    } catch (failure) {
      setError(archiveError(failure, account));
    } finally {
      setPreviewing(false);
    }
  }

  function submit(event) {
    event.preventDefault();
    if (!prepared || previewing) return;
    setError('');
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason') ?? '').trim();
    if (!reason || [...reason].length > 160) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    let destination;
    if (account) {
      const confirmed = String(fields.get('confirm_account_id') ?? '').trim();
      if (confirmed !== account.id) {
        setError('输入的账号 ID 与当前目标不一致。');
        return;
      }
      destination = { confirm_account_id: confirmed };
    } else {
      const email = String(fields.get('email') ?? '').trim();
      const password = String(fields.get('password') ?? '');
      const passwordBytes = new TextEncoder().encode(password).length;
      if (!email || passwordBytes < 12 || passwordBytes > 256) {
        setError('请填写登录邮箱和 12 至 256 字节的初始密码。');
        return;
      }
      destination = { email, password };
    }
    const metadata = { reason, ...destination };
    const intent = JSON.stringify(metadata);
    if (lastIntent.current?.intent !== intent) {
      lastIntent.current = { intent, key: crypto.randomUUID() };
    }

    const { archive, preview } = prepared;
    action({
      title: account ? '恢复目标账号数据' : '从归档建立新账号',
      target: account
        ? `将替换 ${account.display_name}（${account.id}）的存档对象与全部存档槽，并恢复归档中的角色和资产。`
        : `将使用 ${destination.email} 建立 ${preview.display_name}，并恢复 ${preview.characters} 个角色、${preview.storage_objects} 项存档对象和 ${preview.save_slots} 个存档槽。`,
      method: 'POST',
      path: account ? `${accountsPath}/${encodeURIComponent(account.id)}/import` : `${accountsPath}/import`,
      requestKey: lastIntent.current.key,
      rawBody: archiveBody(archive, metadata),
      timeoutMs: archiveRequestTimeout,
      destructive: Boolean(account),
      onSuccess: (receipt) => {
        onImported(receipt.account_id, preview.display_name);
        const characters = Object.keys(receipt.characters ?? {}).length;
        return `已为账号 ${receipt.account_id} 恢复 ${characters} 个角色、${receipt.storage_objects} 项存档对象和 ${receipt.save_slots} 个存档槽。`;
      },
      onError: (failure) => {
        if (![400, 409, 413, 422].includes(failure.status)) return false;
        setError(archiveError(failure, account));
        return true;
      },
    });
  }

  return <Card title={account ? '恢复账号归档' : '从归档建立新账号'}
    action={<button className="secondary" onClick={onClose}>关闭</button>}>
    <div className="details account-editor">
      {account && <p>目标账号 {account.display_name} <span className="mono identifier">{account.id}</span></p>}
      <form className="inline-form" onSubmit={previewFile}>
        <label>账号归档<input type="file" accept=".json,application/json" disabled={previewing} required autoFocus
          onChange={(event) => {
            setFile(event.currentTarget.files?.[0] ?? null);
            setPrepared(null);
            setError('');
            lastIntent.current = null;
          }} /></label>
        <button className="secondary" disabled={!file || previewing}>
          {previewing ? '正在校验…' : '预览归档'}
        </button>
      </form>
      {prepared && <>
        <dl className="key-values">
          <div><dt>归档来源</dt><dd>{prepared.preview.display_name} <span className="mono identifier">{prepared.preview.source_account_id}</span></dd></div>
          <div><dt>角色</dt><dd>{prepared.preview.characters}</dd></div>
          <div><dt>存档对象</dt><dd>{prepared.preview.storage_objects}</dd></div>
          <div><dt>存档槽</dt><dd>{prepared.preview.save_slots}</dd></div>
          <div><dt>钱包余额</dt><dd>{prepared.preview.wallets}</dd></div>
          <div><dt>物品条目</dt><dd>{prepared.preview.items}</dd></div>
        </dl>
        {account && <p>恢复会替换目标账号的全部存档槽，归档中缺少的槽位将被清空。</p>}
        {prepared.preview.game_sections?.length > 0 && <p>
          将恢复的玩法数据 {prepared.preview.game_sections.map((name) => archiveLabels[name] ?? name).join('、')}
        </p>}
        {prepared.preview.skipped?.length > 0 && <p>
          仅供查阅的归档内容 {prepared.preview.skipped.map((name) => archiveLabels[name] ?? name).join('、')}
        </p>}
        <form className="inline-form" onSubmit={submit}>
          {account ? <label>输入目标账号 ID<input name="confirm_account_id" maxLength={64} autoComplete="off" spellCheck={false} required /></label> : <>
            <label>新账号登录邮箱<input name="email" type="email" maxLength={254} autoComplete="off" required /></label>
            <label>初始密码<input name="password" type="password" maxLength={256} autoComplete="new-password" required /></label>
          </>}
          <label>操作原因<input name="reason" maxLength={320} required /></label>
          <button className={account ? 'danger' : 'primary'}>{account ? '核对恢复' : '核对建号'}</button>
        </form>
      </>}
      {error && <p className="notice error" role="alert">{error}</p>}
    </div>
  </Card>;
}
