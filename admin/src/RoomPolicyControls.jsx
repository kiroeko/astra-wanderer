import React, { useEffect, useRef, useState } from 'react';
import { Badge, PageStatus, usePage } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const requestKey = /^[A-Za-z0-9_.-]{1,96}$/;
const labelTerm = /^([a-z0-9_.-]{1,24})=([A-Za-z0-9_.-]{1,48})$/;
const statusTones = { pending: 'amber', applied: 'green', stale: 'red', cancelled: 'slate' };

export function RoomPolicyControls({ roomPath, room, can, action, api, refreshRoom }) {
  const { t, errorText } = useLocale();
  const [command, setCommand] = useState(null);
  const [lookup, setLookup] = useState('');
  const [validation, setValidation] = useState('');
  const page = usePage(api, lookup && roomPath + '/control-operations/' + encodeURIComponent(lookup));
  const canAdmission = can('rooms.admission');
  const canListing = can('rooms.listing');
  const canResolve = can('rooms.resolve') && can('rooms.read') && (canAdmission || canListing);
  const canEditPolicy = canAdmission && canListing;
  const pending = usePage(api, canResolve ? roomPath + '/pending-control' : '');
  const unresolved = pending.data?.operation;
  const receipt = lookup ? page.data : command?.receipt;
  const commandReceipt = lookup === command?.intent.key ? page.data : command?.receipt;
  const refreshedRequest = useRef('');
  useEffect(() => {
    if (lookup && lookup === command?.intent.key && page.data?.status === 'applied' && refreshedRequest.current !== lookup) {
      refreshedRequest.current = lookup;
      refreshRoom();
    }
  }, [lookup, command, page.data, refreshRoom]);

  function outcome(value) {
    if (canResolve) pending.refresh();
    return { key: value?.status === 'cancelled' ? 'room.control.cancelledNotice' : 'room.control.appliedNotice' };
  }

  function submit(intent) {
    action({
      title: { key: intent.title }, target: intent.target, requestKey: intent.key,
      path: roomPath + '/' + intent.kind, method: 'PATCH', body: intent.body,
      onSuccess(value) {
        setLookup('');
        setCommand({ intent, receipt: value });
        return outcome(value);
      },
      onError(error) {
        setCommand({ intent, error });
        setLookup(intent.key);
        page.refresh();
        if (canResolve) pending.refresh();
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

  function update(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const admission = canAdmission ? admissionChanges(fields, room) : {};
    const listing = canListing ? listingChanges(fields, room) : {};
    if (!listing) {
      setValidation('room.control.invalidLabels');
    } else if (Object.keys(admission).length && Object.keys(listing).length) {
      begin('policy', { admission, listing }, 'room.control.updatePolicy');
    } else if (Object.keys(admission).length) {
      begin('admission', admission, 'room.control.updateAdmission');
    } else if (Object.keys(listing).length) {
      begin('listing', listing, 'room.control.updateListing');
    } else {
      setValidation('room.control.noChanges');
    }
  }

  function resolve(event) {
    event.preventDefault();
    const decision = event.nativeEvent.submitter?.value;
    const reason = String(new FormData(event.currentTarget).get('reason')).trim();
    if (!unresolved || !reason || (decision !== 'apply' && decision !== 'cancel')) return;
    action({
      title: { key: 'room.control.resolve.' + decision }, target: room.name,
      path: roomPath + '/control-operations/' + encodeURIComponent(unresolved.operation_id) + '/resolution',
      method: 'POST', body: { action: decision, reason },
      onSuccess(value) {
        page.refresh();
        refreshRoom();
        return outcome(value);
      },
    });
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
  const formTitle = canEditPolicy ? 'policy' : canAdmission ? 'admission' : 'listing';
  const formAction = canEditPolicy ? 'updatePolicy' : canAdmission ? 'updateAdmission' : 'updateListing';

  return <section className="details" aria-label={t('room.control.title')}>
    {room && canAdmission &&
      <button className="secondary" disabled={room.draining && !room.accepting}
        onClick={() => begin('admission', { accepting: !room.accepting }, room.accepting ? 'room.pauseAdmission' : 'room.resumeAdmission')}>
        {t(room.accepting ? 'room.pause' : 'room.resume')}</button>}
    {room && (canAdmission || canListing) && <details>
      <summary>{t('room.control.' + formTitle)}</summary>
      <form className="filter-grid" key={JSON.stringify([room.capacity, room.reservation_seconds, room.accepting, room.labels, room.unlisted])}
        onSubmit={update}>
        {canAdmission && <>
          <label>{t('room.control.capacity')}<input name="capacity" type="number" min="1" max={room.max_capacity} required defaultValue={room.capacity} /></label>
          <label>{t('room.control.ttl')}<input name="reservation_seconds" type="number" min="1" max="120" required defaultValue={room.reservation_seconds} /></label>
          {canEditPolicy && <label>{t('room.control.accepting')}<select name="accepting" defaultValue={String(room.accepting === true)}>
            <option value="true" disabled={room.draining}>{t('room.control.accepting.open')}</option>
            <option value="false">{t('room.control.accepting.closed')}</option>
          </select></label>}
        </>}
        {canListing && <>
          <label>{t('room.labels')}<input name="labels" maxLength={600}
            defaultValue={Object.entries(room.labels ?? {}).map(([key, value]) => key + '=' + value).join(', ')}
            placeholder="language=zh,purpose=practice" /></label>
          {!room.parent_room_id && <label>{t('room.visibility')}<select name="unlisted" defaultValue={String(room.unlisted === true)}>
            <option value="false">{t('room.visibility.public')}</option>
            <option value="true">{t('room.visibility.unlisted')}</option>
          </select></label>}
        </>}
        <div><button className="secondary">{t('room.control.' + formAction)}</button></div>
      </form>
    </details>}
    {canResolve && <details open={Boolean(unresolved)}>
      <summary>{t('room.control.pending')}</summary>
      <PageStatus page={pending} />
      {unresolved && <div>
        <p>{t('app.reference', { id: unresolved.request_key })} · {t('room.control.revision', { value: unresolved.revision })}</p>
        <p>{t('room.control.requestedBy', { account: unresolved.requested_by })}</p>
        <PolicySummary title={t('room.control.before')} policy={unresolved.previous} t={t} />
        <PolicySummary title={t('room.control.proposed')} policy={{ ...unresolved.update.admission, ...unresolved.update.listing }} t={t} />
        <form className="filter-grid" key={unresolved.operation_id} onSubmit={resolve}>
          <label>{t('room.control.resolve.reason')}<input name="reason" required maxLength={512} /></label>
          <div className="button-row">
            <button className="secondary" value="apply">{t('room.control.resolve.apply')}</button>
            <button className="secondary" value="cancel">{t('room.control.resolve.cancel')}</button>
          </div>
        </form>
      </div>}
      {!pending.loading && !pending.error && !unresolved && <p>{t('room.control.noPending')}</p>}
      <button className="secondary" disabled={pending.loading} onClick={pending.refresh}>{t('room.control.lookup')}</button>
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

function admissionChanges(fields, room) {
  const changes = {};
  const capacity = Number(fields.get('capacity'));
  const reservation = Number(fields.get('reservation_seconds'));
  if (capacity !== room.capacity) changes.capacity = capacity;
  if (reservation !== room.reservation_seconds) changes.reservation_seconds = reservation;
  if (fields.has('accepting')) {
    const accepting = fields.get('accepting') === 'true';
    if (accepting !== room.accepting) changes.accepting = accepting;
  }
  return changes;
}

function listingChanges(fields, room) {
  const value = String(fields.get('labels')).trim();
  const entries = value ? value.split(',').map((term) => labelTerm.exec(term.trim())) : [];
  if (entries.length > 8 || entries.some((entry) => !entry) ||
      new Set(entries.map((entry) => entry[1])).size !== entries.length) return null;
  const changes = {};
  const labels = Object.fromEntries(entries.map((entry) => entry.slice(1)));
  const current = room.labels ?? {};
  if (Object.keys(labels).length !== Object.keys(current).length ||
      Object.entries(labels).some(([key, value]) => current[key] !== value)) changes.labels = labels;
  if (fields.has('unlisted')) {
    const unlisted = fields.get('unlisted') === 'true';
    if (unlisted !== (room.unlisted === true)) changes.unlisted = unlisted;
  }
  return changes;
}

function PolicySummary({ title, policy, t }) {
  const entries = [
    ['room.control.capacity', policy.capacity],
    ['room.control.ttl', policy.reservation_seconds],
    ['room.control.accepting', typeof policy.accepting === 'boolean'
      ? t(policy.accepting ? 'room.control.accepting.open' : 'room.control.accepting.closed') : null],
    ['room.visibility', typeof policy.unlisted === 'boolean'
      ? t(policy.unlisted ? 'room.visibility.unlisted' : 'room.visibility.public') : null],
    ['room.labels', policy.labels != null ? Object.entries(policy.labels).map(([key, value]) => key + '=' + value).join(', ') ||
      t('room.control.emptyLabels') : null],
  ];
  return <div>
    <strong>{title}</strong>
    <dl className="details">
      {entries.filter(([, value]) => value != null).map(([label, value]) => <div key={label}><dt>{t(label)}</dt><dd>{value}</dd></div>)}
    </dl>
  </div>;
}
