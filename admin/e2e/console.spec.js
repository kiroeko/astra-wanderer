import { expect, test } from '@playwright/test';
import { observeConsole, openView, signIn } from './console.js';

const operator = { username: 'test-operator', password: 'fixture-password' };
const token = 'fixture-access-token';
const dates = { starts_at: '2026-01-01T00:00:00Z', ends_at: '2026-02-01T00:00:00Z' };
const tournament = (id, name) => ({
  id, name, mode: 'arena', entrant_count: 0, max_entrants: 16, max_attempts: 1, ...dates,
});
const duelSeason = { id: '2', name: 'Duel season', ...dates };
const permissionsForEvents = ['seasons.read', 'tournaments.read', 'tournaments.write', 'rankings.read'];

async function mockOperatorAPI(page, { permissions = permissionsForEvents, reads: extraReads = [], writes = new Map() } = {}) {
  const reads = new Map([
    ['/v1/admin/access', () => ({ role: 'admin', permissions })],
    ['/v1/admin/modes', () => [
      { key: 'arena', name: 'Arena', ranked: true }, { key: 'duel', name: 'Duel', ranked: true },
      { key: 'expedition', name: 'Expedition' },
    ]],
    ['/v1/admin/seasons/arena', () => [{ id: 1, name: 'Arena season', ...dates }]],
    ['/v1/admin/seasons/duel', () => [duelSeason]],
    ['/v1/admin/rankings/modes/duel/seasons', () => ({ seasons: [duelSeason] })],
    ['/v1/admin/rankings/modes/duel/wins', () => ({ entries: [] })],
    ['/v1/admin/tournaments', (url) => url.searchParams.get('after') === 'second-page'
      ? { tournaments: [tournament('second', 'Second tournament')] }
      : { tournaments: [tournament('first', 'First tournament')], next_cursor: 'second-page' }],
    ['/v1/admin/tournaments/series', () => [{
      id: 'rotation', key: 'weekly', name: 'Weekly rotation', mode: 'arena', reset_seconds: 604800,
      duration_seconds: 86400, ...dates,
    }]],
    ...extraReads,
  ]);
  const unexpected = [];

  await page.route('**/v1/**', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname === '/v1/admin/sessions') {
      const { identifier, password } = request.postDataJSON();
      if (identifier !== operator.username || password !== operator.password) {
        return route.fulfill({ status: 401, json: { code: 'unauthorized' } });
      }
      return route.fulfill({ status: 201, json: {
        id: 'operator-account', display_name: 'Test operator', role: 'admin', access_token: token,
        access_expires: new Date(Date.now() + 600_000).toISOString(),
      } });
    }
    if (await request.headerValue('authorization') !== 'Bearer ' + token) {
      return route.fulfill({ status: 401, json: { code: 'unauthorized' } });
    }
    const read = reads.get(url.pathname);
    if (request.method() === 'GET' && read) return route.fulfill({ json: read(url) });
    const write = writes.get(request.method() + ' ' + url.pathname);
    if (write) return route.fulfill(await write(request));

    unexpected.push(request.method() + ' ' + url.pathname);
    return route.fulfill({ status: 404, json: { code: 'not_found' } });
  });
  return unexpected;
}

test('season switches and tournament pagination keep the console signed in', async ({ page }) => {
  const unexpected = await mockOperatorAPI(page);
  await signIn(page, operator);
  const { errors, navigations } = observeConsole(page);

  await openView(page, 'seasons');
  const mode = page.getByRole('combobox', { name: 'Ranked mode', exact: true });
  await expect(page.getByRole('cell', { name: 'Arena season' })).toBeVisible();
  await expect(mode.getByRole('option', { name: 'Expedition' })).toHaveCount(0);
  await mode.selectOption('duel');
  await expect(page.getByRole('cell', { name: 'Duel season' })).toBeVisible();
  await page.getByRole('row').filter({ hasText: 'Duel season' }).getByRole('link', { name: 'View season standings' }).click();
  const scope = page.getByRole('combobox', { name: 'Win totals', exact: true });
  await expect(scope).toHaveValue('2');

  await openView(page, 'tournaments');
  await page.goBack();
  await expect(scope).toHaveValue('2');
  await page.goForward();
  const first = page.getByRole('button', { name: 'First tournament' });
  await expect(first).toBeVisible();
  await expect(page.getByText('Weekly rotation', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Next page', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Second tournament' })).toBeVisible();
  await expect(first).toHaveCount(0);
  await page.getByRole('button', { name: 'Previous page', exact: true }).click();
  await expect(first).toBeVisible();

  await page.goBack();
  await page.goBack();
  await expect(mode).toHaveValue('duel');
  await expect(page.getByRole('cell', { name: 'Duel season' })).toBeVisible();
  await expect(page.locator('.login-form')).toHaveCount(0);
  expect(unexpected).toEqual([]);
  expect(errors).toEqual([]);
  expect(navigations).toEqual([]);
});

test('analytics filters a room by source and exposes the authoritative rejection', async ({ page }) => {
  const room = 'skyway-fixture';
  const common = { room, mode: 'skyway', recorded_at: dates.starts_at };
  const events = [
    { ...common, sequence: '1', kind: 'movement.protected_region_denied', source: 'server',
      properties: { tick: '651', detail: { reason: 'vault_locked' } } },
    { ...common, sequence: '2', kind: 'movement.pose_corrected', source: 'client', properties: { snapshot_tick: '652' } },
  ];
  const unexpected = await mockOperatorAPI(page, {
    permissions: ['analytics.read'],
    reads: [['/v1/admin/analytics', url => ({ events: events.filter(event =>
      (!url.searchParams.has('room') || url.searchParams.get('room') === event.room) &&
      (!url.searchParams.has('source') || url.searchParams.get('source') === event.source)) })]],
  });
  await signIn(page, operator);
  await openView(page, 'analytics');
  await expect(page.getByRole('cell', { name: 'Client', exact: true })).toBeVisible();
  await page.getByRole('textbox', { name: 'Room ID' }).fill(room);
  await page.getByRole('combobox', { name: 'Source' }).selectOption('server');
  const filter = page.waitForRequest(request => new URL(request.url()).searchParams.get('source') === 'server');
  await page.getByRole('button', { name: 'Apply filters' }).click();
  expect(new URL((await filter).url()).searchParams.get('room')).toBe(room);
  await expect(page.getByRole('cell', { name: 'Client', exact: true })).toHaveCount(0);
  const rejection = page.getByRole('row').filter({ hasText: 'Protected region denied entry' });
  await expect(rejection.getByRole('cell', { name: 'Server', exact: true })).toBeVisible();
  await rejection.getByText('Show properties', { exact: true }).click();
  await expect(rejection.getByText(/vault_locked/)).toBeVisible();
  expect(unexpected).toEqual([]);
});

test('tournament lists open without forms and their UTC fields validate typed dates', async ({ page }) => {
  const unexpected = await mockOperatorAPI(page);
  await signIn(page, operator);
  await openView(page, 'tournaments');
  const schedule = page.getByRole('region', { name: 'Tournament schedule' });
  const create = schedule.getByRole('button', { name: 'Create tournament', exact: true }).first();
  const form = page.getByRole('form', { name: 'Create tournament', exact: true });
  await expect(page.getByRole('region', { name: 'Tournament series' })).toBeVisible();
  await expect(form).toHaveCount(0);
  await expect(schedule.locator('input[name=starts_before]')).toBeHidden();
  await schedule.getByText('Advanced filters', { exact: true }).click();
  await expect(schedule.locator('input[name=starts_before]')).toBeVisible();

  await create.click();
  await expect(form.locator('input[name=name]')).toBeFocused();
  const starts = form.locator('input[name=starts_at]');
  await expect(starts).toHaveAttribute('placeholder', 'YYYY-MM-DD HH:mm');
  await starts.fill('2027-02-29 16:00');
  expect(await starts.evaluate((input) => input.validity.valid)).toBe(false);
  await starts.fill('2028-02-29 16:00');
  expect(await starts.evaluate((input) => input.validity.valid)).toBe(true);
  await page.locator('.locale-select').selectOption('zh-CN');
  await expect(page.locator('#root input[name=starts_at]')).toHaveValue('2028-02-29 16:00');
  await page.locator('.locale-select').selectOption('en');
  await form.locator('input[name=name]').fill('Night race');
  await form.locator('input[name=ends_at]').fill('2028-02-29 18:00');
  await form.getByRole('button', { name: 'Create tournament', exact: true }).click();
  const confirmation = page.getByRole('dialog', { name: 'Create tournament', exact: true });
  await expect(confirmation).toBeVisible();
  await confirmation.getByRole('button', { name: 'Cancel' }).click();
  await expect(starts).toHaveValue('2028-02-29 16:00');
  await form.getByRole('button', { name: 'Cancel' }).click();
  await expect(form).toHaveCount(0);
  await expect(create).toBeFocused();
  expect(unexpected).toEqual([]);
});

test('account tasks use separate sections and return to the same directory search', async ({ page }) => {
  const account = { id: 'player-1', display_name: 'Test player', role: 'player', created_at: dates.starts_at };
  const unexpected = await mockOperatorAPI(page, {
    permissions: ['accounts.read', 'accounts.ban', 'characters.read'],
    reads: [
      ['/v1/admin/accounts', () => ({ accounts: [account] })],
      ['/v1/admin/accounts/player-1', () => ({ account, characters: [] })],
    ],
  });
  await signIn(page, operator);
  await openView(page, 'accounts');
  const search = page.locator('input[name=search]');
  await search.fill('Test player');
  await search.press('Enter');
  await page.getByRole('link', { name: 'View account', exact: true }).click();
  const sections = page.getByRole('navigation', { name: 'Account sections' });
  await expect(sections.getByRole('link', { name: 'Overview', exact: true })).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('button', { name: 'Ban account', exact: true })).toHaveCount(0);
  await sections.getByRole('link', { name: 'Sign-in and security' }).click();
  await expect(page.getByRole('button', { name: 'Ban account', exact: true })).toBeVisible();
  await sections.getByRole('link', { name: 'Assets', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Assets for Test player' })).toBeVisible();
  await page.goBack();
  await expect(page.getByRole('button', { name: 'Ban account', exact: true })).toBeVisible();
  await page.getByRole('link', { name: 'Back to accounts' }).click();
  await expect(search).toHaveValue('Test player');
  await expect(page.getByRole('link', { name: 'View account', exact: true })).toBeFocused();
  expect(unexpected).toEqual([]);
});

test('a playtest account uses the server-defined starter and accepts no recovery address', async ({ page }) => {
  const account = { id: 'playtest-1', username: 'skyway-player', display_name: 'Skyway pilot', role: 'player', created_at: dates.starts_at };
  const submitted = [];
  const unexpected = await mockOperatorAPI(page, {
    permissions: ['accounts.read', 'accounts.identity', 'accounts.create'],
    reads: [
      ['/v1/admin/accounts', () => ({ accounts: [] })],
      ['/v1/admin/accounts/playtest-1', () => ({ account })],
    ],
    writes: new Map([['POST /v1/admin/accounts', async (request) => {
      submitted.push({ body: request.postDataJSON(), key: await request.headerValue('Idempotency-Key') });
      return { status: 201, json: { account, character: { id: 'starter-1' } } };
    }]]),
  });
  await signIn(page, operator);
  await openView(page, 'accounts');
  await page.getByRole('button', { name: 'Create playtest account', exact: true }).click();
  const form = page.locator('form').filter({ has: page.locator('input[name=username]') });
  await form.getByLabel('Username', { exact: true }).fill('Skyway-Player');
  await form.getByLabel('Display name', { exact: true }).fill(account.display_name);
  await form.getByLabel('Initial password', { exact: true }).fill('fixture-playtest-password');
  await form.locator('input[name=reason]').fill('Two-player test');
  await form.getByRole('button', { name: 'Create playtest account' }).click();
  const confirmation = page.getByRole('dialog', { name: 'Create playtest account' });
  await expect(confirmation.getByText('fixture-playtest-password', { exact: false })).toHaveCount(0);
  await confirmation.getByRole('button', { name: 'Confirm', exact: true }).click();
  await expect(page.getByText('Playtest account skyway-player is ready.')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Skyway pilot', exact: true })).toBeVisible();
  expect(submitted).toEqual([{ key: expect.any(String), body: {
    username: account.username, display_name: account.display_name, password: 'fixture-playtest-password',
    email: '', reason: 'Two-player test',
  } }]);
  expect(unexpected).toEqual([]);
});

test('deleting an existing player takes one confirmation and shows cleanup progress', async ({ page }) => {
  const account = { id: 'old-player', display_name: 'Old playtester', role: 'player', created_at: dates.starts_at };
  const path = '/v1/admin/accounts/' + account.id;
  const submitted = [];
  const receipt = { state: 'pending', requested_at: dates.starts_at };
  const unexpected = await mockOperatorAPI(page, {
    permissions: ['accounts.read', 'accounts.delete'],
    reads: [
      ['/v1/admin/accounts', () => ({ accounts: submitted.length ? [] : [account] })],
      [path, () => ({ account })],
      [path + '/deletion', () => ({ ...receipt, state: 'complete', completed_at: dates.ends_at })],
    ],
    writes: new Map([['DELETE ' + path, async (request) => {
      submitted.push({ body: request.postDataJSON(), key: await request.headerValue('Idempotency-Key') });
      return { status: 202, json: receipt };
    }]]),
  });
  await signIn(page, operator);
  await openView(page, 'accounts');
  await page.getByRole('link', { name: 'View account', exact: true }).click();
  await page.getByRole('link', { name: 'Characters and saves', exact: true }).click();
  const button = page.getByRole('button', { name: 'Delete player', exact: true });
  const dialog = page.getByRole('dialog', { name: 'Permanently delete player' });
  await button.click();
  await expect(dialog.getByText('Old playtester (old-player)', { exact: false })).toBeVisible();
  await expect(dialog.locator('input, textarea')).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await expect(dialog).toHaveCount(0);
  expect(submitted).toEqual([]);

  await button.click();
  await dialog.getByRole('button', { name: 'Confirm', exact: true }).click();
  await expect(page.getByText('Deletion request submitted.', { exact: true })).toBeVisible();
  await expect(page.getByText('Deleted', { exact: true })).toBeVisible();
  await expect(page.getByRole('link', { name: 'View account', exact: true })).toHaveCount(0);
  expect(submitted).toEqual([{ key: expect.any(String), body: {
    confirm_account_id: account.id, reason: 'Confirmed in the operator console',
  } }]);
  expect(unexpected).toEqual([]);
});

test('an operator resets a playtest password with a confirmation', async ({ page }) => {
  const account = { id: 'recover-player', username: 'recover-player', display_name: 'Skyway pilot', role: 'player', created_at: dates.starts_at };
  const path = '/v1/admin/accounts/' + account.id;
  const submitted = [];
  const unexpected = await mockOperatorAPI(page, {
    permissions: ['accounts.read', 'accounts.identity', 'accounts.password'],
    reads: [
      ['/v1/admin/accounts', () => ({ accounts: [account] })],
      [path, () => ({ account })],
      [path + '/platform-identities', () => ({ bindings: [] })],
    ],
    writes: new Map([['POST ' + path + '/player-password', async (request) => {
      submitted.push({ body: request.postDataJSON(), key: await request.headerValue('Idempotency-Key') });
      return { status: 204 };
    }]]),
  });
  await signIn(page, operator);
  await openView(page, 'accounts');
  await page.getByRole('link', { name: 'View account', exact: true }).click();
  await page.getByRole('link', { name: 'Sign-in and security' }).click();
  await page.locator('summary').getByText('Reset player password', { exact: true }).click();
  const form = page.locator('form').filter({ has: page.locator('input[name=password]') });
  await form.getByLabel('New password', { exact: true }).fill('fixture-reset-password');
  await form.locator('input[name=reason]').fill('Recover the playtest account');
  await form.getByRole('button', { name: 'Reset player password' }).click();
  const confirmation = page.getByRole('dialog', { name: 'Reset player password' });
  await expect(confirmation.getByText('fixture-reset-password')).toHaveCount(0);
  expect(submitted).toEqual([]);
  await confirmation.getByRole('button', { name: 'Confirm', exact: true }).click();
  await expect(confirmation).toHaveCount(0);
  await expect(form.getByLabel('New password', { exact: true })).toHaveValue('');
  expect(submitted).toEqual([{ key: expect.any(String), body: { password: 'fixture-reset-password', reason: 'Recover the playtest account' } }]);
  expect(unexpected).toEqual([]);
});

test('narrow room and queue views explain admission and show the latency metrics', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 });
  const node = { id: 'test-host', role: 'combined' };
  const latency = { p50_seconds: 0.1, p95_seconds: 0.25, p99_seconds: 0.5, samples: 20 };
  const unexpected = await mockOperatorAPI(page, {
    permissions: ['rooms.read', 'runtime.read', 'metrics.read'],
    reads: [
      ['/v1/admin/nodes', () => [node]],
      ['/v1/admin/dashboard/summary', () => ({ node, draining: true, rooms: [] })],
      ['/v1/admin/rooms', () => ({ rooms: [] })],
      ['/v1/admin/runtime-settings/modes', () => [{ mode: 'arena', paused: false }, { mode: 'expedition', paused: true }]],
      ['/v1/admin/matchmaking/queues/nodes', () => [node]],
      ['/v1/admin/matchmaking/queues', () => ({ node, window_seconds: 300, queues: [{
        mode: 'arena', queued_groups: 2, in_flight_groups: 1, oldest_queue_seconds: 1,
        match_wait: latency, cancel_latency: latency,
      }] })],
    ],
  });
  await signIn(page, operator);
  await openView(page, 'rooms');
  await expect(page.getByText('This host has stopped accepting new rooms and seats.', { exact: true })).toBeVisible();
  await expect(page.getByText('1 open', { exact: true })).toBeVisible();
  await expect(page.getByText('There are no matching rooms. test-host is draining and has stopped accepting new rooms and seats.')).toBeVisible();
  await page.getByText('Advanced filters', { exact: true }).click();
  await page.locator('input[name=mode]').fill('expedition');
  await page.getByRole('button', { name: 'Apply filters', exact: true }).click();
  await expect(page.getByText(/new admission is paused for Forest expedition/)).toBeVisible();

  await openView(page, 'match-queues');
  const metrics = page.locator('.host-metric-cards');
  await expect(metrics.getByText('Match wait P50 / P95 / P99')).toBeVisible();
  await expect(metrics.getByText('Cancel time P50 / P95 / P99')).toBeVisible();
  const dimensions = await page.evaluate(() => ({
    gap: document.querySelector('.topbar').getBoundingClientRect().top - document.querySelector('.sidebar').getBoundingClientRect().bottom,
    horizontalOverflow: document.scrollingElement.scrollWidth - document.documentElement.clientWidth,
  }));
  expect(Math.abs(dimensions.gap)).toBeLessThan(1);
  expect(dimensions.horizontalOverflow).toBeLessThanOrEqual(0);
  expect(unexpected).toEqual([]);
});

test('a denied tournament read leaves the console usable and can be retried', async ({ page }) => {
  const unexpected = await mockOperatorAPI(page);
  await page.route((url) => url.pathname === '/v1/admin/tournaments',
    (route) => route.fulfill({ status: 403, json: { code: 'forbidden' } }), { times: 1 });
  await signIn(page, operator);
  const { errors, navigations } = observeConsole(page);

  await openView(page, 'tournaments');
  await expect(page.getByRole('alert')).toHaveText('Your account cannot perform this action.');
  await page.getByRole('button', { name: 'Retry', exact: true }).click();
  await expect(page.getByRole('button', { name: 'First tournament' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);
  expect(unexpected).toEqual([]);
  expect(errors).toEqual([]);
  expect(navigations).toEqual([]);
});
