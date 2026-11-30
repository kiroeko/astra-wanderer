import { readFile } from 'node:fs/promises';
import { expect, test } from '@playwright/test';
import { navigation, observeConsole, openView, signIn } from './console.js';

const configPath = new URL('../../server/configs/config.local.json', import.meta.url);
const adminRead = (path) => (response) => response.request().method() === 'GET' && new URL(response.url()).pathname === path;

test('the deployed console opens its menus with the running API', async ({ page }) => {
  const settings = JSON.parse((await readFile(configPath, 'utf8')).replace(/^\uFEFF/, ''));
  const operator = settings.administrators?.find(({ username, password }) => username && password);
  if (!operator) throw new Error('Set a test administrator in server/configs/config.local.json.');

  const failedReads = [];
  page.on('response', (response) => {
    const path = new URL(response.url()).pathname;
    if (path.startsWith('/v1/admin/') && response.request().method() === 'GET' && !response.ok()) {
      failedReads.push(`${response.status()} ${path}`);
    }
  });
  await signIn(page, operator);
  const { errors, navigations } = observeConsole(page);
  const views = await navigation(page).locator('a[href*="view="]').evaluateAll((links) =>
    links.map((link) => new URL(link.href).searchParams.get('view')));
  expect(views).toEqual(expect.arrayContaining(['seasons', 'tournaments', 'rankings']));
  for (const view of views) {
    await test.step(view, async () => {
      if (view === 'tournaments') {
        const [response] = await Promise.all([
          page.waitForResponse(adminRead('/v1/admin/tournaments')), openView(page, view),
        ]);
        expect(response.ok()).toBe(true);
        expect(await response.json()).toMatchObject({ tournaments: expect.any(Array) });
        await expect(page.getByRole('heading', { name: 'Tournament schedule' })).toBeVisible();
      } else {
        await openView(page, view);
      }
      if (view === 'seasons') {
        const select = page.getByRole('combobox', { name: 'Ranked mode', exact: true });
        await expect(select.locator('option').first()).toBeAttached();
        const modes = await select.locator('option').evaluateAll((options) => options.map((option) => option.value));
        const selected = await select.inputValue();
        for (const mode of modes.filter((key) => key !== selected)) {
          const [response] = await Promise.all([
            page.waitForResponse(adminRead('/v1/admin/seasons/' + encodeURIComponent(mode))), select.selectOption(mode),
          ]);
          expect(response.ok()).toBe(true);
          expect(await response.json()).toEqual(expect.any(Array));
        }
        await expect(page.getByRole('heading', { name: 'Season directory' })).toBeVisible();
      }
      const content = page.locator('main .content');
      await expect(content).not.toBeEmpty();
      await expect(content.getByText('Loading…', { exact: true })).toHaveCount(0);
      await expect(content.getByRole('alert')).toHaveCount(0);
      await expect(page.locator('.login-form')).toHaveCount(0);
      if (page.viewportSize().width === 375) {
        const dimensions = await page.evaluate(() => ({
          gap: document.querySelector('.topbar').getBoundingClientRect().top - document.querySelector('.sidebar').getBoundingClientRect().bottom,
          overflow: document.scrollingElement.scrollWidth - document.documentElement.clientWidth,
        }));
        expect(Math.abs(dimensions.gap)).toBeLessThan(1);
        expect(dimensions.overflow).toBeLessThanOrEqual(0);
      }
    });
  }

  expect(failedReads).toEqual([]);
  expect(errors).toEqual([]);
  expect(navigations).toEqual([]);
  await page.getByRole('button', { name: 'Sign out of the operator account' }).click();
  await expect(page.locator('.login-form')).toBeVisible();
});
