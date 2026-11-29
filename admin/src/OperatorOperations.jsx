import React, { useCallback, useRef, useState } from 'react';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { formatMessage, hasMessage } from './i18n/catalog.js';
import { Badge, Card, PageStatus, Table, usePage } from './OperatorUI.jsx';

const base = '/v1/admin/operations';

function operationSummary(t, operation) {
  const key = 'operation.summary.' + operation.id;
  return hasMessage(key) ? t(key) : operation.summary;
}

function OperationDetails({ api, operation, action, close }) {
  const { t, errorText } = useLocale();
  const [target, setTarget] = useState('');
  const [reason, setReason] = useState('');
  const [input, setInput] = useState(() => JSON.stringify(operation.input_example, null, 2) ?? '{}');
  const [result, setResult] = useState('');
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const writeIntent = useRef(null);
  const { id, method, path, mutating } = operation;

  async function invoke(event) {
    event.preventDefault();
    if (busy) return;
    setError(null);
    setResult('');
    let parsed;
    try { parsed = JSON.parse(input); } catch { /* The input is reported below. */ }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      setError({ key: 'operation.invalidInput' });
      return;
    }
    const explanation = reason.trim();
    if (!explanation || [...explanation].length > 160) {
      setError({ key: 'operation.invalidReason' });
      return;
    }
    // Keep the user's numeric literals intact in input and output.
    const account = operation.target_account ? `,"target_account_id":${JSON.stringify(target.trim())}` : '';
    const rawBody = `{"reason":${JSON.stringify(explanation)}${account},"input":${input}}`;
    const endpoint = `${base}/${encodeURIComponent(id)}/invoke`;
    if (mutating) {
      if (writeIntent.current?.body !== rawBody) {
        writeIntent.current = { body: rawBody, key: crypto.randomUUID() };
      }
      action({
        title: { key: 'operation.confirmWrite' },
        target: { key: 'operation.writeTarget', values: { id, account: target.trim() } }, path: endpoint, method: 'POST',
        rawBody, requestKey: writeIntent.current.key, responseType: 'text', refreshGlobal: false,
        onSuccess: (response) => {
          writeIntent.current = null;
          setResult(response);
          return { key: 'operation.writeDone' };
        },
      });
      return;
    }
    setBusy(true);
    try {
      const response = await api(endpoint, { method: 'POST', responseType: 'text', rawBody });
      setResult(response);
    } catch (failure) { setError({ failure }); }
    finally { setBusy(false); }
  }

  const permission = 'permission.' + operation.operator_permission;
  return <Card title={id} action={<button className="secondary" onClick={close}>{t('operation.close')}</button>}>
    <div className="details"><p>{operationSummary(t, operation)}</p><code>{method} {path}</code>
      {mutating && <p><Badge tone="amber">{t('operation.write')}</Badge> {t('operation.writeEffect')}</p>}
      {operation.operator_permission && <p>{t('operation.permission')} <code>{operation.operator_permission}</code>
        {hasMessage(permission) && <> · {t(permission)}</>}</p>}
      <details><summary>{t('operation.schema')}</summary><pre>{JSON.stringify(operation.input_schema, null, 2)}</pre></details>
      {operation.callable ? <form className="filter-grid" onSubmit={invoke}>
        {operation.target_account && <label>{t('operation.account')}<input required value={target} maxLength={26} minLength={26}
          onChange={(event) => setTarget(event.target.value)} /></label>}
        <label>{t('operation.reason')}<input required value={reason} maxLength={320} onChange={(event) => setReason(event.target.value)} /></label>
        <label>{t('operation.input')}<textarea className="mono" rows={6} value={input} required onChange={(event) => setInput(event.target.value)} /></label>
        <div><button className="primary" disabled={busy}>{t(busy ? 'common.submitting' : mutating ? 'operation.review' : 'operation.invokeRead')}</button></div>
      </form> : <p>{t('operation.documentation')}</p>}
      {error && <p role="alert" className="notice error">{error.failure ? errorText(error.failure) : formatMessage(t, error)}</p>}
      {result && <section aria-label={t('operation.result')} role="status"><h3>{t('operation.result')}</h3><pre>{result}</pre></section>}
    </div>
  </Card>;
}

export function OperatorOperations({ api, action, refreshKey, selected, open }) {
  const { t, errorText } = useLocale();
  const [downloadError, setDownloadError] = useState(null);
  const [downloading, setDownloading] = useState(false);
  const load = useCallback(async (path) => {
    const raw = await api(path, { responseType: 'text' });
    if (typeof JSON.rawJSON === 'function') {
      return JSON.parse(raw, (_key, value, context) => typeof value === 'number' ? JSON.rawJSON(context.source) : value);
    }
    const catalog = JSON.parse(raw);
    for (const operation of catalog.operations) {
      if (operation.mutating) delete operation.input_example;
    }
    return catalog;
  }, [api]);
  const catalog = usePage(load, base, refreshKey);
  const operations = catalog.data?.operations;
  const active = operations?.find((item) => item.id === selected);
  async function downloadSpec() {
    setDownloading(true);
    setDownloadError(null);
    try {
      const data = await api(`${base}/openapi.json`, { responseType: 'blob' });
      const url = URL.createObjectURL(data);
      const link = document.createElement('a');
      link.href = url;
      link.download = 'astra-operations-v1.json';
      link.click();
      setTimeout(() => URL.revokeObjectURL(url), 0);
    } catch (error) { setDownloadError(error); }
    finally { setDownloading(false); }
  }

  return <div className={active ? 'split' : undefined}>
    <Card title={t('operation.catalog')} action={operations && <button className="secondary" disabled={downloading} onClick={downloadSpec}>
      {t(downloading ? 'common.loading' : 'operation.download')}</button>}>
      <PageStatus page={catalog} />
      {downloadError && <p role="alert" className="notice error">{errorText(downloadError)}</p>}
      {operations && selected && !active && <p className="details" role="status">{t('operation.unavailable', { id: selected })}</p>}
      {operations && <Table headers={['operation.name', 'operation.description', 'common.actions'].map((key) => t(key))}
        empty={t('operation.empty')} rows={operations.map((item) =>
        <tr key={item.id} className={active?.id === item.id ? 'selected' : undefined}>
          <td><code>{item.id}</code>{item.mutating && <small>{t('operation.write')}</small>}</td>
          <td>{item.summary === item.id ? '—' : operationSummary(t, item)}</td>
          <td><a className="secondary" href={consoleHref('operations', item.id)}
            onClick={(event) => followConsoleLink(event, () => open(item.id))}
            aria-current={active?.id === item.id ? 'location' : undefined}
            aria-label={t(item.callable ? 'operation.openInvoke' : 'operation.openDetails', { id: item.id })}>
            {t(item.callable ? 'operation.invoke' : 'operation.view')}</a></td>
        </tr>)} />}
    </Card>
    {active && <OperationDetails key={active.id} operation={active} close={() => open('')} api={api} action={action} />}
  </div>;
}
