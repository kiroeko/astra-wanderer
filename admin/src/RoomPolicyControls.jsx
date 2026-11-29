import React, { useEffect, useRef, useState } from 'react';
import { Badge, PageStatus, usePage } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const requestKey = /^[A-Za-z0-9_.-]{1,96}$/;
const labelTerm = /^([a-z0-9_.-]{1,24})=([A-Za-z0-9_.-]{1,48})$/;
const statusTones = { pending: 'amber', applied: 'green', stale: 'red' };

export function RoomPolicyControls({ roomPath, room, can, action, api, refreshRoom }) {
  const { t, errorText } = useLocale();
  const [command, setCommand] = useState(null);
  const [lookup, setLookup] = useState('');
  const [validation, setValidation] = useState('');
  const page = usePage(api, lookup && roomPath + '/control-operations/' + encodeURIComponent(lookup));
  const receipt = lookup ? page.data : command?.receipt;
  const commandReceipt = lookup === command?.intent.key ? page.data : command?.receipt;
  const refreshedRequest = useRef('');
  useEffect(() => {
    if (lookup && lookup === command?.intent.key && page.data?.status === 'applied' && refreshedRequest.current !== lookup) {
      refreshedRequest.current = lookup;
      refreshRoom();
    }
  }, [lookup, command, page.data, refreshRoom]);

  function submit(intent) {
    action({
      title: { key: intent.title }, target: intent.target, requestKey: intent.key,
      path: roomPath + '/' + intent.kind, method: 'PATCH', body: intent.body,
      onSuccess(value) {
        setLookup('');
        setCommand({ intent, receipt: value });
        return { key: 'room.control.appliedNotice' };
      },
      onError(error) {
        setCommand({ intent, error });
        setLookup(intent.key);
        page.refresh();
        return true;
      },
    });
  }

  function begin(kind, body, title) {
    setValidation('');
    const previous = command?.error && command.intent.kind === kind &&
      JSON.stringify(command.intent.body) === JSON.stringify(body) && (!commandReceipt || commandReceipt.status === 'pending')
      ? command.intent.key : null;
    submit({ kind, body, title, target: room.name, key: previous || crypto.randomUUID() });
  }

  function admission(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const body = {};
    const capacity = Number(fields.get('capacity'));
    const reservation = Number(fields.get('reservation_seconds'));
    if (capacity !== room.capacity) body.capacity = capacity;
    if (reservation !== room.reservation_seconds) body.reservation_seconds = reservation;
    if (Object.keys(body).length) begin('admission', body, 'room.control.updateAdmission');
    else setValidation('room.control.noChanges');
  }

  function listing(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const value = String(fields.get('labels')).trim();
    const entries = value ? value.split(',').map((term) => labelTerm.exec(term.trim())) : [];
    if (entries.length > 8 || entries.some((entry) => !entry) ||
        new Set(entries.map((entry) => entry[1])).size !== entries.length) {
      setValidation('room.control.invalidLabels');
      return;
    }
    const body = { labels: Object.fromEntries(entries.map((entry) => entry.slice(1))) };
    if (fields.has('unlisted')) body.unlisted = fields.get('unlisted') === 'true';
    begin('listing', body, 'room.control.updateListing');
  }

  function inspect(event) {
    event.preventDefault();
    const key = String(new FormData(event.currentTarget).get('operation')).trim();
    if (requestKey.test(key)) {
      setLookup(key);
      page.refresh();
    }
  }

  const previous = command?.intent;
  const canRetry = previous && command.error && (!commandReceipt || commandReceipt.status === 'pending');
  return <section className="details" aria-label={t('room.control.title')}>
    {room && can('rooms.admission') && <>
      <button className="secondary" disabled={room.draining && !room.accepting}
        onClick={() => begin('admission', { accepting: !room.accepting }, room.accepting ? 'room.pauseAdmission' : 'room.resumeAdmission')}>
        {t(room.accepting ? 'room.pause' : 'room.resume')}</button>
      <details>
        <summary>{t('room.control.admission')}</summary>
        <form className="filter-grid" key={[room.capacity, room.reservation_seconds].join('/')} onSubmit={admission}>
          <label>{t('room.control.capacity')}<input name="capacity" type="number" min="1" max="64" required defaultValue={room.capacity} /></label>
          <label>{t('room.control.ttl')}<input name="reservation_seconds" type="number" min="1" max="120" required defaultValue={room.reservation_seconds} /></label>
          <div><button className="secondary">{t('room.control.updateAdmission')}</button></div>
        </form>
      </details>
    </>}
    {room && can('rooms.listing') && <details>
      <summary>{t('room.control.listing')}</summary>
      <form className="filter-grid" key={JSON.stringify([room.labels, room.unlisted])} onSubmit={listing}>
        <label>{t('room.labels')}<input name="labels" maxLength={600}
          defaultValue={Object.entries(room.labels ?? {}).map(([key, value]) => key + '=' + value).join(', ')}
          placeholder="language=zh,purpose=practice" /></label>
        {!room.parent_room_id && <label>{t('room.visibility')}<select name="unlisted" defaultValue={String(room.unlisted === true)}>
          <option value="false">{t('room.visibility.public')}</option>
          <option value="true">{t('room.visibility.unlisted')}</option>
        </select></label>}
        <div><button className="secondary">{t('room.control.updateListing')}</button></div>
      </form>
    </details>}
    {validation && <p className="notice error" role="alert">{t(validation)}</p>}
    {command?.error && (!commandReceipt || commandReceipt.status === 'pending') && <p className="notice error" role="alert">{errorText(command.error)}</p>}
    {(previous || lookup) && <div role="status">
      <p>{t('app.reference', { id: lookup || previous.key })}
        {receipt && Object.hasOwn(statusTones, receipt.status)
          && <> · <Badge tone={statusTones[receipt.status]}>{t('room.control.status.' + receipt.status)}</Badge>
            {' · '}{t('room.control.revision', { value: receipt.revision })}</>}</p>
      <div className="button-row">
        {lookup && <button className="secondary" disabled={page.loading} onClick={page.refresh}>{t('room.control.lookup')}</button>}
        {canRetry && <button className="secondary" disabled={page.loading} onClick={() => submit(previous)}>{t('room.control.retry')}</button>}
      </div>
    </div>}
    {lookup && <PageStatus page={page} />}
    <details>
      <summary>{t('room.control.lookup')}</summary>
      <form className="filter-grid" onSubmit={inspect}>
        <label>{t('room.control.requestKey')}<input name="operation" maxLength={96} pattern={'[A-Za-z0-9_.\\u002d]+'}
          required defaultValue={lookup || previous?.key} /></label>
        <div><button className="secondary">{t('room.control.lookup')}</button></div>
      </form>
    </details>
  </section>;
}
