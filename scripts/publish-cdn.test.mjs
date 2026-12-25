import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import {
  buildCosAuthorization,
  buildTc3Authorization,
  buildUploadPlan,
  publishCliRelease,
  resolveCosHost,
  sha256Hex,
} from './publish-cdn.mjs';

const TEST_COS_HOST = 'example-statics-1250000000.cos.ap-hongkong.myqcloud.com';

test('resolveCosHost requires explicit arg or TENCENT_COS_HOST env var', () => {
  assert.equal(resolveCosHost(TEST_COS_HOST, {}), TEST_COS_HOST);
  assert.equal(resolveCosHost('', { TENCENT_COS_HOST: TEST_COS_HOST }), TEST_COS_HOST);
  assert.throws(() => resolveCosHost('', {}), /Missing Tencent COS host/);
});

test('buildCosAuthorization generates stable XML v5 signature', () => {
  const auth = buildCosAuthorization({
    secretId: 'AKID_TEST',
    secretKey: 'SECRET_TEST',
    method: 'PUT',
    pathname: '/cli/install.sh',
    host: TEST_COS_HOST,
    nowEpochSec: 1700000000,
    ttlSec: 600,
  });
  assert.match(auth, /^q-sign-algorithm=sha1&q-ak=AKID_TEST&q-sign-time=1699999940;1700000600&/);
  assert.match(auth, /&q-header-list=host&q-url-param-list=&q-signature=[0-9a-f]{40}$/);
});

test('buildTc3Authorization generates deterministic TC3-HMAC-SHA256 header', () => {
  const auth = buildTc3Authorization({
    secretId: 'AKID_TEST',
    secretKey: 'SECRET_TEST',
    service: 'cdn',
    host: 'cdn.tencentcloudapi.com',
    payload: '{"Urls":["https://statics.pinepixai.com/cli/latest.txt"]}',
    timestampSec: 1700000000,
  });
  assert.match(
    auth,
    /^TC3-HMAC-SHA256 Credential=AKID_TEST\/2023-11-14\/cdn\/tc3_request, SignedHeaders=content-type;host, Signature=[0-9a-f]{64}$/,
  );
});

test('buildUploadPlan orders immutable archives before mutable entrypoints and validates inputs', () => {
  const root = mkdtempSync(join(tmpdir(), 'pinepix-cdn-test-'));
  try {
    const distDir = join(root, 'dist');
    const scriptsDir = join(root, 'scripts');
    writeFileSync(join(root, '.keep'), '');
    // Create dist and scripts via temp dirs
    const dist = mkdtempSync(join(root, 'd-'));
    const scripts = mkdtempSync(join(root, 's-'));
    writeFileSync(join(dist, 'pinepix_0.2.0_darwin_arm64.tar.gz'), 'archive-bytes');
    writeFileSync(join(dist, 'checksums.txt'), 'abc123  pinepix_0.2.0_darwin_arm64.tar.gz\n');
    writeFileSync(join(dist, 'pinepix-skills.tar.gz'), 'skills-bytes');
    writeFileSync(join(scripts, 'install.sh'), '#!/usr/bin/env bash\n');
    writeFileSync(join(scripts, 'install.ps1'), 'Write-Host hi\n');

    const plan = buildUploadPlan({ tag: 'v0.2.0', distDir: dist, scriptsDir: scripts });
    const keys = plan.map((o) => o.key);
    assert.deepEqual(keys, [
      'cli/releases/v0.2.0/checksums.txt',
      'cli/releases/v0.2.0/pinepix-skills.tar.gz',
      'cli/releases/v0.2.0/pinepix_0.2.0_darwin_arm64.tar.gz',
      'cli/install.sh',
      'cli/install.ps1',
      'cli/latest.txt',
    ]);
    assert.equal(plan.find((o) => o.key === 'cli/latest.txt').body.toString('utf8'), 'v0.2.0\n');
    assert.throws(() => buildUploadPlan({ tag: 'invalid', distDir, scriptsDir }), /Invalid release tag/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('publishCliRelease uploads immutable objects first, purges mutable URLs, and verifies CDN hashes', async () => {
  const root = mkdtempSync(join(tmpdir(), 'pinepix-cdn-pub-'));
  try {
    const dist = mkdtempSync(join(root, 'd-'));
    const scripts = mkdtempSync(join(root, 's-'));
    writeFileSync(join(dist, 'pinepix_0.2.0_linux_amd64.tar.gz'), 'linux-tar');
    writeFileSync(join(dist, 'checksums.txt'), 'deadbeef  pinepix_0.2.0_linux_amd64.tar.gz\n');
    writeFileSync(join(scripts, 'install.sh'), '#!/usr/bin/env bash\necho ok\n');
    writeFileSync(join(scripts, 'install.ps1'), 'Write-Host ok\n');

    const stored = new Map();
    const putOrder = [];
    let purgedUrls = [];

    const mockFetch = async (url, init = {}) => {
      const target = String(url);
      if (init.method === 'PUT') {
        const pathname = new URL(target).pathname.slice(1);
        putOrder.push(pathname);
        stored.set(pathname, Buffer.from(init.body));
        return new Response('', { status: 200, headers: { etag: '"mock"' } });
      }
      if (target.startsWith('https://cdn.tencentcloudapi.com/')) {
        const parsed = JSON.parse(init.body);
        purgedUrls = parsed.Urls;
        return new Response(JSON.stringify({ Response: { TaskId: 'task-1' } }), { status: 200 });
      }
      if (target.startsWith('https://statics.pinepixai.com/')) {
        const pathname = new URL(target).pathname.slice(1);
        const body = stored.get(pathname);
        assert.ok(body, `expected object ${pathname} in mock CDN`);
        return new Response(body, { status: 200 });
      }
      throw new Error(`Unexpected fetch URL: ${target}`);
    };

    const res = await publishCliRelease({
      tag: 'v0.2.0',
      distDir: dist,
      scriptsDir: scripts,
      cosHost: TEST_COS_HOST,
      creds: { secretId: 'id', secretKey: 'key', token: 'tok', source: 'test' },
      fetchImpl: mockFetch,
      log: () => {},
    });

    assert.equal(res.uploaded, 5);
    assert.equal(putOrder.at(-1), 'cli/latest.txt');
    assert.deepEqual(purgedUrls, [
      'https://statics.pinepixai.com/cli/install.sh',
      'https://statics.pinepixai.com/cli/install.ps1',
      'https://statics.pinepixai.com/cli/latest.txt',
    ]);
    assert.equal(sha256Hex(stored.get('cli/latest.txt')), sha256Hex(Buffer.from('v0.2.0\n')));
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
