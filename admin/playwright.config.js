import { defineConfig } from '@playwright/test';

const deployedURL = process.env.ASTRA_ADMIN_E2E_URL;
const previewURL = 'http://127.0.0.1:4179';

export default defineConfig({
  testDir: './e2e',
  testMatch: deployedURL ? 'deployed.spec.js' : 'console.spec.js',
  timeout: deployedURL ? 60_000 : 30_000,
  projects: deployedURL ? [
    { name: 'desktop', use: { viewport: { width: 1440, height: 900 } } },
    { name: 'narrow', use: { viewport: { width: 375, height: 812 } } },
  ] : undefined,
  use: {
    baseURL: deployedURL || previewURL,
    channel: process.env.ASTRA_ADMIN_E2E_CHANNEL || undefined,
    locale: 'en-US',
    trace: deployedURL ? 'off' : 'retain-on-failure',
  },
  webServer: deployedURL ? undefined : {
    command: 'npm run build -- --mode e2e && npm run preview -- --mode e2e --port 4179 --strictPort',
    env: { VITE_API_URL: '' },
    url: previewURL,
    reuseExistingServer: false,
  },
});
