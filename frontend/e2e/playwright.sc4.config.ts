import { defineConfig } from '@playwright/test';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const artifactsDir = process.env.E2E_ARTIFACTS_DIR ?? path.join(__dirname, '.artifacts', 'sc4');
const useChromium = process.env.E2E_BROWSER === 'chromium';
const baseUrl = process.env.E2E_SC4_BASE_URL ?? 'http://127.0.0.1:4173';

export default defineConfig({
  testDir: path.join(__dirname, 'sc4'),
  testMatch: ['*.spec.ts'],
  fullyParallel: false,
  workers: 1,
  retries: 0,
  timeout: 90_000,
  outputDir: path.join(artifactsDir, 'playwright'),
  reporter: [['list']],
  webServer: process.env.E2E_SC4_BASE_URL
    ? undefined
    : {
        command: 'npm run preview -- --host 127.0.0.1 --port 4173 --strictPort',
        url: 'http://127.0.0.1:4173',
        reuseExistingServer: true,
        cwd: path.resolve(__dirname, '..'),
      },
  use: {
    baseURL: baseUrl,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    serviceWorkers: 'block',
    ...(useChromium ? {} : { channel: 'chrome' }),
  },
});
