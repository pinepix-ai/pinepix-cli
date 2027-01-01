#!/usr/bin/env node
import { createHash, createHmac } from 'node:crypto';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { pathToFileURL } from 'node:url';

export const DEFAULT_CDN_ORIGIN = 'https://statics.pinepixai.com';
export const DEFAULT_OBJECT_PREFIX = 'cli';
export const DEFAULT_REGION = 'ap-hongkong';

export const REQUIRED_TARGETS = [
  { goos: 'darwin', goarch: 'amd64', ext: 'tar.gz' },
  { goos: 'darwin', goarch: 'arm64', ext: 'tar.gz' },
  { goos: 'linux', goarch: 'amd64', ext: 'tar.gz' },
  { goos: 'linux', goarch: 'arm64', ext: 'tar.gz' },
  { goos: 'windows', goarch: 'amd64', ext: 'zip' },
  { goos: 'windows', goarch: 'arm64', ext: 'zip' },
];

export function expectedArchiveNames(tag) {
  const cleanVersion = String(tag || '').trim().replace(/^v/, '');
  return REQUIRED_TARGETS.map(({ goos, goarch, ext }) => `pinepix_${cleanVersion}_${goos}_${goarch}.${ext}`);
}

export function parseChecksumsFile(content) {
  const map = new Map();
  const lines = String(content || '').split(/\r?\n/);
  for (const rawLine of lines) {
    const line = rawLine.trim();
    if (!line) continue;
    const match = /^([0-9a-fA-F]{64})\s+\*?(\S+)$/.exec(line);
    if (!match) {
      throw new Error(`Malformed checksums.txt line: "${line}"`);
    }
    const sha = match[1].toLowerCase();
    const name = match[2];
    if (map.has(name) && map.get(name) !== sha) {
      throw new Error(`Conflicting SHA-256 entries for ${name} in checksums.txt`);
    }
    map.set(name, sha);
  }
  return map;
}

export function resolveCosHost(cosHost, env = process.env) {
  const host = String(cosHost || env.TENCENT_COS_HOST || '').trim();
  if (!host) {
    throw new Error('Missing Tencent COS host (pass --cos-host or set TENCENT_COS_HOST)');
  }
  return host;
}

export function sha256Hex(bytes) {
  return createHash('sha256').update(bytes).digest('hex');
}

export function md5Base64(bytes) {
  return createHash('md5').update(bytes).digest('base64');
}

export function cosUrlEncode(str) {
  return encodeURIComponent(str).replace(/[!'()*]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`);
}

export function buildCosAuthorization({
  secretId,
  secretKey,
  method,
  pathname,
  host,
  nowEpochSec = Math.floor(Date.now() / 1000),
  ttlSec = 900,
}) {
  if (!secretId || !secretKey) {
    throw new Error('Missing Tencent Cloud secretId or secretKey');
  }
  const normalizedMethod = String(method || 'PUT').toLowerCase();
  const normalizedPath = pathname.startsWith('/') ? pathname : `/${pathname}`;
  const keyTime = `${nowEpochSec - 60};${nowEpochSec + ttlSec}`;

  const signKey = createHmac('sha1', secretKey).update(keyTime).digest('hex');
  const httpHeaders = `host=${cosUrlEncode(host)}`;
  const httpString = `${normalizedMethod}\n${normalizedPath}\n\n${httpHeaders}\n`;
  const sha1HttpString = createHash('sha1').update(httpString).digest('hex');
  const stringToSign = `sha1\n${keyTime}\n${sha1HttpString}\n`;
  const signature = createHmac('sha1', signKey).update(stringToSign).digest('hex');

  return [
    'q-sign-algorithm=sha1',
    `q-ak=${secretId}`,
    `q-sign-time=${keyTime}`,
    `q-key-time=${keyTime}`,
    'q-header-list=host',
    'q-url-param-list=',
    `q-signature=${signature}`,
  ].join('&');
}

export function buildTc3Authorization({
  secretId,
  secretKey,
  service,
  host,
  payload,
  timestampSec = Math.floor(Date.now() / 1000),
}) {
  const date = new Date(timestampSec * 1000).toISOString().slice(0, 10);
  const canonicalHeaders = `content-type:application/json; charset=utf-8\nhost:${host}\n`;
  const signedHeaders = 'content-type;host';
  const hashedPayload = sha256Hex(Buffer.from(payload, 'utf8'));
  const canonicalRequest = `POST\n/\n\n${canonicalHeaders}\n${signedHeaders}\n${hashedPayload}`;
  const credentialScope = `${date}/${service}/tc3_request`;
  const stringToSign = `TC3-HMAC-SHA256\n${timestampSec}\n${credentialScope}\n${sha256Hex(Buffer.from(canonicalRequest, 'utf8'))}`;

  const secretDate = createHmac('sha256', `TC3${secretKey}`).update(date).digest();
  const secretService = createHmac('sha256', secretDate).update(service).digest();
  const secretSigning = createHmac('sha256', secretService).update('tc3_request').digest();
  const signature = createHmac('sha256', secretSigning).update(stringToSign).digest('hex');

  return `TC3-HMAC-SHA256 Credential=${secretId}/${credentialScope}, SignedHeaders=${signedHeaders}, Signature=${signature}`;
}

export async function assumeTencentOidcCredentials({
  env = process.env,
  fetchImpl = globalThis.fetch,
} = {}) {
  const roleArn = (env.TENCENT_STATICS_ROLE_ARN || '').trim();
  const providerId = (env.TENCENT_OIDC_PROVIDER || 'github-actions').trim();
  const reqUrl = (env.ACTIONS_ID_TOKEN_REQUEST_URL || '').trim();
  const reqToken = (env.ACTIONS_ID_TOKEN_REQUEST_TOKEN || '').trim();
  if (!roleArn || !reqUrl || !reqToken) {
    return null;
  }

  const audience = 'sts.tencentcloudapi.com';
  const oidcUrl = new URL(reqUrl);
  oidcUrl.searchParams.set('audience', audience);
  const oidcRes = await fetchImpl(oidcUrl, {
    headers: { Authorization: `Bearer ${reqToken}` },
    redirect: 'error',
    signal: AbortSignal.timeout(15_000),
  });
  if (!oidcRes.ok) {
    throw new Error(`GitHub OIDC token request failed: HTTP ${oidcRes.status}`);
  }
  const { value: idToken } = await oidcRes.json();
  if (!idToken) {
    throw new Error('GitHub OIDC response missing token value');
  }

  const region = (env.TENCENT_REGION || DEFAULT_REGION).trim();
  const runId = env.GITHUB_RUN_ID || 'local';
  const attempt = env.GITHUB_RUN_ATTEMPT || '1';
  const stsRes = await fetchImpl(`https://${audience}/`, {
    method: 'POST',
    redirect: 'error',
    signal: AbortSignal.timeout(15_000),
    headers: {
      Authorization: 'SKIP',
      'Content-Type': 'application/json',
      'X-TC-Action': 'AssumeRoleWithWebIdentity',
      'X-TC-Version': '2018-08-13',
      'X-TC-Region': region,
      'X-TC-Timestamp': String(Math.floor(Date.now() / 1000)),
    },
    body: JSON.stringify({
      WebIdentityToken: idToken,
      ProviderId: providerId,
      RoleArn: roleArn,
      RoleSessionName: `cli-release-${runId}-${attempt}`.slice(0, 64),
      DurationSeconds: 1800,
    }),
  });
  if (!stsRes.ok) {
    throw new Error(`Tencent STS AssumeRoleWithWebIdentity failed: HTTP ${stsRes.status}`);
  }
  const { Response: resp } = await stsRes.json();
  const creds = resp?.Credentials;
  if (!creds?.TmpSecretId || !creds?.TmpSecretKey || !creds?.Token) {
    throw new Error(`Tencent STS error: ${resp?.Error?.Code || 'invalid response'} (${resp?.RequestId || ''})`);
  }
  return {
    secretId: creds.TmpSecretId,
    secretKey: creds.TmpSecretKey,
    token: creds.Token,
    source: 'github-oidc',
  };
}

export async function loadTencentCredentials({
  env = process.env,
  home = homedir(),
  fetchImpl = globalThis.fetch,
} = {}) {
  const oidcCreds = await assumeTencentOidcCredentials({ env, fetchImpl });
  if (oidcCreds) {
    return oidcCreds;
  }

  const envId = (env.TENCENTCLOUD_SECRET_ID || '').trim();
  const envKey = (env.TENCENTCLOUD_SECRET_KEY || '').trim();
  if (envId && envKey) {
    return {
      secretId: envId,
      secretKey: envKey,
      token: (env.TENCENTCLOUD_TOKEN || '').trim(),
      source: 'env',
    };
  }

  const credPath = join(home, '.tccli', 'default.credential');
  if (existsSync(credPath)) {
    const parsed = JSON.parse(readFileSync(credPath, 'utf8'));
    const secretId = String(parsed.secretId || '').trim();
    const secretKey = String(parsed.secretKey || '').trim();
    if (secretId && secretKey) {
      return {
        secretId,
        secretKey,
        token: String(parsed.token || '').trim(),
        source: '~/.tccli/default.credential',
      };
    }
  }

  throw new Error(
    'Tencent Cloud credentials not found (configure GitHub OIDC TENCENT_STATICS_ROLE_ARN, TENCENTCLOUD_SECRET_ID/KEY, or ~/.tccli/default.credential)',
  );
}

export function buildUploadPlan({ tag, distDir, scriptsDir, objectPrefix = DEFAULT_OBJECT_PREFIX }) {
  const cleanTag = String(tag || '').trim();
  if (!/^v\d+\.\d+\.\d+(?:[-+][A-Za-z0-9._-]+)?$/.test(cleanTag)) {
    throw new Error(`Invalid release tag: "${cleanTag}" (expected vX.Y.Z)`);
  }
  const prefix = objectPrefix.replace(/^\/+|\/+$/g, '');
  const resolvedDist = resolve(distDir);
  const resolvedScripts = resolve(scriptsDir);

  if (!existsSync(resolvedDist)) {
    throw new Error(`Missing dist directory: ${resolvedDist}`);
  }

  const entries = readdirSync(resolvedDist).sort();
  const releaseFiles = entries.filter(
    (name) =>
      /^pinepix_.*\.(?:tar\.gz|zip)$/.test(name) ||
      name === 'checksums.txt' ||
      name === 'pinepix-skills.tar.gz',
  );
  if (!releaseFiles.includes('checksums.txt')) {
    throw new Error(`Missing checksums.txt in ${resolvedDist}`);
  }
  const requiredArchives = expectedArchiveNames(cleanTag);
  const missingArchives = requiredArchives.filter((name) => !releaseFiles.includes(name));
  if (missingArchives.length > 0) {
    throw new Error(`Missing required release archive(s) in ${resolvedDist}: ${missingArchives.join(', ')}`);
  }

  const checksumsBody = readFileSync(join(resolvedDist, 'checksums.txt'), 'utf8');
  const checksumMap = parseChecksumsFile(checksumsBody);

  const objects = [];
  for (const name of releaseFiles) {
    const body = readFileSync(join(resolvedDist, name));
    const actualSha = sha256Hex(body);
    if (/^pinepix_.*\.(?:tar\.gz|zip)$/.test(name)) {
      const expectedSha = checksumMap.get(name);
      if (!expectedSha) {
        throw new Error(`Missing SHA-256 entry for ${name} in checksums.txt`);
      }
      if (actualSha !== expectedSha) {
        throw new Error(`SHA-256 mismatch for ${name} (expected ${expectedSha}, got ${actualSha})`);
      }
    }
    const contentType = name.endsWith('.txt')
      ? 'text/plain; charset=utf-8'
      : name.endsWith('.zip')
        ? 'application/zip'
        : 'application/gzip';
    objects.push({
      key: `${prefix}/releases/${cleanTag}/${name}`,
      body,
      sha256: actualSha,
      contentType,
      cacheControl: 'public, max-age=31536000, immutable',
      mutable: false,
      verify: name === 'checksums.txt',
    });
  }

  for (const installer of [
    { file: 'install.sh', contentType: 'text/x-shellscript; charset=utf-8' },
    { file: 'install.ps1', contentType: 'text/plain; charset=utf-8' },
  ]) {
    const p = join(resolvedScripts, installer.file);
    if (!existsSync(p)) {
      throw new Error(`Missing installer script: ${p}`);
    }
    const body = readFileSync(p);
    objects.push({
      key: `${prefix}/${installer.file}`,
      body,
      sha256: sha256Hex(body),
      contentType: installer.contentType,
      cacheControl: 'public, max-age=300',
      mutable: true,
      verify: true,
    });
  }

  const latestBody = Buffer.from(`${cleanTag}\n`, 'utf8');
  objects.push({
    key: `${prefix}/latest.txt`,
    body: latestBody,
    sha256: sha256Hex(latestBody),
    contentType: 'text/plain; charset=utf-8',
    cacheControl: 'public, max-age=300',
    mutable: true,
    verify: true,
  });

  return objects;
}

export async function putCosObject({
  fetchImpl = globalThis.fetch,
  creds,
  cosHost,
  objectKey,
  body,
  contentType,
  cacheControl,
  sha256,
  nowEpochSec,
}) {
  const resolvedHost = resolveCosHost(cosHost);
  const pathname = objectKey.startsWith('/') ? objectKey : `/${objectKey}`;
  const auth = buildCosAuthorization({
    secretId: creds.secretId,
    secretKey: creds.secretKey,
    method: 'PUT',
    pathname,
    host: resolvedHost,
    nowEpochSec,
  });
  const headers = {
    Authorization: auth,
    'Content-Type': contentType,
    'Content-MD5': md5Base64(body),
    'Cache-Control': cacheControl,
    'x-cos-meta-sha256': sha256 || sha256Hex(body),
  };
  if (creds.token) {
    headers['x-cos-security-token'] = creds.token;
  }

  const res = await fetchImpl(`https://${resolvedHost}${pathname}`, {
    method: 'PUT',
    headers,
    body,
    signal: AbortSignal.timeout(120_000),
  });
  if (!res.ok) {
    const errText = await res.text().catch(() => '');
    throw new Error(`COS PUT ${pathname} failed (HTTP ${res.status}): ${errText.slice(0, 300)}`);
  }
  return { status: res.status, etag: res.headers.get('etag') || '' };
}

export async function purgeCdnUrls({
  fetchImpl = globalThis.fetch,
  creds,
  urls,
  timestampSec = Math.floor(Date.now() / 1000),
}) {
  if (!urls.length) return { taskId: '' };
  const host = 'cdn.tencentcloudapi.com';
  const payload = JSON.stringify({ Urls: urls });
  const auth = buildTc3Authorization({
    secretId: creds.secretId,
    secretKey: creds.secretKey,
    service: 'cdn',
    host,
    payload,
    timestampSec,
  });
  const headers = {
    Authorization: auth,
    'Content-Type': 'application/json; charset=utf-8',
    Host: host,
    'X-TC-Action': 'PurgeUrlsCache',
    'X-TC-Version': '2018-06-06',
    'X-TC-Timestamp': String(timestampSec),
  };
  if (creds.token) {
    headers['X-TC-Token'] = creds.token;
  }
  const res = await fetchImpl(`https://${host}/`, {
    method: 'POST',
    headers,
    body: payload,
    signal: AbortSignal.timeout(30_000),
  });
  if (!res.ok) {
    const errText = await res.text().catch(() => '');
    throw new Error(`CDN PurgeUrlsCache failed (HTTP ${res.status}): ${errText.slice(0, 300)}`);
  }
  const data = await res.json();
  if (data?.Response?.Error) {
    throw new Error(`CDN PurgeUrlsCache error: ${data.Response.Error.Code} - ${data.Response.Error.Message}`);
  }
  return { taskId: data?.Response?.TaskId || '' };
}

export async function verifyCdnObject({
  fetchImpl = globalThis.fetch,
  url,
  expectedSha256,
  attempts = 5,
  delayMs = 2000,
}) {
  let lastError = null;
  for (let i = 1; i <= attempts; i++) {
    try {
      const res = await fetchImpl(url, {
        method: 'GET',
        redirect: 'manual',
        signal: AbortSignal.timeout(30_000),
      });
      if (res.status !== 200) {
        throw new Error(`HTTP ${res.status}`);
      }
      const bytes = Buffer.from(await res.arrayBuffer());
      const actualSha = sha256Hex(bytes);
      if (actualSha !== expectedSha256) {
        throw new Error(`SHA-256 mismatch (expected ${expectedSha256}, got ${actualSha})`);
      }
      return;
    } catch (err) {
      lastError = err;
      if (i < attempts) {
        await sleep(delayMs * i);
      }
    }
  }
  throw new Error(`CDN verify failed for ${url}: ${lastError?.message || lastError}`);
}

export async function publishCliRelease({
  tag,
  distDir = 'dist',
  scriptsDir = 'scripts',
  cosHost,
  cdnOrigin = DEFAULT_CDN_ORIGIN,
  objectPrefix = DEFAULT_OBJECT_PREFIX,
  dryRun = false,
  skipPurge = false,
  skipVerify = false,
  creds,
  fetchImpl = globalThis.fetch,
  log = console.log,
}) {
  const objects = buildUploadPlan({ tag, distDir, scriptsDir, objectPrefix });
  const baseOrigin = cdnOrigin.replace(/\/+$/, '');
  if (dryRun) {
    for (const obj of objects) {
      log(`[dry-run] PUT ${obj.key} (${obj.body.length} bytes, ${obj.cacheControl})`);
    }
    return { uploaded: objects.length, purgedUrls: [] };
  }

  const resolvedCosHost = resolveCosHost(cosHost);
  const resolvedCreds = creds || (await loadTencentCredentials({ fetchImpl }));
  log(`Publishing ${objects.length} CLI release objects to ${resolvedCosHost} via ${resolvedCreds.source}...`);

  // Upload immutable release objects first, then mutable entrypoints (install scripts & latest.txt).
  const ordered = [...objects.filter((o) => !o.mutable), ...objects.filter((o) => o.mutable)];
  for (const obj of ordered) {
    log(`  PUT ${obj.key} (${obj.body.length} bytes)`);
    await putCosObject({
      fetchImpl,
      creds: resolvedCreds,
      cosHost: resolvedCosHost,
      objectKey: obj.key,
      body: obj.body,
      contentType: obj.contentType,
      cacheControl: obj.cacheControl,
      sha256: obj.sha256,
    });
  }

  const mutableUrls = ordered.filter((o) => o.mutable).map((o) => `${baseOrigin}/${o.key}`);
  if (!skipPurge && mutableUrls.length > 0) {
    log(`Purging CDN cache for ${mutableUrls.join(', ')}...`);
    const purgeRes = await purgeCdnUrls({ fetchImpl, creds: resolvedCreds, urls: mutableUrls });
    log(`CDN purge submitted (taskId=${purgeRes.taskId || 'n/a'}).`);
  }

  if (!skipVerify) {
    for (const obj of ordered.filter((o) => o.verify)) {
      const url = `${baseOrigin}/${obj.key}`;
      log(`Verifying CDN ${url}...`);
      await verifyCdnObject({ fetchImpl, url, expectedSha256: obj.sha256 });
    }
  }

  log(`Published Pine Pix CLI ${tag} to ${baseOrigin}/${objectPrefix}/`);
  return { uploaded: ordered.length, purgedUrls: mutableUrls };
}

function requireOptionValue(argv, index, flag) {
  const next = argv[index + 1];
  if (index + 1 >= argv.length || !next || next.startsWith('--')) {
    throw new Error(`Option ${flag} requires a value`);
  }
  return next;
}

export function parseArgs(argv, env = process.env) {
  const opts = {
    tag: env.GITHUB_REF_NAME || '',
    distDir: 'dist',
    scriptsDir: 'scripts',
    cosHost: env.TENCENT_COS_HOST || '',
    dryRun: false,
    skipPurge: false,
    skipVerify: false,
  };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    switch (arg) {
      case '--tag':
        opts.tag = requireOptionValue(argv, i, arg);
        i++;
        break;
      case '--dist':
        opts.distDir = requireOptionValue(argv, i, arg);
        i++;
        break;
      case '--scripts':
        opts.scriptsDir = requireOptionValue(argv, i, arg);
        i++;
        break;
      case '--cos-host':
        opts.cosHost = requireOptionValue(argv, i, arg);
        i++;
        break;
      case '--dry-run':
        opts.dryRun = true;
        break;
      case '--skip-purge':
        opts.skipPurge = true;
        break;
      case '--skip-verify':
        opts.skipVerify = true;
        break;
      default:
        throw new Error(`Unknown option: ${arg}`);
    }
  }
  return opts;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const opts = parseArgs(process.argv.slice(2));
  await publishCliRelease(opts);
}
