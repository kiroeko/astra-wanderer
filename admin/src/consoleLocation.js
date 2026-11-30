import { useEffect, useState } from 'react';

const detailKeys = {
  rooms: 'room', accounts: 'account', tournaments: 'tournament', rewards: 'delivery',
  announcements: 'announcement', notifications: 'notification', guilds: 'guild', segments: 'segment',
  operations: 'operation',
};
const viewParams = {
  accounts: ['section'],
  seasons: ['mode'],
  rankings: ['section', 'mode', 'season'],
};
const paramKeys = new Set(Object.values(viewParams).flat());
const paramsFor = (view) => Object.hasOwn(viewParams, view) ? viewParams[view] : [];

function currentLocation() {
  const query = new URLSearchParams(window.location.search);
  const view = query.get('view') || 'overview';
  const detail = Object.hasOwn(detailKeys, view) ? detailKeys[view] : '';
  const params = Object.fromEntries(paramsFor(view).map((key) => [key, query.get(key) || '']));
  return { view, id: detail ? query.get(detail) || '' : '', params };
}

export function consoleHref(view, id = '', params = {}) {
  const url = new URL(window.location.href);
  url.searchParams.set('view', view);
  for (const key of Object.values(detailKeys)) url.searchParams.delete(key);
  for (const key of paramKeys) url.searchParams.delete(key);
  if (id && Object.hasOwn(detailKeys, view)) url.searchParams.set(detailKeys[view], id);
  for (const key of paramsFor(view)) {
    if (params[key]) url.searchParams.set(key, params[key]);
  }
  return url.pathname + url.search + url.hash;
}

export function followConsoleLink(event, open) {
  if (event.button !== 0 || event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  open();
}

export function useConsoleLocation() {
  const [location, setLocation] = useState(currentLocation);
  useEffect(() => {
    const restore = () => setLocation(currentLocation());
    window.addEventListener('popstate', restore);
    return () => window.removeEventListener('popstate', restore);
  }, []);
  function open(view, id = '', params) {
    const previous = currentLocation();
    const href = consoleHref(view, id, params);
    const { pathname, search, hash } = window.location;
    if (href === pathname + search + hash) return;
    window.history.pushState(window.history.state, '', href);
    setLocation(currentLocation());
    if (previous.view !== view) window.scrollTo({ top: 0 });
  }
  return [location, open];
}
