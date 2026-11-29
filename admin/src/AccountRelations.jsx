import React, { useState } from 'react';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const states = ['friend', 'incoming', 'outgoing', 'blocked'];

function RelationRemoval({ account, counterpart, path, state, action, done, close }) {
  const { t } = useLocale();
  const [error, setError] = useState('');
  return <form className="details account-editor" onSubmit={(event) => {
    event.preventDefault();
    const reason = String(new FormData(event.currentTarget).get('reason')).replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '');
    if (!reason || [...reason].length > 160 || /[\x00\p{Surrogate}]/u.test(reason)) {
      setError('account.invalidReason');
      return;
    }
    setError('');
    const friendship = state === 'friend';
    action({ title: { key: friendship ? 'accountRelation.removeFriend' : 'accountRelation.cancelRequest' },
      target: `${account.display_name} · ${counterpart.display_name} · ${counterpart.id}`,
      path: `${path}/${encodeURIComponent(counterpart.id)}`, method: 'DELETE', body: { reason },
      destructive: true, requestKey: crypto.randomUUID(), refreshGlobal: false,
      onSuccess: () => { done(); return { key: friendship ? 'accountRelation.removedFriend' : 'accountRelation.canceledRequest' }; } });
  }}>
    <p>{account.display_name} · {counterpart.display_name}</p>
    <label>{t('account.reason')}<input name="reason" maxLength={320} required autoFocus /></label>
    {error && <p className="notice error" role="alert">{t(error)}</p>}
    <div className="button-row">
      <button className="danger">{t('accountRelation.review')}</button>
      <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button>
    </div>
  </form>;
}

export function AccountRelations({ account, api, action, canWrite, refreshKey }) {
  const { t, time } = useLocale();
  const [state, setState] = useState('friend');
  const [open, setOpen] = useState(false);
  const [removal, setRemoval] = useState(null);
  const pager = usePager();
  const path = `/v1/admin/accounts/${encodeURIComponent(account.id)}/relations`;
  const page = usePage(api, open ? queryPath(path, { state, after: pager.cursor }) : null, refreshKey);
  const canRemove = canWrite && state !== 'blocked';
  return <Card title={t('accountRelation.title')} action={!open &&
    <button className="secondary" onClick={() => setOpen(true)}>{t('accountRelation.open')}</button>}>
    {open && <>
      <div className="details"><label>{t('accountRelation.state')}
        <select value={state} onChange={(event) => {
          setState(event.target.value);
          setRemoval(null);
          pager.reset();
        }}>
          {states.map((key) => <option key={key} value={key}>{t('accountRelation.state.' + key)}</option>)}
        </select></label></div>
      {canRemove && removal && <RelationRemoval key={`${state}/${removal.id}`} account={account} counterpart={removal}
        path={path} state={state} action={action} close={() => setRemoval(null)}
        done={() => { setRemoval(null); pager.reset(); page.refresh(); }} />}
      <PageStatus page={page} />
      {page.data && <>
        <Table headers={['accountRelation.account', 'accountRelation.since', ...(state === 'friend' ? ['accountRelation.presence'] : []),
          ...(canRemove ? ['common.actions'] : [])].map((key) => t(key))}
          empty={t('accountRelation.empty.' + state)} rows={page.data.relations.map(({ account: counterpart, created_at }) =>
            <tr key={counterpart.id}>
              <td><b>{counterpart.display_name}</b><small className="mono identifier">{counterpart.id}</small></td>
              <td>{time(created_at)}</td>
              {state === 'friend' && <td><Badge tone={counterpart.online ? 'green' : 'neutral'}>
                {t(counterpart.online ? 'accountRelation.online' : 'accountRelation.offline')}</Badge></td>}
              {canRemove && <td><button className="danger" onClick={() => setRemoval(counterpart)}>
                {t(state === 'friend' ? 'accountRelation.removeFriend' : 'accountRelation.cancelRequest')}</button></td>}
            </tr>)} />
        {(pager.previous || page.data.next_cursor) && <div className="details account-pages">
          <Pagination pager={pager} next={page.data.next_cursor} onMove={() => setRemoval(null)} />
        </div>}
      </>}
    </>}
  </Card>;
}
