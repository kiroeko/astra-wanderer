import { expect, test } from '@playwright/test';
import { observeConsole, openView, signIn } from './console.js';

const operator = { username: 'test-operator', password: 'fixture-password' };
const token = 'fixture-access-token';
const dates = { starts_at: '2026-01-01T00:00:00Z', ends_at: '2026-02-01T00:00:00Z' };
const tournament = (id, name) => ({
  id, name, mode: 'arena', entrant_count: 0, max_entrants: 16, max_attempts: 1, ...dates,
});

async function mockOperatorAPI(page) {
  const reads = new Map([
    ['/v1/admin/access', () => ({ role: 'admin', permissions: ['seasons.read', 'tournaments.read'] })],
    ['/v1/admin/modes', () => [{ key: 'arena', name: 'Arena', ranked: true }, { key: 'expedition', name: 'Expedition' }]],
    ['/v1/admin/seasons/arena', () => [{ id: 1, name: 'Arena season', ...dates }]],
    ['/v1/admin/seasons/expedition', () => [{ id: 2, name: 'Expedition season', ...dates }]],
    ['/v1/admin/tournaments', (url) => url.searchParams.get('after') === 'second-page'
      ? { tournaments: [tournament('second', 'Second tournament')] }
      : { tournaments: [tournament('first', 'First tournament')], next_cursor: 'second-page' }],
    ['/v1/admin/tournaments/series', () => [{
      id: 'rotation', key: 'weekly', name: 'Weekly rotation', mode: 'arena', reset_seconds: 604800,
      duration_seconds: 86400, ...dates,
    }]],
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
  const mode = page.getByRole('combobox', { name: 'Game mode', exact: true });
  await expect(page.getByRole('cell', { name: 'Arena season' })).toBeVisible();
  await mode.selectOption('expedition');
  await expect(page.getByRole('cell', { name: 'Expedition season' })).toBeVisible();

  await openView(page, 'tournaments');
  const first = page.getByRole('button', { name: 'First tournament' });
  await expect(first).toBeVisible();
  await expect(page.getByText('Weekly rotation', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Next page', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Second tournament' })).toBeVisible();
  await expect(first).toHaveCount(0);
  await page.getByRole('button', { name: 'Previous page', exact: true }).click();
  await expect(first).toBeVisible();

  await openView(page, 'seasons');
  await expect(mode).toHaveValue('expedition');
  await expect(page.getByRole('cell', { name: 'Expedition season' })).toBeVisible();
  await expect(page.locator('.login-form')).toHaveCount(0);
  expect(unexpected).toEqual([]);
  expect(errors).toEqual([]);
  expect(navigations).toEqual([]);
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
