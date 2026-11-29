import React, { useEffect, useRef, useState } from 'react';
import { Card, PageStatus, Pagination, queryPath, Table, usePage, usePager } from './OperatorUI.jsx';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';
import { segmentDescription } from './segmentDescription.js';

const base = '/v1/admin/segments';

function SegmentMembers({ path, api, refreshKey }) {
  const { t, time } = useLocale();
  const pager = usePager();
  const page = usePage(api, queryPath(path + '/members', { after: pager.cursor }), refreshKey);
  return <section>
    <PageStatus page={page} />
    {page.data && <>
      <div className="details"><small>{t('segment.membersAsOf', { time: time(page.data.as_of, true) })}</small></div>
      <Table headers={[t('segment.account'), t('segment.joined')]} empty={t('segment.noMembers')} rows={page.data.members.map((member) =>
        <tr key={member.id}><td><b>{member.display_name}</b><small className="mono identifier">{member.id}</small></td>
          <td>{time(member.created_at, true)}</td></tr>)} />
      {(pager.previous || page.data.next) && <div className="details account-pages">
        <Pagination pager={pager} next={page.data.next} />
      </div>}
    </>}
  </section>;
}

function SegmentDetails({ id, api, canReadMembers, refreshKey, close }) {
  const { t, time, number } = useLocale();
  const [membersOpen, setMembersOpen] = useState(false);
  const path = base + '/' + encodeURIComponent(id);
  const count = usePage(api, path + '/count', refreshKey);
  return <Card className="segment-details" title={id}
    action={<button className="secondary" onClick={close}>{t('segment.close')}</button>}>
    <PageStatus page={count} />
    {count.data && <div className="details">
      <dl className="key-values">
        <div><dt>{t('segment.count')}</dt><dd>{number(count.data.count)}</dd></div>
        <div><dt>{t('segment.counted')}</dt><dd>{time(count.data.as_of, true)}</dd></div>
      </dl>
      <div className="button-row">
        <button className="secondary" onClick={count.refresh}>{t('segment.recount')}</button>
        {canReadMembers && <button className="secondary" aria-expanded={membersOpen}
          onClick={() => setMembersOpen(!membersOpen)}>{t(membersOpen ? 'segment.hideMembers' : 'segment.showMembers')}</button>}
      </div>
    </div>}
    {canReadMembers && membersOpen && <SegmentMembers path={path} api={api} refreshKey={refreshKey} />}
  </Card>;
}

export function OperatorSegments({ api, canReadMembers, refreshKey, active, open }) {
  const { t } = useLocale();
  const catalog = usePage(api, base, refreshKey);
  const detail = useRef(null);
  const launcher = useRef(null);
  useEffect(() => {
    if (!active) return;
    detail.current?.focus({ preventScroll: true });
    detail.current?.scrollIntoView({ block: 'nearest' });
  }, [active]);

  function close() {
    open('');
    launcher.current?.focus();
    launcher.current = null;
  }

  return <div className={active ? 'split segment-workspace' : 'segment-workspace'}>
    <Card title={t('segment.directory')}>
      <PageStatus page={catalog} />
      {catalog.data && <Table headers={['segment.id', 'segment.rule', 'segment.action'].map((key) => t(key))}
        empty={t('segment.empty')} rows={catalog.data.segments.map((segment) =>
        <tr key={segment.id} className={segment.id === active ? 'selected' : undefined}>
          <td className="mono identifier">{segment.id}</td><td className="message-body">{segmentDescription(t, segment) || '—'}</td>
          <td><a className="secondary" href={consoleHref('segments', segment.id)}
            aria-label={t('segment.openId', { id: segment.id })} aria-current={segment.id === active ? 'location' : undefined}
            onClick={(event) => followConsoleLink(event, () => {
              launcher.current = event.currentTarget;
              open(segment.id);
            })}>{t('segment.open')}</a></td>
        </tr>)} />}
    </Card>
    {active && <div ref={detail} className="segment-details-region" tabIndex={-1} role="region" aria-label={t('segment.details')}>
      <SegmentDetails key={active} id={active} api={api} canReadMembers={canReadMembers} refreshKey={refreshKey} close={close} />
    </div>}
  </div>;
}
