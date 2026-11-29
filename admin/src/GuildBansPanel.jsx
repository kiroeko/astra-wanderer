import React, { useState } from 'react';
import { guildAccountIDs, guildReason, maxGuildAccountInput, maxGuildBanSeconds } from './guildForms.js';
import { Badge, Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { useLocale } from './i18n/LocaleProvider.jsx';

const banName = (ban) => ban.display_name || ban.account_id;

function BanForm({ draft, submit, close }) {
  const { t, number } = useLocale();
  const [error, setError] = useState('');
  return <form className="details guild-editor" onSubmit={(event) => {
    event.preventDefault();
    const fields = new FormData(event.currentTarget);
    try {
      const reason = guildReason(fields.get('reason'));
      if (draft.ban) {
        submit({ reason });
      } else {
        const duration = Number(fields.get('duration_seconds'));
        if (!Number.isInteger(duration) || duration < 0 || duration > maxGuildBanSeconds) {
          throw new Error('guild.banInvalidDuration');
        }
        submit({ account_ids: guildAccountIDs(fields.get('account_ids')), duration_seconds: duration, reason });
      }
      setError('');
    } catch (failure) { setError(failure.message); }
  }}>
    {draft.ban ? <p>{t('guild.unbanPerson', { name: banName(draft.ban) })}</p> : <>
      <label>{t('guild.banAccountIds')}<textarea name="account_ids" rows={3} maxLength={maxGuildAccountInput}
        placeholder={t('guild.accountListHint')} required autoFocus /></label>
      <label>{t('guild.banDuration')}<input name="duration_seconds" type="number" min={0} max={maxGuildBanSeconds}
        defaultValue={0} step="1" required /></label>
    </>}
    <label>{t('guild.reason')}<input name="reason" maxLength={320} required autoFocus={Boolean(draft.ban)} /></label>
    {error && <p className="notice error" role="alert">{t(error, { max: number(maxGuildBanSeconds) })}</p>}
    <div className="button-row">
      <button className={draft.ban ? 'primary' : 'danger'}>{t('guild.banReview')}</button>
      <button className="secondary" type="button" onClick={close}>{t('common.cancel')}</button>
    </div>
  </form>;
}

export function GuildBansPanel({ guild, api, action, canWrite, refreshKey }) {
  const { t, time, number, errorText } = useLocale();
  const pager = usePager();
  const path = '/v1/admin/guilds/' + encodeURIComponent(guild.id) + '/bans';
  const page = usePage(api, queryPath(path, { after: pager.cursor }), refreshKey);
  const [draft, setDraft] = useState(null);
  const [message, setMessage] = useState(null);
  const choose = (ban) => { setMessage(null); setDraft({ ban }); };

  function submit(body) {
    const { ban } = draft;
    const title = { key: ban ? 'guild.unbanTitle' : 'guild.banTitle' };
    const expiry = body.duration_seconds > 0 ? { key: 'guild.banSeconds', values: { seconds: number(body.duration_seconds) } }
      : { key: 'guild.banPermanent' };
    const target = ban
      ? { key: 'guild.target', values: { guild: guild.name, detail: ban.display_name
        ? { key: 'guild.namedId', values: { name: ban.display_name, id: ban.account_id } } : ban.account_id } }
      : { key: 'guild.banEffect', values: { guild: guild.name, count: number(body.account_ids.length), expiry } };
    action({
      title,
      target,
      path: ban ? path + '/' + encodeURIComponent(ban.account_id) : path,
      method: ban ? 'DELETE' : 'POST',
      body,
      destructive: !ban,
      requestKey: crypto.randomUUID(),
      onSuccess: () => {
        setDraft(null);
        pager.reset();
        return { key: ban ? 'guild.unbanSaved' : 'guild.banSaved' };
      },
      onError: (failure) => {
        if (failure.status !== 404 && failure.status !== 409) return false;
        setDraft(null);
        setMessage(failure);
        pager.reset();
        page.refresh();
        return true;
      },
    });
  }

  return <Card title={t('guild.bans')} action={canWrite &&
    <button className="danger" onClick={() => choose(null)}>{t('guild.addBan')}</button>}>
    {message && <div className="details"><p className="notice error" role="alert">{errorText(message)}</p></div>}
    {draft && canWrite && <BanForm key={draft.ban?.account_id || 'new-ban'}
      draft={draft} submit={submit} close={() => setDraft(null)} />}
    <PageStatus page={page} />
    {page.data && <>
      <Table headers={['guild.account', 'guild.bannedAt', 'guild.banExpires', ...(canWrite ? ['guild.actions'] : [])].map((key) => t(key))}
        empty={t('guild.noBans')} rows={page.data.bans.map((ban) => <tr key={ban.account_id}>
          <td><b>{banName(ban)}</b>{ban.display_name && <small className="mono identifier">{ban.account_id}</small>}</td>
          <td>{time(ban.banned_at)}</td>
          <td>{ban.expires_at ? time(ban.expires_at) : <Badge>{t('guild.banPermanent')}</Badge>}</td>
          {canWrite && <td><button className="secondary" onClick={() => choose(ban)}>{t('guild.unban')}</button></td>}
        </tr>)} />
      {(pager.previous || page.data.next_cursor) && <div className="details guild-pagination">
        <Pagination pager={pager} next={page.data.next_cursor} label={t('guild.bansNext')} previousLabel={t('guild.bansPrevious')} />
      </div>}
    </>}
  </Card>;
}
