import React, { useState } from 'react';
import { Badge, Card, PageStatus, Table, usePage } from './OperatorUI.jsx';
import { formatMessage, modeLabel } from './i18n/catalog.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const settingsPath = '/v1/admin/runtime-settings';
export const modeAdmissionPath = settingsPath + '/modes';
const knownSettings = {
  'matchmaking.queue_limit': 'queue',
  'matchmaking.ticket_seconds': 'ticket',
};

function MatchmakingSettings({ action, api, refreshKey, writable }) {
  const { t, number } = useLocale();
  const page = usePage(api, settingsPath, refreshKey);

  return <Card title={t('runtime.matchmaking.title')}>
    <PageStatus page={page} />
    {page.data && <Table headers={['runtime.setting', 'runtime.scope', 'runtime.default', 'runtime.current'].map((key) => t(key))}
      rows={Object.values(page.data).map((item) => {
        const kind = Object.hasOwn(knownSettings, item.key) ? knownSettings[item.key] : '';
        const labelMessage = kind ? { key: 'runtime.' + kind + '.label' } : item.key;
        const label = kind ? t(labelMessage.key) : item.key;
        const valueMessage = (value) => kind ? { key: 'runtime.' + kind + '.value', values: { value: number(value) } } : number(value);
        const valueLabel = (value) => formatMessage(t, valueMessage(value));
        const range = t('runtime.range', { min: number(item.minimum), max: valueLabel(item.maximum) });

        function apply(event) {
          event.preventDefault();
          const value = Number(new FormData(event.currentTarget).get('value'));
          action({
            title: { key: 'runtime.applyTitle' },
            target: { key: 'runtime.applyTarget', values: { name: labelMessage, value: valueMessage(value) } },
            path: settingsPath + '/' + encodeURIComponent(item.key),
            method: 'PUT',
            requestKey: crypto.randomUUID(),
            body: { value },
            refreshGlobal: false,
            onSuccess: (receipt) => {
              page.refresh();
              return { key: 'runtime.saved', values: { name: labelMessage, value: valueMessage(receipt.value) } };
            },
          });
        }

        return <tr key={item.key}>
          <td><b>{label}</b>{kind && <small>{t('runtime.' + kind + '.effect')}</small>}</td>
          <td>{kind ? t('runtime.' + kind + '.scope') : '—'}</td>
          <td>{valueLabel(item.default)}<small>{range}</small></td>
          <td>{writable ? <form className="button-row runtime-value-form" key={item.revision ?? 'default'} onSubmit={apply}>
            <input type="number" aria-label={label} name="value" defaultValue={item.value}
              min={item.minimum} max={item.maximum} step="1" required />
            <button className="secondary">{t('runtime.apply')}</button>
          </form> : valueLabel(item.value)}</td>
        </tr>;
      })} />}
  </Card>;
}

function ModeAdmission({ action, api, refreshKey, writable, openRooms }) {
  const { t, time } = useLocale();
  const page = usePage(api, modeAdmissionPath, refreshKey);
  const [pending, setPending] = useState(null);
  const [reason, setReason] = useState('');
  const [reasonInvalid, setReasonInvalid] = useState(false);

  function select(next) {
    setPending(next);
    setReason('');
    setReasonInvalid(false);
  }

  function review(event) {
    event.preventDefault();
    if (!pending) return;
    const comment = reason.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!comment || [...comment].length > 160 || /[\x00\p{Surrogate}]/u.test(comment)) {
      setReasonInvalid(true);
      return;
    }
    const { mode, paused } = pending;
    action({
      title: { key: paused ? 'runtime.pause' : 'runtime.resume' },
      target: { key: paused ? 'runtime.pauseEffect' : 'runtime.resumeEffect', values: { mode } },
      path: modeAdmissionPath + '/' + encodeURIComponent(mode),
      method: 'PUT',
      requestKey: crypto.randomUUID(),
      body: { paused, reason: comment },
      refreshGlobal: false,
      destructive: paused,
      onSuccess: () => {
        select(null);
        page.refresh();
        return { key: paused ? 'runtime.pauseSaved' : 'runtime.resumeSaved', values: { mode } };
      },
    });
  }

  return <Card title={t('runtime.admission.title')} action={openRooms &&
    <button type="button" className="secondary" onClick={openRooms}>{t('runtime.manageRooms')}</button>}>
    <div className="details mode-admission-details">
      <p>{t('runtime.admission.scope')}</p>
      <p>{t('runtime.admission.effect')}</p>
      {writable && pending && <form className="mode-admission-form" key={pending.mode + '/' + pending.paused} onSubmit={review}>
        <p>{t(pending.paused ? 'runtime.pauseEffect' : 'runtime.resumeEffect', { mode: pending.mode })}</p>
        <div className="inline-form">
          <label>{t('runtime.reason')}<input name="reason" value={reason} required maxLength={320} autoFocus
            onChange={(event) => { setReason(event.target.value); setReasonInvalid(false); }} /></label>
          <button className="primary" disabled={page.loading || !page.data}>{t('runtime.review')}</button>
          <button className="secondary" type="button" onClick={() => select(null)}>{t('common.cancel')}</button>
        </div>
        {reasonInvalid && <p className="notice error" role="alert">{t('account.invalidReason')}</p>}
      </form>}
    </div>
    <PageStatus page={page} />
    {page.data && <Table headers={['runtime.mode', 'runtime.status', 'runtime.changed',
      ...(writable ? ['runtime.actions'] : [])].map((key) => t(key))} empty={t('runtime.noModes')}
      rows={page.data.map((item) => <tr key={item.mode} className={pending?.mode === item.mode ? 'selected' : undefined}>
        <td>{modeLabel(t, item.mode)}{modeLabel(t, item.mode) !== item.mode && <small className="mono">{item.mode}</small>}</td>
        <td><Badge tone={item.paused ? 'amber' : 'green'}>{t(item.paused ? 'runtime.paused' : 'runtime.open')}</Badge></td>
        <td>{time(item.changed_at)}</td>
        {writable && <td><button className="secondary" type="button"
          aria-label={t(item.paused ? 'runtime.resumeMode' : 'runtime.pauseMode', { mode: item.mode })}
          onClick={() => select({ mode: item.mode, paused: !item.paused })}>
          {t(item.paused ? 'runtime.resume' : 'runtime.pause')}</button></td>}
      </tr>)} />}
  </Card>;
}

export function RuntimeSettings(props) {
  return <>
    <ModeAdmission {...props} />
    <MatchmakingSettings {...props} />
  </>;
}
