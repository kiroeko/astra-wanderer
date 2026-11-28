import React, { useState } from 'react';
import { Card, PageStatus, Table, usePage } from './OperatorUI.jsx';

const base = '/v1/admin/operations';

function OperationDetails({ api, operation, close }) {
  const [target, setTarget] = useState('');
  const [reason, setReason] = useState('');
  const [input, setInput] = useState(() => JSON.stringify(operation.input_example, null, 2));
  const [result, setResult] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const { id, method, path } = operation;

  async function invoke(event) {
    event.preventDefault();
    setError('');
    setResult('');
    let parsed;
    try { parsed = JSON.parse(input); } catch { /* The input is reported below. */ }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      setError('调用输入必须是一个有效的 JSON 对象。');
      return;
    }
    const account = operation.target_account ? `,"target_account_id":${JSON.stringify(target.trim())}` : '';
    setBusy(true);
    try {
      // Keep the user's numeric literals intact in input and output.
      const response = await api(`${base}/${encodeURIComponent(id)}/invoke`, {
        method: 'POST', responseType: 'text', rawBody: `{"reason":${JSON.stringify(reason.trim())}${account},"input":${input}}`,
      });
      setResult(response);
    } catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  }

  return <Card title={id} action={<button className="secondary" onClick={close}>关闭详情</button>}>
    <div className="details"><p>{operation.summary}</p><code>{method} {path}</code>
      {operation.operator_permission && <p>领域权限 <code>{operation.operator_permission}</code></p>}
      <details><summary>输入结构</summary><pre>{JSON.stringify(operation.input_schema, null, 2)}</pre></details>
      {operation.callable ? <form className="filter-grid" onSubmit={invoke}>
        {operation.target_account && <label>目标账号 ID<input required value={target} maxLength={26} minLength={26}
          onChange={(event) => setTarget(event.target.value)} /></label>}
        <label>调用原因<input required value={reason} maxLength={160} onChange={(event) => setReason(event.target.value)} /></label>
        <label>调用输入<textarea className="mono" rows={6} value={input} required onChange={(event) => setInput(event.target.value)} /></label>
        <div><button className="primary" disabled={busy}>{busy ? '调用中…' : '执行只读调用'}</button></div>
      </form> : <p>此操作仅显示接口说明。</p>}
      {error && <p role="alert" className="notice error">{error}</p>}
      {result && <section aria-label="调用结果" role="status"><h3>调用结果</h3><pre>{result}</pre></section>}
    </div>
  </Card>;
}

export function OperatorOperations({ api, refreshKey }) {
  const [selected, setSelected] = useState('');
  const catalog = usePage(api, base, refreshKey);
  const operations = catalog.data?.operations;
  const active = operations?.find((item) => item.id === selected);
  async function downloadSpec() {
    const data = await api(`${base}/openapi.json`, { responseType: 'blob' });
    const url = URL.createObjectURL(data);
    const link = document.createElement('a');
    link.href = url;
    link.download = 'astra-operations-v1.json';
    link.click();
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }
  const [downloadError, setDownloadError] = useState('');

  return <div className={active ? 'split' : undefined}>
    <Card title="已登记的操作" action={operations && <button className="secondary" onClick={() => {
      setDownloadError('');
      downloadSpec().catch((error) => setDownloadError(error.message));
    }}>下载 OpenAPI</button>}>
      <PageStatus page={catalog} />
      {downloadError && <p role="alert" className="notice error">{downloadError}</p>}
      {operations && <Table headers={['操作', '说明', '调用']} empty="当前账号没有可查看的操作" rows={operations.map((item) =>
        <tr key={item.id} className={active?.id === item.id ? 'selected' : undefined}>
          <td><code>{item.id}</code></td><td>{item.summary}</td>
          <td><button className="secondary" onClick={() => setSelected(item.id)}
            aria-label={`${item.callable ? '调用' : '查看'} ${item.id}`}>{item.callable ? '调用' : '查看'}</button></td>
        </tr>)} />}
    </Card>
    {active && <OperationDetails key={active.id} operation={active} close={() => setSelected('')} api={api} />}
  </div>;
}
