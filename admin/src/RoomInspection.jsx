import React, { useState } from 'react';
import { Table } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

export function RoomInspection({ roomId, canReadState, api }) {
  const { t, errorText, number } = useLocale();
  const [snapshot, setSnapshot] = useState(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function inspect(section) {
    setBusy(true);
    setError('');
    const query = new URLSearchParams();
    if (section !== 'summary') {
      query.set('epoch', snapshot.epoch);
      if (section === 'state' || snapshot.state) query.set('state', '1');
      if (section === 'actions' || snapshot.action_catalog) query.set('actions', '1');
    }
    try {
      const search = query.size ? `?${query}` : '';
      setSnapshot(await api(`/v1/admin/rooms/${encodeURIComponent(roomId)}/inspect${search}`));
    } catch (failure) {
      setError(failure);
      setSnapshot(null);
    } finally {
      setBusy(false);
    }
  }

  const catalog = canReadState ? snapshot?.action_catalog : undefined;
  return <section className="details"><div className="button-row">
    <button className="secondary" disabled={busy} onClick={() => inspect('summary')}>{t(snapshot ? 'room.inspectRefresh' : 'room.inspect')}</button>
    {snapshot?.state_available && canReadState && <button className="secondary" disabled={busy} onClick={() => inspect('state')}>{t('room.readState')}</button>}
    {snapshot && canReadState && <button className="secondary" disabled={busy} onClick={() => inspect('actions')}>{t('room.readActions')}</button>}
  </div>
    {error && <p className="notice error" role="alert">{errorText(error)}</p>}
    {snapshot && <><dl className="key-values">
      <div><dt>{t('room.epoch')}</dt><dd className="mono">{snapshot.epoch}</dd></div><div><dt>{t('room.sampleTick')}</dt><dd>{number(snapshot.tick)}</dd></div>
      <div><dt>{t('room.entities')}</dt><dd>{number(snapshot.actor_count)}</dd></div><div><dt>{t('room.stateRecords')}</dt><dd>{number(snapshot.record_count)}</dd></div>
      <div><dt>{t('room.regionRecords')}</dt><dd>{number(snapshot.regional_record_count)}</dd></div>
    </dl>{canReadState && snapshot.state && <pre className="room-inspection-state">{JSON.stringify(snapshot.state, null, 2)}</pre>}
      {canReadState && snapshot.truncated?.length > 0 && <p>{t('room.truncated', { fields: snapshot.truncated.join(', ') })}</p>}
    </>}
    {catalog && (catalog.restricted ? <Table headers={['actionId', 'actionName', 'plugin', 'payloadBytes'].map((key) => t('room.' + key))}
      empty={t('room.noActions')}
      rows={catalog.actions.map((action) => <tr key={action.kind}>
        <td className="mono">{action.kind}</td><td>{action.name || '—'}</td><td>{action.plugin || '—'}</td>
        <td>{action.payload_bytes?.join(', ') ?? t('room.validateByMode')}</td>
      </tr>)} /> : <p>{t('room.actionsByMode')}</p>)}
  </section>;
}
