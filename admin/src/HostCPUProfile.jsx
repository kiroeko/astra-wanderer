import React, { useEffect, useRef, useState } from 'react';
import { Badge, Card } from './OperatorUI.jsx';

const profileTime = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium' });
const captureStates = {
  starting: ['amber', '正在启动'], capturing: ['amber', '采样中'], stopping: ['amber', '正在生成文件'],
  ready: ['green', '可下载'], failed: ['red', '采样失败'],
};
const activeCapture = (capture) => ['starting', 'capturing', 'stopping'].includes(capture?.state);
const inCooldown = (report) => Date.parse(report?.next_start_at) > Date.now();
const timestamp = (value) => profileTime.format(new Date(value));

function useProfileStatus(api, path) {
  const [result, setResult] = useState(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    const controller = new AbortController();
    let timer;
    async function read() {
      try {
        const report = await api(path, { signal: controller.signal });
        if (controller.signal.aborted) return;
        setResult({ attempt, report });
        if (report.enabled && (activeCapture(report.capture) || inCooldown(report))) {
          timer = setTimeout(read, 1500);
        }
      } catch (error) {
        if (!controller.signal.aborted) setResult({ attempt, error: error.message });
      }
    }
    read();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [api, path, attempt]);

  return { ...(result?.attempt === attempt ? result : {}), refresh: () => setAttempt((value) => value + 1) };
}

function ProfileSession({ node, api, action }) {
  const path = `/v1/admin/nodes/${encodeURIComponent(node)}/cpu-profile`;
  const { report, error, refresh } = useProfileStatus(api, path);
  const [operationError, setOperationError] = useState('');
  const [downloading, setDownloading] = useState(false);
  const [expiredId, setExpiredId] = useState('');
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  const capture = report?.capture;
  const readyId = capture?.state === 'ready' ? capture.id : '';
  const expiresAt = Date.parse(capture?.expires_at);
  useEffect(() => {
    if (!readyId || !Number.isFinite(expiresAt)) return;
    const delay = expiresAt - Date.now();
    if (delay <= 0) return;
    const timer = setTimeout(() => setExpiredId(readyId), delay);
    return () => clearTimeout(timer);
  }, [readyId, expiresAt]);
  const expired = readyId && (expiredId === readyId || expiresAt <= Date.now());
  const [tone, label] = expired ? ['neutral', '文件已过期'] : captureStates[capture?.state] ?? ['neutral', '尚无采样'];
  const cooling = inCooldown(report);
  const canStart = report?.enabled && !activeCapture(capture) && !cooling;
  const canStop = report?.enabled && ['starting', 'capturing'].includes(capture?.state);
  const identity = report ? `${node} · PID ${report.pid}` : node;

  function requestCapture(event) {
    event.preventDefault();
    if ((!canStart && !canStop) || downloading) return;
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason') ?? '').trim();
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setOperationError('请输入 1 至 160 个字符的操作原因。');
      return;
    }
    const duration = Number(fields.get('duration'));
    if (canStart && (!Number.isInteger(duration) || duration < 1 || duration > 15)) {
      setOperationError('采样时间须为 1 至 15 秒的整数。');
      return;
    }
    setOperationError('');
    action({
      title: canStop ? '停止 CPU 采样' : '开始 CPU 采样',
      target: `${identity} · ${canStop ? `采样 ${capture.id}` : `${duration} 秒`} · ${reason}`,
      path: canStop ? `${path}/${encodeURIComponent(capture.id)}/stop` : path, method: 'POST',
      body: canStop ? { reason } : { duration_seconds: duration, reason }, requestKey: crypto.randomUUID(),
      onSuccess: () => {
        refresh();
        return canStop ? '已提交停止请求。' : '已提交采样请求。';
      },
      onError: (failure) => {
        if (![404, 409, 429].includes(failure.status) && failure.code !== 'cpu_profile_unavailable') return false;
        setOperationError(failure.message);
        refresh();
        return true;
      },
    });
  }

  async function download() {
    setDownloading(true);
    setOperationError('');
    try {
      const blob = await api(`${path}/${encodeURIComponent(capture.id)}/download`, { responseType: 'blob', timeoutMs: 8000 });
      if (!mounted.current) return;
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url;
      link.download = `astra-cpu-${node}-${report.pid}-${capture.id}.pprof`;
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (failure) {
      if (mounted.current) {
        setOperationError(failure.status === 404 ? '此采样文件已过期或不存在。' : failure.message);
        if (failure.status === 404 || failure.status === 409) refresh();
      }
    } finally {
      if (mounted.current) setDownloading(false);
    }
  }

  return <div className="details">
    <div className="button-row">
      <strong className="mono identifier">{identity}</strong>
      <button className="secondary" disabled={!report && !error} onClick={() => { setOperationError(''); refresh(); }}>刷新状态</button>
    </div>
    {!report && !error && <p role="status">正在读取采样状态…</p>}
    {error && <p className="notice error" role="alert">{error}</p>}
    {operationError && <p className="notice error" role="alert">{operationError}</p>}
    {report && !report.enabled && <p>此节点未启用 CPU 采样。</p>}
    {report?.enabled && <>
      <div role="status" className="button-row">
        <Badge tone={tone}>{label}</Badge>
        {capture?.id && <span className="mono identifier">{capture.id}</span>}
        {cooling && <span>下次可开始 {timestamp(report.next_start_at)}</span>}
      </div>
      {capture && <dl className="key-values">
        <div><dt>计划时长</dt><dd>{capture.duration_seconds} 秒</dd></div>
        {capture.started_at && <div><dt>开始时间</dt><dd>{timestamp(capture.started_at)}</dd></div>}
        {capture.finished_at && <div><dt>结束时间</dt><dd>{timestamp(capture.finished_at)}</dd></div>}
        {capture.expires_at && <div><dt>文件到期</dt><dd>{timestamp(capture.expires_at)}</dd></div>}
        {capture.size_bytes > 0 && <div><dt>文件大小</dt><dd>{(capture.size_bytes / 1024).toFixed(1)} KiB</dd></div>}
      </dl>}
      {capture?.state === 'failed' && capture.error && <p className="notice error" role="alert">{capture.error}</p>}
      {readyId && !expired && <button className="secondary" disabled={downloading} onClick={download}>
        {downloading ? '正在下载…' : '下载 pprof 文件'}</button>}
      {(canStart || canStop) && <form className="inline-form" key={canStop ? capture.id : 'new'} onSubmit={requestCapture}>
        {canStart && <label>采样秒数<input name="duration" type="number" min={1} max={15} step={1} defaultValue={5} required /></label>}
        <label>操作原因<input name="reason" maxLength={320} required /></label>
        <button className={canStop ? 'secondary' : 'primary'} disabled={downloading}>{canStop ? '核对停止' : '核对开始'}</button>
      </form>}
    </>}
  </div>;
}

export function HostCPUProfile({ node, api, action }) {
  const [open, setOpen] = useState(false);
  return <Card title="CPU 采样" action={<button className="secondary" aria-expanded={open} onClick={() => setOpen(!open)}>
    {open ? '收起 CPU 采样' : '查看 CPU 采样'}
  </button>}>
    {open && <ProfileSession node={node} api={api} action={action} />}
  </Card>;
}
