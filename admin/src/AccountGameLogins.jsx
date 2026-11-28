import React, { useState } from 'react';
import { Card, PageStatus, Pagination, queryPath, usePage, usePager } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

function LoginRoom({ room, canReadRoom, navigate }) {
  const { t } = useLocale();
  return <li>
    <span>{t('gameLogin.room')} </span>
    {canReadRoom ? <a className="text-button mono" href={consoleHref('rooms', room.room_id)}
      onClick={(event) => followConsoleLink(event, () => navigate('rooms', room.room_id))}>{room.room_id}</a>
      : <span className="mono">{room.room_id}</span>}
    <small>{t('gameLogin.roomLink', { character: room.character_id, host: room.node_id })}</small>
  </li>;
}

function GameLogin({ login, canDisconnect, canRevoke, canReadRoom, navigate, choose }) {
  const { t, time, number } = useLocale();
  const id = login.session_id;
  const platform = login.platform === 'steam' ? 'Steam' : login.platform || t('gameLogin.direct');
  return <li className="game-login">
    <div className="game-login-header">
      <div>
        <h3>{t('gameLogin.id')}</h3>
        <p className="mono identifier">{id}</p>
      </div>
      <div className="button-row">
        {canDisconnect && <button className="secondary" onClick={() => choose(id, 'disconnect')}
          aria-label={t('gameLogin.disconnectFor', { id })}>{t('gameLogin.disconnect')}</button>}
        {canRevoke && <button className="secondary" onClick={() => choose(id, 'revoke')}
          aria-label={t('gameLogin.revokeFor', { id })}>{t('gameLogin.revoke')}</button>}
      </div>
    </div>
    <dl className="key-values">
      <div><dt>{t('gameLogin.platform')}</dt><dd>{platform}</dd></div>
      <div><dt>{t('account.created')}</dt><dd>{time(login.created_at)}</dd></div>
      <div><dt>{t('gameLogin.accessExpires')}</dt><dd>{time(login.access_expires)}</dd></div>
      <div><dt>{t('gameLogin.refreshExpires')}</dt><dd>{time(login.refresh_expires)}</dd></div>
      <div><dt>{t('gameLogin.streams')}</dt><dd>{number(login.sse_connections)}</dd></div>
      <div><dt>{t('gameLogin.rooms')}</dt><dd>{number(login.rooms.length)}</dd></div>
    </dl>
    {login.rooms.length > 0 && <ul className="game-login-rooms">
      {login.rooms.map((room) => <LoginRoom key={[room.node_id, room.room_id, room.character_id].join('/')}
        room={room} canReadRoom={canReadRoom} navigate={navigate} />)}
    </ul>}
  </li>;
}

export function AccountGameLogins({ path, api, action, can, navigate, refreshKey }) {
  const { t } = useLocale();
  const [opened, setOpened] = useState(false);
  const [selection, setSelection] = useState(null);
  const [reasonDraft, setReason] = useState('');
  const [error, setError] = useState('');
  const pager = usePager();
  const sessionsPath = path + '/game-sessions';
  const page = usePage(api, opened ? queryPath(sessionsPath, { after: pager.cursor }) : null, refreshKey);
  const canDisconnect = can('accounts.sessions.disconnect');
  const canRevoke = can('accounts.sessions.revoke');
  const canReadRoom = can('rooms.read');

  function select(next) {
    setSelection(next);
    setReason('');
    setError('');
  }

  function submit(event) {
    event.preventDefault();
    if (!selection) return;
    const reason = reasonDraft.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }

    const { id, operation } = selection;
    const revoking = operation === 'revoke';
    if (revoking ? !canRevoke : !canDisconnect) return;
    action({
      title: { key: revoking ? 'gameLogin.revoke' : 'gameLogin.disconnect' },
      target: { key: revoking ? 'gameLogin.revokeEffect' : 'gameLogin.disconnectEffect', values: { id } },
      method: 'POST',
      path: sessionsPath + '/' + encodeURIComponent(id) + '/' + operation,
      body: { reason },
      requestKey: crypto.randomUUID(),
      destructive: revoking,
      refreshGlobal: false,
      onSuccess: (receipt) => {
        select(null);
        page.refresh();
        if (revoking) {
          return { key: receipt.revoked_sessions ? 'gameLogin.revoked' : 'gameLogin.alreadyRevoked', values: { id } };
        }
        return receipt.sse || receipt.gns
          ? { key: 'gameLogin.dispatched', values: { id, streams: receipt.sse, rooms: receipt.gns } }
          : { key: 'gameLogin.noConnections', values: { id } };
      },
    });
  }

  return <Card title={t('gameLogin.title')} action={<div className="button-row">
    {opened && <button className="secondary" onClick={page.refresh}>{t('gameLogin.refresh')}</button>}
    <button className="secondary" aria-expanded={opened} onClick={() => {
      if (opened) select(null);
      setOpened(!opened);
    }}>{t(opened ? 'gameLogin.hide' : 'gameLogin.show')}</button>
  </div>}>
    {!opened && <p className="details">{t('gameLogin.summary')}</p>}
    {opened && <>
      <PageStatus page={page} />
      {page.data && <div className="details game-logins-body">
        {!page.data.connections_complete && <div className="notice warning" role="status">
          <p>{t('gameLogin.partial')}</p>
          {page.data.unavailable_nodes?.length > 0 &&
            <p>{t('gameLogin.unavailable', { nodes: page.data.unavailable_nodes.join(', ') })}</p>}
        </div>}
        {selection && (selection.operation === 'revoke' ? canRevoke : canDisconnect) &&
          <form className="game-login-editor" onSubmit={submit} key={selection.operation + '/' + selection.id}>
            <p>{t(selection.operation === 'revoke' ? 'gameLogin.revokeEffect' : 'gameLogin.disconnectEffect', { id: selection.id })}</p>
            <div className="inline-form">
              <label>{t('gameLogin.reason')}<input name="reason" value={reasonDraft} onChange={(event) => setReason(event.target.value)} required maxLength={320} autoFocus /></label>
              <button className="primary">{t('gameLogin.review')}</button>
              <button className="secondary" type="button" onClick={() => select(null)}>{t('common.cancel')}</button>
            </div>
            {error && <p className="notice error" role="alert">{t(error)}</p>}
          </form>}
        {page.data.sessions.length ? <ul className="game-login-list">
          {page.data.sessions.map((login) => <GameLogin key={login.session_id} login={login} canDisconnect={canDisconnect}
            canRevoke={canRevoke} canReadRoom={canReadRoom} navigate={navigate}
            choose={(id, operation) => select({ id, operation })} />)}
        </ul> : <p>{t('gameLogin.empty')}</p>}
        <Pagination pager={pager} next={page.data.next} onMove={() => select(null)} />
      </div>}
    </>}
  </Card>;
}
