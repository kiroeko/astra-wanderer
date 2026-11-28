import React, { useState } from 'react';
import { Badge, Card, PageStatus, Table, usePage } from './OperatorUI.jsx';

const providerName = (key) => key === 'steam' ? 'Steam' : key;

export function AccountSecurity({ account, api, path, action, showBindings, canUnlink, canRevoke, refreshKey }) {
  const [opened, setOpened] = useState(false);
  const [command, setCommand] = useState(null);
  const [error, setError] = useState('');
  const bindingsPath = `${path}/platform-identities`;
  const page = usePage(api, opened && showBindings ? bindingsPath : null, refreshKey);
  const binding = command?.binding;
  const revoking = command?.kind === 'revoke';

  function select(next) {
    setCommand(next);
    setError('');
  }

  function submit(event) {
    event.preventDefault();
    const reason = String(new FormData(event.currentTarget).get('reason')).trim();
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('操作原因需要 1 至 160 个字符。');
      return;
    }
    const title = revoking ? '撤销游戏会话' : '解除渠道绑定';
    const target = `${account.display_name}（${account.id}）`;
    action({
      title, requestKey: crypto.randomUUID(), destructive: true,
      target: revoking ? `${target} 的游戏会话与联机席位将退出。该玩家可重新登录。` :
        `${target} 将解除 ${providerName(binding.provider)}（${binding.external_id}）绑定并退出该渠道的会话。`,
      method: revoking ? 'POST' : 'DELETE',
      path: revoking ? `${path}/game-sessions/revoke` : `${bindingsPath}/${encodeURIComponent(binding.provider)}`,
      body: revoking ? { reason } : { revision: binding.revision, reason },
      onSuccess: (receipt) => {
        select(null);
        return `${title}成功。已撤销 ${receipt.revoked_sessions} 个游戏会话。`;
      },
      onError: (failure) => {
        if (!binding || failure.status !== 409 || failure.code !== 'conflict') return false;
        select(null);
        page.refresh();
        setError('渠道绑定已变化。请核对最新绑定后再提交。');
        return true;
      },
    });
  }

  return <Card title="登录与渠道绑定">
    <div className="details">
      <div className="button-row">
        {showBindings && <button className="secondary" onClick={() => {
          setOpened(!opened);
          if (binding) select(null);
        }}>{opened ? '收起渠道绑定' : '查看渠道绑定'}</button>}
        {canRevoke && <button className="secondary" onClick={() => select({ kind: 'revoke' })}>撤销游戏会话</button>}
      </div>
      {(revoking ? canRevoke : binding && canUnlink && showBindings) && <form className="inline-form" onSubmit={submit}
        key={revoking ? 'revoke' : binding.revision}>
        <label>{revoking ? '撤销原因' : `${providerName(binding.provider)} 解绑原因`}
          <input name="reason" maxLength={320} required autoFocus /></label>
        <button className="danger">{revoking ? '核对会话撤销' : '核对渠道解绑'}</button>
        <button type="button" className="secondary" onClick={() => select(null)}>取消</button>
      </form>}
      {error && <p className="notice error" role="alert">{error}</p>}
    </div>
    {opened && showBindings && <>
      <PageStatus page={page} />
      {page.data && <Table headers={['渠道', '渠道账号 ID', '渠道状态', ...(canUnlink ? ['操作'] : [])]}
        empty="当前账号未绑定渠道。" rows={page.data.bindings.map((row) => <tr key={row.provider}>
          <td>{providerName(row.provider)}</td><td className="mono identifier">{row.external_id}</td>
          <td><Badge tone={row.enabled ? 'green' : 'neutral'}>{row.enabled ? '已启用' : '当前节点未启用'}</Badge></td>
          {canUnlink && <td><button className="secondary" onClick={() => select({ kind: 'unlink', binding: row })}>
            解除 {providerName(row.provider)} 绑定</button></td>}
        </tr>)} />}
    </>}
  </Card>;
}
