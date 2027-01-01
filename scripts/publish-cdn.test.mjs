import assert from 'node:assert/strict';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import {
  buildCosAuthorization,
  buildTc3Authorization,
  buildUploadPlan,
  expectedArchiveNames,
  parseArgs,
  publishCliRelease,
  resolveCosHost,
  sha256Hex,
} from './publish-cdn.mjs';

const TEST_COS_HOST = 'example-statics-1250000000.cos.ap-hongkong.myqcloud.com';

function writeFullDist(distDir, tag, { includeSkills = false } = {}) {
  const names = expectedArchiveNames(tag);
  const checksumLines = [];
  for (const name of names) {
    const content = Buffer.from(`archive-bytes:${name}\n`, 'utf8');
    writeFileSync(join(distDir, name), content);
    checksumLines.push(`${sha256Hex(content)}  ${name}`);
  }
  if (includeSkills) {
    writeFileSync(join(distDir, 'pinepix-skills.tar.gz'), 'skills-bytes');
  }
  writeFileSync(join(distDir, 'checksums.txt'), `${checksumLines.join('\n')}\n`);
  return names;
}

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

test('buildUploadPlan validates all 6 platform archives and checksums.txt SHA-256', () => {
  const root = mkdtempSync(join(tmpdir(), 'pinepix-cdn-test-'));
  try {
    const dist = mkdtempSync(join(root, 'd-'));
    const scripts = mkdtempSync(join(root, 's-'));
    writeFullDist(dist, 'v0.2.0', { includeSkills: true });
    writeFileSync(join(scripts, 'install.sh'), '#!/usr/bin/env bash\n');
    writeFileSync(join(scripts, 'install.ps1'), 'Write-Host hi\n');

    const plan = buildUploadPlan({ tag: 'v0.2.0', distDir: dist, scriptsDir: scripts });
    const keys = plan.map((o) => o.key);
    assert.deepEqual(keys, [
      'cli/releases/v0.2.0/checksums.txt',
      'cli/releases/v0.2.0/pinepix-skills.tar.gz',
      'cli/releases/v0.2.0/pinepix_0.2.0_darwin_amd64.tar.gz',
      'cli/releases/v0.2.0/pinepix_0.2.0_darwin_arm64.tar.gz',
      'cli/releases/v0.2.0/pinepix_0.2.0_linux_amd64.tar.gz',
      'cli/releases/v0.2.0/pinepix_0.2.0_linux_arm64.tar.gz',
      'cli/releases/v0.2.0/pinepix_0.2.0_windows_amd64.zip',
      'cli/releases/v0.2.0/pinepix_0.2.0_windows_arm64.zip',
      'cli/install.sh',
      'cli/install.ps1',
      'cli/latest.txt',
    ]);
    assert.equal(plan.find((o) => o.key === 'cli/latest.txt').body.toString('utf8'), 'v0.2.0\n');
    assert.throws(() => buildUploadPlan({ tag: 'invalid', distDir: dist, scriptsDir: scripts }), /Invalid release tag/);
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('buildUploadPlan rejects missing platform archives and checksum mismatches', () => {
  const root = mkdtempSync(join(tmpdir(), 'pinepix-cdn-invalid-'));
  try {
    const scripts = mkdtempSync(join(root, 's-'));
    writeFileSync(join(scripts, 'install.sh'), '#!/usr/bin/env bash\n');
    writeFileSync(join(scripts, 'install.ps1'), 'Write-Host hi\n');

    // Missing one platform archive.
    const distMissing = mkdtempSync(join(root, 'd-missing-'));
    writeFullDist(distMissing, 'v0.3.0');
    rmSync(join(distMissing, 'pinepix_0.3.0_windows_arm64.zip'));
    assert.throws(
      () => buildUploadPlan({ tag: 'v0.3.0', distDir: distMissing, scriptsDir: scripts }),
      /Missing required release archive.*pinepix_0\.3\.0_windows_arm64\.zip/,
    );

    // Tampered archive fails SHA-256 verification against checksums.txt.
    const distTampered = mkdtempSync(join(root, 'd-tampered-'));
    writeFullDist(distTampered, 'v0.3.0');
    writeFileSync(join(distTampered, 'pinepix_0.3.0_linux_amd64.tar.gz'), 'corrupted-bytes');
    assert.throws(
      () => buildUploadPlan({ tag: 'v0.3.0', distDir: distTampered, scriptsDir: scripts }),
      /SHA-256 mismatch for pinepix_0\.3\.0_linux_amd64\.tar\.gz/,
    );

    // Missing checksum entry fails verification.
    const distNoChecksum = mkdtempSync(join(root, 'd-nochecksum-'));
    const names = writeFullDist(distNoChecksum, 'v0.3.0');
    const partialChecksums = names
      .filter((n) => n !== 'pinepix_0.3.0_darwin_arm64.tar.gz')
      .map((n) => `${sha256Hex(Buffer.from(`archive-bytes:${n}\n`, 'utf8'))}  ${n}`)
      .join('\n');
    writeFileSync(join(distNoChecksum, 'checksums.txt'), `${partialChecksums}\n`);
    assert.throws(
      () => buildUploadPlan({ tag: 'v0.3.0', distDir: distNoChecksum, scriptsDir: scripts }),
      /Missing SHA-256 entry for pinepix_0\.3\.0_darwin_arm64\.tar\.gz/,
    );
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});

test('parseArgs rejects missing option values', () => {
  assert.throws(() => parseArgs(['--tag'], {}), /Option --tag requires a value/);
  assert.throws(() => parseArgs(['--tag', '--dry-run'], {}), /Option --tag requires a value/);
  assert.throws(() => parseArgs(['--dist'], {}), /Option --dist requires a value/);
  assert.throws(() => parseArgs(['--scripts'], {}), /Option --scripts requires a value/);
  assert.throws(() => parseArgs(['--cos-host'], {}), /Option --cos-host requires a value/);
  assert.throws(() => parseArgs(['--bogus'], {}), /Unknown option: --bogus/);

  const parsed = parseArgs(['--tag', 'v0.3.0', '--dist', 'out', '--scripts', 'sc', '--cos-host', TEST_COS_HOST, '--dry-run'], {});
  assert.equal(parsed.tag, 'v0.3.0');
  assert.equal(parsed.distDir, 'out');
  assert.equal(parsed.scriptsDir, 'sc');
  assert.equal(parsed.cosHost, TEST_COS_HOST);
  assert.equal(parsed.dryRun, true);
});

test('publishCliRelease uploads immutable objects first, purges mutable URLs, and verifies CDN hashes', async () => {
  const root = mkdtempSync(join(tmpdir(), 'pinepix-cdn-pub-'));
  try {
    const dist = mkdtempSync(join(root, 'd-'));
    const scripts = mkdtempSync(join(root, 's-'));
    writeFullDist(dist, 'v0.2.0');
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

    assert.equal(res.uploaded, 10);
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
