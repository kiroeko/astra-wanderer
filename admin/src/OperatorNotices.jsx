import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Badge, Card, Table } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { OperatorOnlineNotice } from './OperatorOnlineNotice.jsx';

const announcementsPath = '/v1/admin/announcements';
const notificationsPath = '/v1/admin/notifications';
const accountPattern = '[A-Za-z0-9_.\\u002d]+';
const statusTone = { queued: 'neutral', sending: 'amber', complete: 'green' };
const notificationKinds = new Set([
  'announcement', 'direct_message', 'friend_request', 'friend_accepted',
  'guild_invite', 'guild_application', 'guild_application_approved', 'guild_application_rejected', 'guild_joined', 'guild_banned',
  'party_invite', 'party_join_request', 'party_join_accepted', 'party_join_rejected',
  'asset_grant', 'battle_reward', 'tournament_reward', 'trade_offer',
]);
const itemPath = (base, id) => base + '/' + encodeURIComponent(id);
const targetLabel = (t, record) => record.audience === 'all' ? t('notice.allAccounts') : record.account_id;
const kindLabel = (t, kind) => notificationKinds.has(kind) ? t('inbox.kind.' + kind) : t('inbox.otherKind', { kind });
const emptyPage = { items: [], next: '', busy: true, error: null };

function operatorText(value) {
  return String(value ?? '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
}

function validOperatorText(value, maximum) {
  return value && [...value].length <= maximum && !/[\x00\p{Surrogate}]/u.test(value);
}

function useNoticeList(api, base, collection, refreshKey, account = '') {
  const [result, setResult] = useState(null);
  const request = useRef(0);
  const load = useCallback(async (before = '') => {
    const version = ++request.current;
    setResult((previous) => ({
      api, account, refreshKey,
      page: { items: before ? previous.page.items : [], next: before, busy: true, error: null },
    }));
    const params = new URLSearchParams();
    if (before) params.set('before', before);
    if (account) params.set('account_id', account);
    try {
      const response = await api(params.size ? base + '?' + params : base);
      if (version !== request.current) return;
      setResult((previous) => ({
        api, account, refreshKey,
        page: {
          items: before ? [...previous.page.items, ...response[collection]] : response[collection],
          next: response.next || '', busy: false, error: null,
        },
      }));
    } catch (error) {
      if (version === request.current) setResult((previous) => ({
        ...previous, page: { ...previous.page, busy: false, error },
      }));
    }
  }, [api, base, collection, account, refreshKey]);

  useEffect(() => {
    load();
    return () => { request.current++; };
  }, [load]);
  const current = result?.api === api && result.account === account && result.refreshKey === refreshKey;
  const page = current ? result.page : emptyPage;
  return { page, more: () => load(page.next) };
}

function useNoticeDetail(api, base, id, refreshKey, follow = false) {
  const [result, setResult] = useState(null);
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (!id) return;
    let active = true;
    let timer;
    async function read() {
      try {
        const item = await api(itemPath(base, id));
        if (!active) return;
        setResult({ api, id, refreshKey, attempt, item });
        if (follow && (item.status === 'queued' || item.status === 'sending')) timer = setTimeout(read, 1500);
      } catch (error) {
        if (active) setResult({ api, id, refreshKey, attempt, error });
      }
    }
    read();
    return () => {
      active = false;
      clearTimeout(timer);
    };
  }, [api, base, id, refreshKey, attempt, follow]);
  const current = result?.api === api && result.id === id && result.refreshKey === refreshKey && result.attempt === attempt;
  return { ...(current ? result : {}), retry: () => setAttempt((value) => value + 1) };
}

function ListControls({ page, more }) {
  const { t, errorText } = useLocale();
  if (page.busy && page.items.length === 0) return null;
  if (!page.busy && !page.error && !page.next) return null;
  return <div className="details operator-message-footer">
    {page.error && <p className="notice error" role="alert">{errorText(page.error)}</p>}
    {page.busy ? <p role="status">{t('common.loading')}</p> :
      <button className="secondary" onClick={more}>{t(page.error ? 'common.retry' : 'notice.loadEarlier')}</button>}
  </div>;
}

function DetailCard({ id, title, detail, close, children }) {
  const { t, errorText } = useLocale();
  const panel = useRef(null);
  useEffect(() => {
    panel.current?.focus({ preventScroll: true });
    panel.current?.scrollIntoView({ block: 'nearest' });
  }, [id]);

  return <Card title={title} action={<button className="secondary" onClick={close}>{t('notice.closeDetails')}</button>}>
    <div className="details operator-message-detail" ref={panel} tabIndex={-1} aria-label={title} role="region">
      {detail.error ? <>
        <p className="notice error" role="alert">{errorText(detail.error)}</p>
        <button className="secondary" onClick={detail.retry}>{t('common.retry')}</button>
      </> : detail.item ? children(detail.item) : <p role="status">{t('common.loading')}</p>}
    </div>
  </Card>;
}

function NoticeLink({ view, id, selected, open, label }) {
  const { t } = useLocale();
  return <a className="secondary" href={consoleHref(view, id)} aria-label={label}
    aria-current={selected === id ? 'location' : undefined}
    onClick={(event) => followConsoleLink(event, () => open(id, event.currentTarget))}>{t('notice.view')}</a>;
}

function useNoticeSelection(open, fallback) {
  const launcher = useRef(null);
  return {
    show(id, element) {
      launcher.current = element;
      open(id);
    },
    close() {
      open('');
      const previous = launcher.current;
      requestAnimationFrame(() => (previous?.isConnected ? previous : fallback.current)?.focus());
      launcher.current = null;
    },
  };
}

function AnnouncementStatus({ status }) {
  const { t } = useLocale();
  const known = Object.hasOwn(statusTone, status);
  return <Badge tone={known ? statusTone[status] : 'neutral'}>{known ? t('notice.state.' + status) : status}</Badge>;
}

function AnnouncementComposer({ action, published, cancel }) {
  const { t } = useLocale();
  const [audience, setAudience] = useState('account');
  const [recipient, setRecipient] = useState('');
  const [error, setError] = useState('');

  function submit(event) {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    const title = operatorText(fields.get('title'));
    const body = operatorText(fields.get('body'));
    if (!validOperatorText(title, 100) || !validOperatorText(body, 2000)) {
      setError('notice.invalidDraft');
      return;
    }
    setError('');
    const everyone = audience === 'all';
    action({
      title: { key: everyone ? 'notice.reviewBroadcast' : 'notice.reviewTargeted' },
      target: { key: everyone ? 'notice.broadcastEffect' : 'notice.targetedEffect', values: { title, recipient } },
      path: announcementsPath,
      method: 'POST',
      requestKey: crypto.randomUUID(),
      body: everyone ? { audience, title, body } : { audience, account_id: recipient, title, body },
      refreshGlobal: false,
      onSuccess: (record) => {
        published(record.id);
        return { key: record.status === 'complete' ? 'notice.delivered' : 'notice.queued' };
      },
    });
  }

  return <Card title={t('notice.compose')} action={<button className="secondary" onClick={cancel}>{t('notice.cancelCompose')}</button>}>
    <form className="details operator-message-form" onSubmit={submit}>
      <div className="operator-message-fields">
        <label>{t('notice.audience')}<select name="audience" autoFocus value={audience} onChange={(event) => setAudience(event.target.value)}>
          <option value="account">{t('notice.oneAccount')}</option><option value="all">{t('notice.allAccounts')}</option>
        </select></label>
        {audience === 'account' && <label>{t('notice.recipientId')}
          <input name="account_id" required pattern={accountPattern} maxLength={64} value={recipient}
            onChange={(event) => setRecipient(event.target.value)} />
        </label>}
      </div>
      {audience === 'all' && <p className="operator-message-help">{t('notice.broadcastHelp')}</p>}
      <label>{t('notice.title')}<input name="title" required maxLength={200} /></label>
      <label>{t('notice.body')}<textarea name="body" required rows={6} maxLength={4000} /></label>
      {error && <p className="notice error" role="alert">{t(error)}</p>}
      <button className="primary">{t('notice.compose')}</button>
    </form>
  </Card>;
}

export function AnnouncementsPanel({ api, action, writable, refreshKey, selected, open }) {
  const { t, time, number } = useLocale();
  const [composing, setComposing] = useState(false);
  const [updated, setUpdated] = useState(0);
  const revision = refreshKey + '/' + updated;
  const { page, more } = useNoticeList(api, announcementsPath, 'announcements', revision);
  const detail = useNoticeDetail(api, announcementsPath, selected, revision, true);
  const history = useRef(null);
  const composeButton = useRef(null);
  const selection = useNoticeSelection(open, history);

  return <>
    {composing && writable && <AnnouncementComposer action={action} cancel={() => {
      setComposing(false);
      requestAnimationFrame(() => composeButton.current?.focus());
    }} published={(id) => {
      selection.show(id);
      setComposing(false);
      setUpdated((value) => value + 1);
    }} />}
    <div className={selected ? 'split operator-message-workspace' : undefined} ref={history}
      tabIndex={-1} aria-label={t('notice.history')} role="region">
      <Card title={t('notice.history')} action={writable && !composing &&
        <button ref={composeButton} className="primary" onClick={() => setComposing(true)}>{t('notice.new')}</button>}>
        {(!page.error || page.items.length > 0) && <Table headers={['notice.title', 'notice.audience', 'notice.deliveryState', 'notice.inboxCount', 'notice.action'].map((key) => t(key))}
          empty={t(page.busy ? 'common.loading' : 'notice.noAnnouncements')} rows={page.items.map((listed) => {
            const record = selected === listed.id && detail.item ? detail.item : listed;
            return <tr key={listed.id} className={selected === listed.id ? 'selected' : undefined}>
              <td className="operator-message-title"><b>{record.title}</b><small>{time(record.created_at)}</small></td>
              <td className={record.audience === 'account' ? 'mono identifier' : undefined}>{targetLabel(t, record)}</td>
              <td><AnnouncementStatus status={record.status} /></td>
              <td>{number(record.delivered)}</td>
              <td><NoticeLink view="announcements" id={record.id} selected={selected} open={selection.show}
                label={t('notice.viewAnnouncement', { id: record.id })} /></td>
            </tr>;
          })} />}
        <ListControls page={page} more={more} />
      </Card>
      {selected && <DetailCard id={selected} title={t('notice.details')} detail={detail} close={selection.close}>{(record) => <>
        <div className="button-row"><h3>{record.title}</h3><AnnouncementStatus status={record.status} /></div>
        <p className="operator-message-body">{record.body}</p>
        <dl className="key-values">
          <div><dt>{t('notice.id')}</dt><dd className="mono">{record.id}</dd></div>
          <div><dt>{t('notice.audience')}</dt><dd>{targetLabel(t, record)}</dd></div>
          <div><dt>{t('notice.inboxCount')}</dt><dd>{number(record.delivered)}</dd></div>
          <div><dt>{t('notice.publisher')}</dt><dd className="mono identifier">{record.created_by}</dd></div>
          <div><dt>{t('notice.publishedAt')}</dt><dd>{time(record.created_at)}</dd></div>
          {record.completed_at && <div><dt>{t('notice.completedAt')}</dt><dd>{time(record.completed_at)}</dd></div>}
        </dl>
      </>}</DetailCard>}
    </div>
  </>;
}

function InboxStatus({ record }) {
  const { t } = useLocale();
  if (record.deleted_at) return <Badge tone="red">{t('inbox.withdrawn')}</Badge>;
  return record.read_at ? <Badge>{t('inbox.read')}</Badge> : <Badge tone="amber">{t('inbox.unread')}</Badge>;
}

function RemoveNotification({ record, action, removed }) {
  const { t } = useLocale();
  const [error, setError] = useState(false);
  return <form className="operator-message-form" onSubmit={(event) => {
    event.preventDefault();
    const reason = operatorText(new FormData(event.currentTarget).get('reason'));
    if (!validOperatorText(reason, 160)) {
      setError(true);
      return;
    }
    setError(false);
    action({
      title: { key: 'inbox.withdraw' },
      target: { key: 'inbox.withdrawEffect', values: { account: record.account_id, id: record.id } },
      path: itemPath(notificationsPath, record.id),
      method: 'DELETE',
      destructive: true,
      body: { reason },
      refreshGlobal: false,
      onSuccess: () => {
        removed();
        return { key: 'inbox.withdrawnToast' };
      },
    });
  }}>
    <label>{t('inbox.reason')}<input name="reason" required maxLength={320} onChange={() => setError(false)} /></label>
    {error && <p className="notice error" role="alert">{t('account.invalidReason')}</p>}
    <button className="danger">{t('inbox.withdraw')}</button>
  </form>;
}

export function NotificationsPanel({ api, action, deletable, sendOnline, refreshKey, selected, open, openAnnouncement }) {
  const { t, time } = useLocale();
  const [account, setAccount] = useState('');
  const [updated, setUpdated] = useState(0);
  const [invalidID, setInvalidID] = useState(false);
  const revision = refreshKey + '/' + updated;
  const { page, more } = useNoticeList(api, notificationsPath, 'notifications', revision, account);
  const detail = useNoticeDetail(api, notificationsPath, selected, revision);
  const lookup = useRef(null);
  const selection = useNoticeSelection(open, lookup);

  return <div className={selected ? 'split operator-message-workspace' : undefined}>
    <Card title={t('inbox.title')}>
      {sendOnline && <OperatorOnlineNotice action={action} />}
      <div className="operator-message-search">
        <form className="inline-form" onSubmit={(event) => {
          event.preventDefault();
          setAccount(operatorText(new FormData(event.currentTarget).get('account_id')));
          selection.show('');
          setUpdated((value) => value + 1);
        }}>
          <label>{t('notice.recipientId')}<input name="account_id" pattern={accountPattern} maxLength={64} placeholder={t('inbox.anyAccount')} /></label>
          <button className="secondary">{t('inbox.filter')}</button>
        </form>
        <form className="inline-form" onSubmit={(event) => {
          event.preventDefault();
          const id = String(new FormData(event.currentTarget).get('id'));
          if (id.length === 19 && id > '9223372036854775807') {
            setInvalidID(true);
            return;
          }
          setInvalidID(false);
          if (id === selected) detail.retry();
          else selection.show(id, document.activeElement);
        }}>
          <label>{t('inbox.id')}<input ref={lookup} name="id" inputMode="numeric" pattern="[1-9][0-9]*" maxLength={19} required
            onChange={() => setInvalidID(false)} /></label>
          <button className="secondary">{t('inbox.lookup')}</button>
        </form>
        {invalidID && <p className="notice error" role="alert">{t('inbox.invalidId')}</p>}
      </div>
      {(!page.error || page.items.length > 0) && <Table headers={['inbox.kind', 'notice.recipient', 'inbox.status', 'notice.action'].map((key) => t(key))}
        empty={t(page.busy ? 'common.loading' : 'inbox.empty')} rows={page.items.map((record) =>
          <tr key={record.id} className={selected === record.id ? 'selected' : undefined}>
            <td className="operator-message-title"><b>{kindLabel(t, record.kind)}</b>
              <small>{time(record.created_at)}</small><small className="mono">{t('inbox.rowId', { id: record.id })}</small></td>
            <td className="mono identifier">{record.account_id}</td>
            <td><InboxStatus record={record} /></td>
            <td><NoticeLink view="notifications" id={record.id} selected={selected} open={selection.show}
              label={t('inbox.viewNotification', { id: record.id })} /></td>
          </tr>)} />}
      <ListControls page={page} more={more} />
    </Card>
    {selected && <DetailCard id={selected} title={t('inbox.details')} detail={detail} close={selection.close}>{(record) => {
      const announcement = record.kind === 'announcement' ? record.data?.data : null;
      return <>
        <div className="button-row"><h3>{kindLabel(t, record.kind)}</h3><InboxStatus record={record} /></div>
        <dl className="key-values">
          <div><dt>{t('inbox.id')}</dt><dd className="mono">{record.id}</dd></div>
          <div><dt>{t('notice.recipient')}</dt><dd className="mono identifier">{record.account_id}</dd></div>
          <div><dt>{t('inbox.deliveredAt')}</dt><dd>{time(record.created_at)}</dd></div>
          {record.read_at && <div><dt>{t('inbox.readAt')}</dt><dd>{time(record.read_at)}</dd></div>}
          {record.deleted_at && <div><dt>{t('inbox.withdrawnAt')}</dt><dd>{time(record.deleted_at)}</dd></div>}
        </dl>
        {announcement?.announcement_id && <div>
          {openAnnouncement ? <a className="text-button" href={consoleHref('announcements', announcement.announcement_id)}
            onClick={(event) => followConsoleLink(event, () => openAnnouncement(announcement.announcement_id))}>
            {t('inbox.sourceAnnouncement', { id: announcement.announcement_id })}</a>
            : <small>{t('inbox.sourceAnnouncement', { id: announcement.announcement_id })}</small>}
        </div>}
        {announcement ? <><b>{announcement.title}</b><p className="operator-message-body">{announcement.body}</p></> :
          <pre className="operator-message-data">{JSON.stringify(record.data, null, 2)}</pre>}
        {deletable && !record.deleted_at && <RemoveNotification key={record.id} record={record} action={action}
          removed={() => setUpdated((value) => value + 1)} />}
      </>;
    }}</DetailCard>}
  </div>;
}
