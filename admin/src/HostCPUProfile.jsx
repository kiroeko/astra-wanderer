import React, { useEffect, useRef, useState } from 'react';
import { Badge, Card } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const captureTones = { starting: 'amber', capturing: 'amber', stopping: 'amber', ready: 'green', failed: 'red' };
const activeCapture = (capture) => ['starting', 'capturing', 'stopping'].includes(capture?.state);
const inCooldown = (report) => Date.parse(report?.next_start_at) > Date.now();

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
        if (!controller.signal.aborted) setResult({ attempt, error });
      }
    }
    read();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [api, path, attempt]);

  return { ...(result?.attempt === attempt ? result : {}), refresh: () => setAttempt((value) => value + 1) };
}

function ProfileSession({ node, api, action }) {
  const { t, time, number, errorText } = useLocale();
  const path = `/v1/admin/nodes/${encodeURIComponent(node)}/cpu-profile`;
  const { report, error, refresh } = useProfileStatus(api, path);
  const [operationError, setOperationError] = useState(null);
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
  const state = expired ? 'expired' : capture?.state || 'idle';
  const cooling = inCooldown(report);
  const canStart = report?.enabled && !activeCapture(capture) && !cooling;
  const canStop = report?.enabled && ['starting', 'capturing'].includes(capture?.state);
  const identity = report ? `${node} · PID ${report.pid}` : node;

  function requestCapture(event) {
    event.preventDefault();
    if ((!canStart && !canStop) || downloading) return;
    const fields = new FormData(event.currentTarget);
    const reason = String(fields.get('reason') ?? '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setOperationError('account.invalidReason');
      return;
    }
    const duration = Number(fields.get('duration'));
    if (canStart && (!Number.isInteger(duration) || duration < 1 || duration > 15)) {
      setOperationError('profile.invalidDuration');
      return;
    }
    setOperationError(null);
    action({
      title: { key: canStop ? 'profile.stop' : 'profile.start' },
      target: { key: canStop ? 'profile.stopTarget' : 'profile.startTarget', values: { identity, id: capture?.id, duration, reason } },
      path: canStop ? `${path}/${encodeURIComponent(capture.id)}/stop` : path, method: 'POST',
      body: canStop ? { reason } : { duration_seconds: duration, reason }, requestKey: crypto.randomUUID(), refreshGlobal: false,
      onSuccess: () => {
        refresh();
        return { key: canStop ? 'profile.stopRequested' : 'profile.startRequested' };
      },
      onError: (failure) => {
        if (![404, 409, 429].includes(failure.status) && failure.code !== 'cpu_profile_unavailable') return false;
        setOperationError(failure);
        refresh();
        return true;
      },
    });
  }

  async function download() {
    setDownloading(true);
    setOperationError(null);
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
        setOperationError(failure.status === 404 ? 'profile.unavailableFile' : failure);
        if (failure.status === 404 || failure.status === 409) refresh();
      }
    } finally {
      if (mounted.current) setDownloading(false);
    }
  }

  return <div className="details">
    <div className="button-row">
      <strong className="mono identifier">{identity}</strong>
      <button className="secondary" disabled={!report && !error} onClick={() => { setOperationError(null); refresh(); }}>{t('app.reload')}</button>
    </div>
    {!report && !error && <p role="status">{t('common.loading')}</p>}
    {error && <p className="notice error" role="alert">{errorText(error)}</p>}
    {operationError && <p className="notice error" role="alert">{typeof operationError === 'string' ? t(operationError) : errorText(operationError)}</p>}
    {report && !report.enabled && <p>{t('error.cpu_profile_disabled')}</p>}
    {report?.enabled && <>
      <div role="status" className="button-row">
        <Badge tone={captureTones[state] ?? 'neutral'}>{t(`profile.state.${state}`)}</Badge>
        {capture?.id && <span className="mono identifier">{capture.id}</span>}
        {cooling && <span>{t('profile.nextStart', { time: time(report.next_start_at, true) })}</span>}
      </div>
      {capture && <dl className="key-values">
        <div><dt>{t('profile.duration')}</dt><dd>{t('host.seconds', { value: number(capture.duration_seconds) })}</dd></div>
        {capture.started_at && <div><dt>{t('profile.started')}</dt><dd>{time(capture.started_at, true)}</dd></div>}
        {capture.finished_at && <div><dt>{t('profile.finished')}</dt><dd>{time(capture.finished_at, true)}</dd></div>}
        {capture.expires_at && <div><dt>{t('profile.expires')}</dt><dd>{time(capture.expires_at, true)}</dd></div>}
        {capture.size_bytes > 0 && <div><dt>{t('profile.size')}</dt><dd>{number(Number((capture.size_bytes / 1024).toFixed(1)))} KiB</dd></div>}
      </dl>}
      {capture?.state === 'failed' && capture.error && <p className="notice error" role="alert">{capture.error}</p>}
      {readyId && !expired && <button className="secondary" disabled={downloading} onClick={download}>
        {t(downloading ? 'profile.downloading' : 'profile.download')}</button>}
      {(canStart || canStop) && <form className="inline-form" key={canStop ? capture.id : 'new'} onSubmit={requestCapture}>
        {canStart && <label>{t('profile.durationSeconds')}<input name="duration" type="number" min={1} max={15} step={1} defaultValue={5} required /></label>}
        <label>{t('account.reason')}<input name="reason" maxLength={320} required /></label>
        <button className={canStop ? 'secondary' : 'primary'} disabled={downloading}>{t(canStop ? 'profile.stop' : 'profile.start')}</button>
      </form>}
    </>}
  </div>;
}

export function HostCPUProfile({ node, api, action }) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  return <Card title={t('profile.title')} action={<button className="secondary" aria-expanded={open} onClick={() => setOpen(!open)}>
    {t(open ? 'common.close' : 'profile.open')}
  </button>}>
    {open && <ProfileSession node={node} api={api} action={action} />}
  </Card>;
}
