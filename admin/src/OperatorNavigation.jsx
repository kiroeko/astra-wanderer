import React, { useRef, useState } from 'react';
import {
  Activity, CalendarDays, ChevronDown, ClipboardList, Database, Flag, Inbox, LayoutDashboard,
  ListFilter, Megaphone, Menu, MessageSquare, PackageCheck, ReceiptText, Server, ShieldCheck,
  SlidersHorizontal, Swords, Trophy, Users,
} from 'lucide-react';
import { consoleHref, followConsoleLink } from './consoleLocation.js';
import { useLocale } from './i18n/LocaleProvider.jsx';

const groups = [
  ['duty', [
    ['overview', LayoutDashboard, ['rooms.read']], ['rooms', Server, ['rooms.read']],
    ['rewards', PackageCheck, ['rewards.read']],
    ['match-queues', Activity, ['metrics.read']], ['host-resources', Activity, ['metrics.read']],
  ]],
  ['players', [
    ['accounts', Users, ['accounts.read']], ['segments', ListFilter, ['segments.read']],
    ['chat', MessageSquare, ['chat.read']], ['guilds', Flag, ['guilds.read']],
    ['storage', Database, ['storage.read', 'storage.moderate']], ['purchases', ReceiptText, ['purchases.read']],
  ]],
  ['events', [
    ['seasons', CalendarDays, ['seasons.read']], ['tournaments', Swords, ['tournaments.read']],
    ['rankings', Trophy, ['rankings.read']], ['announcements', Megaphone, ['announcements.read']],
    ['notifications', Inbox, ['notifications.read']],
  ]],
  ['administration', [
    ['configs', SlidersHorizontal, ['configs.read', 'runtime.read']], ['host-config', Server, ['hosts.config']],
    ['operations', ClipboardList, ['operations.read']], ['analytics', Activity, ['analytics.read']],
    ['audit', ClipboardList, ['audit.read']], ['acl', ShieldCheck, ['acl.manage']], ['staff', Users, ['staff.manage']],
  ]],
];

export function allowedTab(selected, permissions) {
  const available = groups.flatMap(([, tabs]) => tabs).filter(([, , grants]) => grants.some((grant) => permissions.includes(grant)));
  return available.find(([key]) => key === selected)?.[0] ?? available[0]?.[0] ?? '';
}

export function OperatorNavigation({ tab, can, open }) {
  const [expanded, setExpanded] = useState(false);
  const toggle = useRef(null);
  const { t } = useLocale();

  function select(key) {
    const collapsing = expanded && toggle.current?.getClientRects().length > 0;
    setExpanded(false);
    open(key, collapsing && key !== tab);
    if (collapsing && key === tab) toggle.current?.focus();
  }

  return <>
    <button ref={toggle} className="sidebar-toggle" aria-label={t('app.navigation')} aria-expanded={expanded} aria-controls="operator-navigation" type="button"
      onClick={() => setExpanded(!expanded)}><Menu size={18} /><span>{t('app.menu')}</span><ChevronDown size={15} /></button>
    <nav id="operator-navigation" aria-label={t('app.navigation')} data-expanded={expanded}>
      {groups.map(([group, tabs]) => {
        const visible = tabs.filter(([, , grants]) => grants.some(can));
        if (visible.length === 0) return null;
        const label = t('nav.group.' + group);
        return <section key={group} aria-label={label} className="navigation-group">
          <h2>{label}</h2>
          {visible.map(([key, Icon]) => <a key={key} href={consoleHref(key)} aria-current={tab === key ? 'page' : undefined}
            onClick={(event) => followConsoleLink(event, () => select(key))}>
            <Icon size={18} aria-hidden="true" />{t('nav.' + key)}
          </a>)}
        </section>;
      })}
    </nav>
  </>;
}
