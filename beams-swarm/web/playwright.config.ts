import { defineConfig } from '@playwright/test';
import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

export default defineConfig({
  testDir: './tests',
  fullyParallel: true,
  workers: process.env.CI ? 4 : undefined,
  retries: 0,
  timeout: process.env.CI ? 20_000 : 30_000,
  expect: { timeout: process.env.CI ? 5_000 : 5_000 },
  reporter: process.env.CI ? 'github' : 'list',
  use: {
    baseURL: 'http://127.0.0.1:7780',
    viewport: { width: 1440, height: 1000 },
    trace: 'retain-on-failure',
    launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH },
  },
  webServer: {
    // CI tests the bundle its build step made. Under 4 workers on a 4-vCPU runner, the dev server's
    // React development build re-renders too slowly and the tests time out.
    command: process.env.CI ? 'npm exec -- vite preview --host 127.0.0.1 --port 7780' : 'npm run dev -- --host 127.0.0.1 --port 7780',
    url: 'http://127.0.0.1:7780',
    reuseExistingServer: !process.env.CI,
    env: { BEAM_SWARM_DIR: mkdtempSync(join(tmpdir(), 'beam-swarm-ui-')) },
  },
});
