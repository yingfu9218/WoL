// 可选开发检查：需要 Node.js 20+、Playwright 和本机 Chrome，不属于部署依赖。
const { chromium } = require('playwright');
const fs = require('fs');
const os = require('os');
const path = require('path');
const crypto = require('crypto');
const net = require('net');
const dgram = require('dgram');
const { spawn } = require('child_process');
const assert = require('assert/strict');

const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'wolweb-verify-'));
const binary = path.resolve(__dirname, '../dist/wolweb-linux-amd64');
const udp = dgram.createSocket('udp4');
let child, browser, probe;

async function port() {
  const server = net.createServer();
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const value = server.address().port;
  await new Promise(resolve => server.close(resolve));
  return value;
}

(async () => {
  const packets = [];
  udp.on('message', message => packets.push(message));
  await new Promise(resolve => udp.bind(0, '127.0.0.1', resolve));
  const probePort = await port();
  const httpPort = await port();
  const config = {
    title: '唤醒工作台', allowed_networks: ['127.0.0.0/8'], devices: [{
      id: 'yingfu-pc', name: '主力电脑', mac: '00:E0:70:B7:28:7A',
      broadcast: '127.0.0.1', port: udp.address().port, ip: '127.0.0.1', probe_port: probePort,
    }],
  };
  fs.writeFileSync(path.join(temp, 'config.json'), JSON.stringify(config));
  // 回归检查：9 字节密码必须能够启动服务并完成登录。
  const password = crypto.randomBytes(5).toString('hex').slice(0, 9);
  const env = { ...process.env, WOL_PASSWORD: password, WOL_USERNAME: 'admin', WOL_COOKIE_SECURE: 'false' };
  delete env.WOL_PASSWORD_FILE;
  child = spawn(binary, ['-listen', `127.0.0.1:${httpPort}`, '-config', path.join(temp, 'config.json')], {
    cwd: temp, env, stdio: ['ignore', 'ignore', 'pipe'],
  });
  let logs = '';
  child.stderr.on('data', data => { logs += data; });
  const url = `http://127.0.0.1:${httpPort}`;
  let ready = false;
  for (let i = 0; i < 30; i++) {
    try { if ((await fetch(url + '/healthz')).ok) { ready = true; break; } } catch {}
    await delay(100);
  }
  assert(ready, 'server failed to start: ' + logs);
  assert.equal((await fetch(url + '/api/devices')).status, 401);
  browser = await chromium.launch({
    executablePath: process.env.WOL_BROWSER_EXECUTABLE || '/usr/bin/google-chrome',
    headless: true, args: ['--no-sandbox', '--disable-dev-shm-usage'],
  });
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } });
  const page = await context.newPage();
  const errors = [], requests = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('request', request => requests.push(request.url()));
  await page.goto(url);
  await page.locator('#login-view').waitFor({ state: 'visible' });
  await page.screenshot({ path: path.join(temp, 'desktop-login.png'), fullPage: true, animations: 'disabled' });
  await page.locator('#username').fill('admin');
  await page.locator('#password').fill('incorrect-password');
  await page.locator('#login-submit').click();
  await page.getByText('用户名或密码错误，或账号已停用', { exact: true }).waitFor();
  await page.locator('#password').fill(password);
  await page.locator('#login-submit').click();
  await page.locator('.device-card').waitFor();
  await page.getByText('未检测到服务', { exact: true }).waitFor();
  await page.getByRole('button', { name: '唤醒 主力电脑' }).click();
  await page.getByText('等待上线', { exact: true }).waitFor();
  assert.equal(packets.length, 3);
  const want = Buffer.concat([Buffer.alloc(6, 255), ...Array.from({ length: 16 }, () => Buffer.from('00e070b7287a', 'hex'))]);
  for (const packet of packets) assert(packet.equals(want), 'incorrect UDP payload');
  await page.getByText('已发送 3 个唤醒包', { exact: true }).waitFor();
  await page.screenshot({ path: path.join(temp, 'desktop-dashboard.png'), fullPage: true, animations: 'disabled' });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.screenshot({ path: path.join(temp, 'mobile-dashboard.png'), fullPage: true, animations: 'disabled' });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'mobile horizontal overflow');
  probe = net.createServer(socket => socket.end());
  await new Promise(resolve => probe.listen(probePort, '127.0.0.1', resolve));
  await page.getByText('服务可达', { exact: true }).waitFor({ timeout: 12000 });

  await page.locator('#account-button').click();
  await page.locator('#current-password').fill(password);
  await page.locator('#new-password').fill('q');
  await page.locator('#new-password-confirm').fill('q');
  await page.locator('#password-save').click();
  await page.locator('#login-view').waitFor({ state: 'visible' });
  await page.locator('#username').fill('admin');
  await page.locator('#password').fill('q');
  await page.locator('#login-submit').click();
  await page.locator('.device-card').waitFor();
  await page.locator('#users-tab').click();
  await page.locator('.user-row').waitFor();
  await page.locator('#add-user').click();
  await page.locator('#user-username').fill('managed');
  await page.locator('#user-password').fill('m');
  await page.screenshot({ path: path.join(temp, 'mobile-account-dialog.png'), fullPage: true, animations: 'disabled' });
  await page.locator('#user-save').click();
  await page.getByRole('button', { name: '编辑账号 managed', exact: true }).waitFor();

  const userContext = await browser.newContext({ viewport: { width: 390, height: 844 } });
  const userPage = await userContext.newPage();
  userPage.on('pageerror', error => errors.push(error.message));
  userPage.on('request', request => requests.push(request.url()));
  await userPage.goto(url);
  await userPage.locator('#auth-switch').click();
  await userPage.locator('#username').fill('alice');
  await userPage.locator('#password').fill('a');
  await userPage.locator('#confirm-password').fill('a');
  await userPage.locator('#login-submit').click();
  await userPage.getByText('还没有设备', { exact: true }).waitFor();
  assert(await userPage.locator('#users-tab').isHidden(), 'normal user sees administrator navigation');
  assert.equal((await userContext.request.get(url + '/api/admin/users')).status(), 403);
  await userPage.locator('#add-device').click();
  await userPage.locator('#device-name').fill('Alice PC');
  await userPage.locator('#device-mac').fill('00:11:22:33:44:55');
  await userPage.locator('#device-broadcast').fill('127.0.0.1');
  await userPage.locator('#device-port').fill(String(udp.address().port));
  await userPage.screenshot({ path: path.join(temp, 'mobile-device-dialog.png'), fullPage: true, animations: 'disabled' });
  await userPage.locator('#device-save').click();
  await userPage.getByRole('heading', { name: 'Alice PC', exact: true }).waitFor();
  assert.equal(await userPage.getByRole('heading', { name: '主力电脑', exact: true }).count(), 0, 'device ownership leaked');
  await userPage.getByRole('button', { name: '编辑 Alice PC', exact: true }).click();
  await userPage.locator('#device-name').fill('Alice Laptop');
  await userPage.locator('#device-save').click();
  await userPage.getByRole('heading', { name: 'Alice Laptop', exact: true }).waitFor();
  await userPage.screenshot({ path: path.join(temp, 'mobile-user-devices.png'), fullPage: true, animations: 'disabled' });
  assert(await userPage.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'user mobile horizontal overflow');

  await page.locator('#refresh-users').click();
  await page.getByRole('button', { name: '编辑账号 alice', exact: true }).click();
  await page.locator('#user-disabled').check();
  await page.locator('#user-save').click();
  await userPage.locator('#login-view').waitFor({ state: 'visible', timeout: 12000 });
  await page.getByRole('button', { name: '编辑账号 alice', exact: true }).click();
  await page.locator('#user-disabled').uncheck();
  await page.locator('#user-password').fill('z');
  await page.locator('#user-save').click();
  await userPage.locator('#username').fill('alice');
  await userPage.locator('#password').fill('z');
  await userPage.locator('#login-submit').click();
  await userPage.getByRole('heading', { name: 'Alice Laptop', exact: true }).waitFor();
  await page.getByRole('button', { name: '查看 alice 的设备', exact: true }).click();
  await page.getByRole('heading', { name: 'Alice Laptop', exact: true }).waitFor();
  await page.locator('#owner-back').click();
  await page.getByRole('heading', { name: '主力电脑', exact: true }).waitFor();
  await page.locator('#users-tab').click();
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.screenshot({ path: path.join(temp, 'admin-users.png'), fullPage: true, animations: 'disabled' });
  await page.setViewportSize({ width: 390, height: 844 });
  page.once('dialog', dialog => dialog.accept());
  await page.getByRole('button', { name: '删除账号 managed', exact: true }).click();
  await page.getByRole('button', { name: '编辑账号 managed', exact: true }).waitFor({ state: 'detached' });
  await userPage.locator('#logout').click();
  await page.locator('#logout').click();
  await page.locator('#login-view').waitFor({ state: 'visible' });
  assert(await page.locator('#notice').isHidden(), 'logout left a device notification visible');
  assert.equal((await context.request.get(url + '/api/devices')).status(), 401);
  await page.screenshot({ path: path.join(temp, 'mobile-login.png'), fullPage: true, animations: 'disabled' });
  await page.setViewportSize({ width: 320, height: 740 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), '320px horizontal overflow');
  const stopped = new Promise(resolve => child.once('exit', resolve));
  child.kill('SIGTERM');
  await stopped;
  child = spawn(binary, ['-listen', `127.0.0.1:${httpPort}`, '-config', path.join(temp, 'config.json')], { cwd: temp, env, stdio: 'ignore' });
  for (let i = 0; i < 40; i++) { try { if ((await fetch(url + '/healthz')).ok) break; } catch {} await delay(100); }
  await page.goto(url);
  await page.locator('#username').fill('admin');
  await page.locator('#password').fill('q');
  await page.locator('#login-submit').click();
  await page.getByRole('heading', { name: '主力电脑', exact: true }).waitFor();
  await page.locator('#users-tab').click();
  await page.getByRole('button', { name: '查看 alice 的设备', exact: true }).click();
  await page.getByRole('heading', { name: 'Alice Laptop', exact: true }).waitFor();
  page.once('dialog', dialog => dialog.accept());
  await page.getByRole('button', { name: '删除 Alice Laptop', exact: true }).click();
  await page.getByText('还没有设备', { exact: true }).waitFor();
  assert.equal(errors.length, 0, errors.join('\n'));
  assert(requests.every(request => request.startsWith(url)), 'external runtime request');
  console.log('PASS: embedded UI; short passwords; registration; isolated device CRUD; real UDP packets; online detection; admin creation/disable/reset/delete; session revocation; SQLite persistence across restart; mobile layout; zero JS errors/external resources.');
  console.log('Screenshots:', temp);
})().catch(error => {
  console.error(error);
  process.exitCode = 1;
}).finally(async () => {
  if (browser) await browser.close();
  if (child) child.kill('SIGTERM');
  if (probe) probe.close();
  udp.close();
});
