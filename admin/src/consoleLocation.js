import { useEffect, useState } from 'react';

const detailKeys = {
  rooms: 'room', accounts: 'account', tournaments: 'tournament', rewards: 'delivery',
  announcements: 'announcement', notifications: 'notification', guilds: 'guild', segments: 'segment',
  operations: 'operation',
};

function currentLocation() {
  const query = new URLSearchParams(window.location.search);
  const view = query.get('view') || 'overview';
  const detail = Object.hasOwn(detailKeys, view) ? detailKeys[view] : '';
  return { view, id: detail ? query.get(detail) || '' : '' };
}

export function consoleHref(view, id = '') {
  const url = new URL(window.location.href);
  url.searchParams.set('view', view);
  for (const key of Object.values(detailKeys)) url.searchParams.delete(key);
  if (id && Object.hasOwn(detailKeys, view)) url.searchParams.set(detailKeys[view], id);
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
  function open(view, id = '') {
    const previous = currentLocation();
    if (previous.view === view && previous.id === id) return;
    window.history.pushState(window.history.state, '', consoleHref(view, id));
    setLocation({ view, id });
    if (previous.view !== view) window.scrollTo({ top: 0 });
  }
  return [location, open];
}
