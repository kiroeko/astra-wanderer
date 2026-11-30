import { expect } from '@playwright/test';

export const navigation = (page) => page.locator('#operator-navigation');

export async function signIn(page, { username, password }) {
  await page.goto('/');
  const form = page.locator('.login-form');
  await form.locator('input[name=identifier]').fill(username);
  const passwordField = form.locator('input[name=password]');
  await expect(passwordField).toBeVisible();
  await passwordField.fill(password);
  await form.locator('button.primary').click();
  await expect(navigation(page).locator('a').first()).toBeAttached();
}

export async function openView(page, view) {
  const link = navigation(page).locator(`a[href="/?view=${view}"]`);
  const toggle = page.locator('.sidebar-toggle');
  if (await toggle.isVisible() && !await link.isVisible()) await toggle.click();
  const name = (await link.innerText()).trim();
  await link.click();
  await expect(link).toHaveAttribute('aria-current', 'page');
  await expect(page.getByRole('heading', { level: 1 })).toHaveText(name);
}

export function observeConsole(page) {
  const errors = [];
  const navigations = [];
  page.on('pageerror', (error) => errors.push(error.message));
  page.on('request', (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      navigations.push(new URL(request.url()).pathname);
    }
  });
  return { errors, navigations };
}
