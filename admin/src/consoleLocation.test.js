import { afterEach, expect, test, vi } from 'vitest';
import { consoleHref, followConsoleLink } from './consoleLocation.js';

afterEach(() => vi.unstubAllGlobals());

test('changing views clears the previous detail while preserving unrelated URL state', () => {
  const location = new URL('https://operator.example.test/?view=accounts&account=old&source=review#section');
  vi.stubGlobal('window', { location });

  const href = new URL(consoleHref('rooms', 'room/one'), location);
  expect(Object.fromEntries(href.searchParams)).toEqual({ view: 'rooms', source: 'review', room: 'room/one' });
  expect(href.hash).toBe('#section');
  expect(new URL(consoleHref('rooms'), location).searchParams.has('room')).toBe(false);
});

test('an ordinary click changes the operator view without browser navigation', () => {
  const event = { button: 0, preventDefault: vi.fn() };
  const open = vi.fn();

  followConsoleLink(event, open);

  expect(event.preventDefault).toHaveBeenCalledOnce();
  expect(open).toHaveBeenCalledOnce();
});

test('ranking and account links keep only the state owned by the destination', () => {
  const location = new URL('https://operator.example.test/?view=rankings&section=wins&mode=duel&season=2&source=review');
  vi.stubGlobal('window', { location });

  const account = new URL(consoleHref('accounts', 'player-1', { section: 'assets', mode: 'unused' }), location);
  expect(Object.fromEntries(account.searchParams)).toEqual({
    view: 'accounts', source: 'review', account: 'player-1', section: 'assets',
  });
  const rankings = new URL(consoleHref('rankings', '', { section: 'wins', mode: 'duel', season: '9' }), location);
  expect(Object.fromEntries(rankings.searchParams)).toEqual({
    view: 'rankings', source: 'review', section: 'wins', mode: 'duel', season: '9',
  });
});

test.each([
  { button: 1 },
  { ctrlKey: true },
  { metaKey: true },
  { shiftKey: true },
  { altKey: true },
  { defaultPrevented: true },
])('leaves special clicks to the browser (%j)', (override) => {
  const event = { button: 0, preventDefault: vi.fn(), ...override };
  const open = vi.fn();

  followConsoleLink(event, open);

  expect(event.preventDefault).not.toHaveBeenCalled();
  expect(open).not.toHaveBeenCalled();
});
