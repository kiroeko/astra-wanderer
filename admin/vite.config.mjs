import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

export default defineConfig(({ mode }) => ({
  plugins: [react()],
  test: {
    include: ['src/**/*.test.js'],
  },
  ...(mode === 'e2e' && {
    cacheDir: 'node_modules/.cache/astra-e2e/vite',
    build: { outDir: 'node_modules/.cache/astra-e2e/dist' },
  }),
  server: {
    proxy: {
      '/v1': process.env.ASTRA_ADMIN_API || 'http://127.0.0.1:7080',
    },
  },
}));
