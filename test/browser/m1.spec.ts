// Milestone M1 (docs/08-roadmap/milestones.md) through the dashboard, against
// the real server, installer, agent, PostgreSQL and Docker. Start it with run.sh.
import { chromium, expect, test, type Page } from '@playwright/test';
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import https from 'node:https';
import { homedir, tmpdir } from 'node:os';
import path from 'node:path';

const APP_HOST = 'app.m1.internal';
const CADDY_ROOT = '/var/lib/forgecloud-agent/caddy/data/caddy/pki/authorities/local/root.crt';
const EMAIL = 'admin@example.com';
const PASSWORD = 'a long end to end passphrase';

function env(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`set ${name}`);
  return value;
}

const sudo = (...args: string[]) => execFileSync('sudo', args, { encoding: 'utf8' });

/** Errors the dashboard itself raises. Failed requests are asserted by the steps. */
function watch(page: Page, problems: string[]) {
  page.on('pageerror', (error) => problems.push(`${page.url()}: ${error.message}`));
  page.on('console', (message) => {
    if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) {
      problems.push(`${page.url()}: ${message.text()}`);
    }
  });
}

const status = (page: Page, label: string) => page.getByRole('status').getByText(label, { exact: true });
const log = (page: Page) => page.getByRole('log', { name: 'Deployment log' });

/** One request to the application, over HTTPS verified against Caddy's CA. */
function visit(ca: Buffer): Promise<string> {
  return new Promise((resolve) => {
    const request = https.get(
      { host: '127.0.0.1', port: 443, servername: APP_HOST, headers: { host: APP_HOST }, ca, agent: false, timeout: 10_000 },
      (response) => {
        let body = '';
        response.on('data', (chunk) => (body += chunk));
        response.on('end', () => resolve(`${response.statusCode} ${body.trim()}`));
      },
    );
    request.on('timeout', () => request.destroy(new Error('timeout')));
    request.on('error', (error) => resolve(error.message));
  });
}
const SERVED = '200 hello from version 1';

// CI keeps these, so a visual change can be looked at in both themes and on a phone width.
async function shoot(page: Page, name: string) {
  const size = page.viewportSize();
  for (const colorScheme of ['light', 'dark'] as const) {
    await page.emulateMedia({ colorScheme });
    await page.screenshot({ path: `screenshots/${name}-${colorScheme}.png`, animations: 'disabled' });
  }
  await page.setViewportSize({ width: 390, height: 844 });
  await page.screenshot({ path: `screenshots/${name}-phone.png`, animations: 'disabled' });
  if (size) await page.setViewportSize(size);
  await page.emulateMedia({ colorScheme: null });
}

test('milestone M1 and the Phase 3 actions in the browser', async ({ page }) => {
  const problems: string[] = [];
  watch(page, problems);
  let applicationURL = '';
  let firstURL = '';

  await test.step('1. the user logs in', async () => {
    await page.goto('/setup');
    await page.getByLabel('Bootstrap token').fill(env('E2E_BOOTSTRAP_TOKEN'));
    await page.getByLabel('Your name').fill('Admin');
    await page.getByLabel('Email').fill(EMAIL);
    await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
    await page.getByLabel('Confirm password').fill(PASSWORD);
    await page.getByRole('button', { name: 'Create administrator' }).click();
    await page.getByRole('button', { name: 'Sign out' }).click();
    await expect(page).toHaveURL(/\/login/);
    await shoot(page, 'login');
    await page.getByLabel('Email').fill(EMAIL);
    await page.getByLabel('Password').fill(PASSWORD);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByRole('button', { name: 'Sign out' })).toBeVisible();
    const cookies = await page.context().cookies();
    expect(cookies.map((cookie) => cookie.name)).toContain('__Host-fc_session');
  });

  let command = '';
  let token = '';
  await test.step('2. the user registers a server', async () => {
    await page.getByRole('link', { name: 'Servers', exact: true }).click();
    await page.getByRole('link', { name: 'Add server' }).first().click();
    await page.getByLabel('Name', { exact: true }).fill('e2e-1');
    await page.getByLabel('Public IPv4 address').fill('203.0.113.10');
    await page.getByRole('button', { name: 'Add server' }).click();
    command = (await page.locator('pre[aria-label="1. Install command"]').innerText()).trim();
    token = (await page.locator('pre[aria-label="2. One-time token"]').innerText()).trim();
    await expect(page.getByText('Pending', { exact: true })).toBeVisible();
    await expect(page.getByRole('status').filter({ hasText: 'Waiting for the agent' })).toBeVisible();
  });

  await test.step('3. the agent installs and connects', async () => {
    const tokenFile = path.join(tmpdir(), 'enrolment-token');
    writeFileSync(tokenFile, `${token}\n`, { mode: 0o600 });
    // The command the dashboard shows, run as shown. The addition gives it the
    // token without a terminal.
    execFileSync('sh', ['-c', `${command} --token-file ${tokenFile}`], { cwd: tmpdir(), stdio: 'inherit' });
    await expect(page.getByText('The agent is connected.')).toBeVisible({ timeout: 90_000 });
    await page.getByRole('link', { name: 'View server' }).click();
    await expect(status(page, 'Online')).toBeVisible();
    await expect(page.getByText(/^Sampled /)).toBeVisible({ timeout: 90_000 });
    await shoot(page, 'server');
  });

  await test.step('4. the user connects a Git repository', async () => {
    await page.getByRole('link', { name: 'Projects', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'Projects', level: 1 })).toBeVisible();
    await page.getByLabel('Name', { exact: true }).fill('E2E');
    await page.getByLabel('Slug').fill('e2e');
    await page.getByRole('button', { name: 'Create project' }).click();
    await page.getByLabel('Grant a server').selectOption({ label: 'e2e-1' });
    await page.getByRole('button', { name: 'Grant', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Withdraw e2e-1' })).toBeVisible();
    await page.getByRole('link', { name: 'New application' }).click();
    // The project page has its own "Name" field, so wait for this one first.
    await expect(page.getByRole('heading', { name: 'New application' })).toBeVisible();
    await page.getByLabel('Name', { exact: true }).fill('Web');
    await page.getByLabel('Slug').fill('web');
    await page.getByLabel('Repository URL').fill(env('E2E_GIT_URL'));
    await page.getByLabel('Branch').fill(env('E2E_GIT_BRANCH'));
    await page.getByLabel('Build context').fill('test/e2e/fixtures/app');
    await page.getByLabel('Container port').fill('8080');
    await page.getByLabel('Health check path').fill('/');
    await page.getByLabel('Health check timeout (seconds)').fill('30');
    await page.getByRole('button', { name: 'Create application' }).click();
    await expect(page.getByRole('heading', { name: 'Web', level: 1 })).toBeVisible();
    await expect(status(page, 'Not deployed')).toBeVisible();
    applicationURL = page.url();
  });

  // Lines the WebSocket delivered, to tell live output from a later read.
  let pushed = '';
  page.on('websocket', (socket) => socket.on('framereceived', (frame) => (pushed += String(frame.payload))));

  await test.step('5. the user triggers a deployment', async () => {
    const [response] = await Promise.all([
      page.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith('/deployments')),
      page.getByRole('button', { name: 'Deploy', exact: true }).click(),
    ]);
    expect(response.status()).toBe(202);
    expect((await response.json()).status).toBe('queued');
    await expect(page.getByRole('heading', { name: 'Deployment #1' })).toBeVisible();
    firstURL = page.url();
  });

  await test.step('6. the image builds with live output', async () => {
    await expect(log(page)).toContainText('e2e-build-marker', { timeout: 8 * 60_000 });
    expect(pushed, 'the build output arrived over the WebSocket').toContain('e2e-build-marker');
    await expect(page.getByText(/^[0-9a-f]{12}$/)).toBeVisible();
  });

  await test.step('7. the application starts and passes its health check', async () => {
    await expect(status(page, 'Succeeded')).toBeVisible({ timeout: 5 * 60_000 });
    await expect(log(page)).toContainText('traffic switched to the new version');
    await page.goto(applicationURL);
    await expect(status(page, 'Running')).toBeVisible({ timeout: 60_000 });
  });

  let ca = Buffer.alloc(0);
  await test.step('8. the application is reachable on its domain over HTTPS', async () => {
    await page.getByRole('link', { name: 'Domains' }).click();
    await page.getByLabel('Domain').fill(APP_HOST);
    await page.getByRole('button', { name: 'Add domain' }).click();
    const domain = page.getByRole('listitem').filter({ hasText: APP_HOST });
    await expect(domain.getByText(/^(Provisioning|Active)$/)).toBeVisible({ timeout: 2 * 60_000 });
    await expect.poll(() => sudo('sh', '-c', `cat ${CADDY_ROOT} 2>/dev/null || true`), { timeout: 60_000 }).toContain('BEGIN');
    // Trust Caddy's local CA. The agent reads the system store once, so it restarts.
    sudo('cp', CADDY_ROOT, '/usr/local/share/ca-certificates/forgecloud-caddy.crt');
    sudo('update-ca-certificates');
    sudo('systemctl', 'restart', 'forgecloud-agent');
    ca = Buffer.from(sudo('cat', CADDY_ROOT));
    await expect(domain.getByText('Active', { exact: true })).toBeVisible({ timeout: 3 * 60_000 });

    const rootFile = path.join(tmpdir(), 'caddy-root.crt');
    writeFileSync(rootFile, ca);
    execFileSync('certutil', ['-d', `sql:${homedir()}/.pki/nssdb`, '-A', '-t', 'C,,', '-n', 'caddy', '-i', rootFile]);
    // A new browser, which reads the trust store with the new CA.
    const browser = await chromium.launch({ args: [`--host-resolver-rules=MAP ${APP_HOST} 127.0.0.1`] });
    try {
      const visitor = await browser.newPage();
      await expect(async () => {
        const response = await visitor.goto(`https://${APP_HOST}/`);
        expect(response?.status()).toBe(200);
        await expect(visitor.locator('body')).toContainText('hello from version 1', { timeout: 1_000 });
      }).toPass({ timeout: 60_000 });
    } finally {
      await browser.close();
    }
  });

  await test.step('9. logs and status survive a reload', async () => {
    await page.goto(firstURL);
    await page.reload();
    await expect(status(page, 'Succeeded')).toBeVisible();
    await expect(log(page)).toContainText('e2e-build-marker');
    await expect(log(page)).toContainText('traffic switched to the new version');
    await page.goto(applicationURL);
    await page.reload();
    await expect(status(page, 'Running')).toBeVisible();
    await expect(page.getByRole('row', { name: /#1/ })).toContainText('Active');
    await shoot(page, 'application');
  });

  let number = 1;
  for (const broken of [
    { dockerfile: 'Dockerfile.unhealthy', line: 'this version never listens' },
    { dockerfile: 'Dockerfile.broken', line: 'e2e-broken-build' },
  ]) {
    number += 1;
    await test.step(`a broken deployment (${broken.dockerfile}) leaves version 1 serving`, async () => {
      await page.goto(`${applicationURL}/settings`);
      await page.getByLabel('Dockerfile path').fill(broken.dockerfile);
      await page.getByRole('button', { name: 'Save changes' }).click();
      await expect(page.getByText('Saved. Changes apply with the next deployment.')).toBeVisible();
      await page.getByRole('link', { name: 'Deployments' }).click();

      expect(await visit(ca)).toBe(SERVED);
      const failures: string[] = [];
      let done = false;
      const visitors = (async () => {
        while (!done) {
          const answer = await visit(ca);
          if (answer !== SERVED) failures.push(answer);
          await new Promise((resolve) => setTimeout(resolve, 200));
        }
      })();
      try {
        await page.getByRole('button', { name: 'Deploy', exact: true }).click();
        await expect(page.getByRole('heading', { name: `Deployment #${number}` })).toBeVisible();
        await expect(status(page, 'Failed')).toBeVisible({ timeout: 8 * 60_000 });
        await expect(log(page)).toContainText(broken.line);
      } finally {
        done = true;
        await visitors;
      }
      expect(failures, 'every request during the deployment succeeds').toEqual([]);

      await page.goto(applicationURL);
      await expect(status(page, 'Running')).toBeVisible();
      await expect(page.getByRole('row', { name: /#1/ })).toContainText('Active');
    });
  }

  const history = () => page.goto(applicationURL);
  const succeeds = async (n: number) => {
    await expect(page.getByRole('heading', { name: `Deployment #${n}` })).toBeVisible();
    await expect(status(page, 'Succeeded')).toBeVisible({ timeout: 8 * 60_000 });
    await expect.poll(() => visit(ca), { timeout: 60_000 }).toBe(SERVED);
  };
  /** Waits until the latest lifecycle action of the application has succeeded. */
  const acted = async (type: string) => {
    const api = `/api/v1${new URL(applicationURL).pathname}`;
    await expect
      .poll(
        async () => {
          // In the page, because Node does not trust the certificate of the front.
          const { last_action: action } = await page.evaluate(async (url) => (await fetch(url)).json(), api);
          return `${action?.type} ${action?.status} ${action?.error?.message ?? ''}`.trim();
        },
        { timeout: 2 * 60_000 },
      )
      .toBe(`${type} succeeded`);
  };

  await test.step('redeploy the current image', async () => {
    await history();
    await page.getByRole('button', { name: 'Redeploy current image' }).click();
    await succeeds(4);
  });

  await test.step('roll back to the first deployment', async () => {
    await history();
    await page.getByRole('button', { name: 'Roll back to #1' }).click();
    await page.getByRole('button', { name: 'Confirm rollback to #1' }).click();
    await succeeds(5);
  });

  await test.step('stop, start and restart', async () => {
    await history();
    await page.getByRole('button', { name: 'Stop', exact: true }).click();
    await page.getByRole('button', { name: 'Stop application' }).click();
    await acted('stop');
    await expect(status(page, 'Stopped')).toBeVisible({ timeout: 60_000 });
    expect(await visit(ca)).not.toBe(SERVED);
    await page.getByRole('button', { name: 'Start', exact: true }).click();
    await acted('start');
    await expect(status(page, 'Running')).toBeVisible({ timeout: 60_000 });
    await expect.poll(() => visit(ca), { timeout: 60_000 }).toBe(SERVED);
    await page.getByRole('button', { name: 'Restart', exact: true }).click();
    await acted('restart');
    await expect.poll(() => visit(ca), { timeout: 60_000 }).toBe(SERVED);
    await expect(page.getByText(/^Health last reported /)).toBeVisible();
  });

  await test.step('add a volume, deploy it, then delete it', async () => {
    await page.getByRole('link', { name: 'Volumes' }).click();
    await page.getByLabel('Volume name').fill('data');
    await page.getByLabel('Mount path').fill('/data');
    await page.getByRole('button', { name: 'Add volume' }).click();
    const volume = page.getByRole('listitem').filter({ hasText: '/data' });
    await expect(volume).toBeVisible();
    await expect(page.getByRole('button', { name: 'Delete data' })).toBeDisabled();
    await history();
    await page.getByRole('button', { name: 'Redeploy current image' }).click();
    await succeeds(6);
    await history();
    await page.getByRole('button', { name: 'Stop', exact: true }).click();
    await page.getByRole('button', { name: 'Stop application' }).click();
    await acted('stop');
    await page.getByRole('link', { name: 'Volumes' }).click();
    await page.getByRole('button', { name: 'Delete data' }).click();
    await page.getByRole('button', { name: 'Delete volume and data' }).click();
    await expect(volume).toBeHidden({ timeout: 2 * 60_000 });
    await expect(status(page, 'Not deployed')).toBeVisible({ timeout: 60_000 });
  });

  expect(problems, 'the dashboard raised no errors').toEqual([]);
});
