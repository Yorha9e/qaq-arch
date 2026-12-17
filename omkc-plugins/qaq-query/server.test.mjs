import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import http from 'node:http';
import readline from 'node:readline';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  DEFAULT_CONFIG,
  DEFAULT_MAX_HITS,
  DEFAULT_PROTOCOL_VERSION,
  DEFAULT_TEXT_LIMIT,
  LEGACY_ENDPOINT,
  NATIVE_ENDPOINT,
  SERVER_DESCRIPTION,
  SERVER_NAME,
  SERVER_VERSION,
  SUPPORTED_PROTOCOL_VERSIONS,
  buildLegacyRetrieveBody,
  buildNativeSearchBody,
  callTool,
  compactLegacyResponse,
  compactNativeResponse,
  compactResponse,
  getToolDefinition,
  handleJsonRpcRequest,
  loadConfig,
  normalizeBaseUrl,
  normalizeToolName,
  queryTerms,
  relevantExcerpt,
  validateQueryArguments,
} from './server.mjs';

function sendJSON(response, statusCode, value, { pretty = false } = {}) {
  const body = JSON.stringify(value, null, pretty ? 2 : 0);
  response.writeHead(statusCode, {
    'content-type': 'application/json',
    'content-length': Buffer.byteLength(body),
  });
  response.end(body);
}

async function startMock(handler) {
  const requests = [];
  const server = http.createServer((request, response) => {
    const chunks = [];
    request.on('data', (chunk) => chunks.push(chunk));
    request.on('end', () => {
      const rawBody = Buffer.concat(chunks);
      const text = rawBody.toString('utf8');
      let body = null;
      if (text) {
        try {
          body = JSON.parse(text);
        } catch {
          body = undefined;
        }
      }
      const captured = {
        method: request.method,
        path: request.url,
        headers: request.headers,
        rawBody,
        text,
        body,
      };
      requests.push(captured);
      try {
        handler(captured, response);
      } catch (error) {
        sendJSON(response, 500, { error: error?.message || String(error) });
      }
    });
  });
  await new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });
  const address = server.address();
  return {
    url: `http://127.0.0.1:${address.port}`,
    requests,
    async close() {
      await new Promise((resolve, reject) => {
        server.close((error) => error ? reject(error) : resolve());
      });
    },
  };
}

async function withMock(handler, run) {
  const mock = await startMock(handler);
  try {
    return await run(mock);
  } finally {
    await mock.close();
  }
}

function nativeFixture() {
  const longText = `${'prefix '.repeat(220)}needle evidence ${'suffix '.repeat(220)}`;
  const representatives = Array.from({ length: 8 }, (_, index) => ({
    evidence_id: `evidence-${index + 1}`,
    chunk_id: `chunk-${index + 1}`,
    entry_id: `entry-${index + 1}`,
    source_ref: `docs/doc-${index + 1}.md#section~${index}`,
    tenant_id: 'tenant-evidence',
    project_id: 'project-1',
    scope: 'project:project-1',
    status: 'active',
    source_type: index % 2 === 0 ? 'project_doc' : 'formal',
    anchor_state: index === 2 ? 'drifted' : 'resolved',
    version: index + 1,
    qualified: true,
    canonical_id: index === 0 ? 'canonical-1' : null,
    alias: index === 1,
    conflict: index === 2,
    conflict_with: index === 2 ? ['evidence-8'] : [],
    date: index === 0 ? '2026-01-02' : null,
    folded_into: index === 3 ? 'chunk-1' : null,
    document_id: index === 0 ? 'document-1' : null,
    current_document_version: index === 0 ? 3 : null,
    supersedes_id: index === 4 ? 'evidence-1' : null,
    rank: index + 1,
    text_sha256: `text-sha-${index + 1}`,
    fetch_handle: `fetch-${index + 1}`,
    matched_by: index % 2 === 0 ? ['dense', 'bm25'] : ['bm25'],
    sim: 0.9 - index / 100,
    rrf: 0.03 - index / 1000,
    bm25: 4.5 - index,
    text: index === 0 ? longText : `native text ${index + 1}`,
    text_truncated: index === 1,
  }));
  return {
    schema_version: '1',
    context: {
      tenant_id: 'tenant-override',
      project_id: 'project-1',
      policy_id: 'policy-override',
      knowledge_profile_id: 'profile-v1',
      config_hash: 'context-hash',
    },
    index_version: 'index-7',
    policy_version: 'policy-v3',
    snapshot_fact_seq: 42,
    pool_size: 19,
    folded: 11,
    raw_candidates: [{ chunk_id: 'raw-1', evidence_id: 'raw-evidence-1' }],
    representatives,
    evidence_bundle: {
      request_id: 'request-1',
      trace_id: 'trace-1',
      tenant_id: 'tenant-override',
      project_id: 'project-1',
      policy_id: 'policy-override',
      config_hash: 'bundle-hash',
      index_version: 'index-7',
      policy_version: 'policy-v3',
      citations: [{
        citation_id: 'citation-1',
        evidence_id: 'evidence-1',
        chunk_id: 'chunk-1',
        entry_id: 'entry-1',
        source_ref: 'docs/doc-1.md#section~0',
      }],
    },
  };
}

function legacyFixture() {
  const longText = `${'legacy prefix '.repeat(180)}needle legacy ${'legacy suffix '.repeat(180)}`;
  return {
    schema_version: '1',
    hits: Array.from({ length: 7 }, (_, index) => ({
      chunk_id: `legacy-chunk-${index + 1}`,
      entry_ids: [`legacy-entry-${index + 1}`],
      text: index === 0 ? longText : `legacy text ${index + 1}`,
      sim: 0.8 - index / 100,
      ...(index === 0 ? { evidence_id: 'legacy-evidence-1', tenant_id: 'legacy-tenant' } : {}),
      meta: {
        source_ref: `legacy/doc-${index + 1}.md#part~${index}`,
        project_id: index === 0 ? 'project-legacy' : '',
        scope: index === 0 ? 'project:project-legacy' : 'global',
        status: 'active',
        source_type: 'meeting',
        anchor_state: 'resolved',
        conflict: index === 2,
        version: index + 1,
        qualified: true,
        matched_by: ['dense'],
        rrf: 0.02,
        bm25: 3,
        ...(index === 0 ? {
          auth: 0.75,
          conflict_with: ['legacy-conflict-1'],
          alias: true,
          canonical_id: 'legacy-canonical-1',
          date: '2026-02-03',
        } : {}),
        ...(index === 1 ? { auth: 0, evidence_id: 'legacy-evidence-2' } : {}),
      },
    })),
    folded: 4,
    pool_size: 11,
    correlation_id: 'legacy-correlation-1',
  };
}

function configFor(mock, overrides = {}) {
  return {
    baseUrl: mock.url,
    token: 'test-token',
    apiMode: 'v1',
    toolName: 'query',
    tenantId: 'internal',
    policyId: 'default',
    knowledgeProfileId: null,
    timeoutMs: 5000,
    ...overrides,
  };
}

test('configuration defaults and overrides follow the 0.2.0 contract', () => {
  assert.deepEqual(loadConfig({}), DEFAULT_CONFIG);
  assert.deepEqual(loadConfig({
    QAQ_BASE_URL: 'http://example.test:19000/base/',
    QAQ_TOKEN: 'secret',
    QAQ_API_MODE: 'legacy',
    QAQ_TENANT_ID: 'tenant-a',
    QAQ_POLICY_ID: 'policy-a',
    QAQ_KNOWLEDGE_PROFILE_ID: 'profile-a',
  }), {
    baseUrl: 'http://example.test:19000/base',
    token: 'secret',
    apiMode: 'legacy',
    toolName: 'query',
    tenantId: 'tenant-a',
    policyId: 'policy-a',
    knowledgeProfileId: 'profile-a',
    timeoutMs: 120000,
  });
  assert.equal(normalizeBaseUrl('https://example.test/'), 'https://example.test');
  assert.equal(normalizeToolName('query_arch'), 'query_arch');
  assert.equal(loadConfig({ QAQ_TOOL_NAME: 'query_arch' }).toolName, 'query_arch');
  for (const value of ['Query', '1query', 'query-arch', 'query arch', 'query.arch']) {
    assert.throws(() => loadConfig({ QAQ_TOOL_NAME: value }), { code: 'QAQ_INVALID_CONFIG' });
  }
  assert.equal(loadConfig({ QAQ_TIMEOUT_MS: '250' }).timeoutMs, 250);
  assert.equal(loadConfig({ QAQ_TIMEOUT_MS: '' }).timeoutMs, DEFAULT_CONFIG.timeoutMs);
  for (const value of ['0', '-1', '1.5', 'abc', '9007199254740992']) {
    assert.throws(() => loadConfig({ QAQ_TIMEOUT_MS: value }), { code: 'QAQ_INVALID_CONFIG' });
  }
  assert.throws(() => loadConfig({ QAQ_API_MODE: 'other' }), { code: 'QAQ_INVALID_CONFIG' });
  assert.throws(() => loadConfig({ QAQ_BASE_URL: 'file:///tmp/qaq' }), { code: 'QAQ_INVALID_CONFIG' });
});

test('argument validation is strict, trims strings, and preserves the legacy k clamp', () => {
  const normalized = validateQueryArguments({
    query: '  find evidence  ',
    project_id: '  project-1  ',
    k: 0,
    raw: false,
    tenant_id: ' tenant-a ',
    policy_id: ' policy-a ',
    knowledge_profile_id: ' profile-a ',
  });
  assert.deepEqual(normalized, {
    query: 'find evidence',
    project_id: 'project-1',
    k: 1,
    raw: false,
    tenant_id: 'tenant-a',
    policy_id: 'policy-a',
    knowledge_profile_id: 'profile-a',
  });
  assert.equal(validateQueryArguments({ query: 'x', k: 999 }).k, 50);
  assert.equal(validateQueryArguments({ query: 'x' }).k, 20);
  assert.equal(validateQueryArguments({ query: 'x', project_id: '' }).project_id, null);

  const invalid = [
    null,
    [],
    'query',
    {},
    { query: '' },
    { query: '   ' },
    { query: 1 },
    { query: 'x', unexpected: true },
    { query: 'x', k: '2' },
    { query: 'x', k: 1.5 },
    { query: 'x', k: true },
    { query: 'x', raw: 'true' },
    { query: 'x', project_id: 1 },
    { query: 'x', tenant_id: '' },
    { query: 'x', policy_id: null },
    { query: 'x', knowledge_profile_id: 2 },
  ];
  for (const args of invalid) {
    assert.throws(() => validateQueryArguments(args), { code: 'QAQ_INVALID_ARGUMENTS' });
  }
});

test('pure request builders emit the native and legacy wire bodies', () => {
  const args = {
    query: '  rollout evidence  ',
    project_id: 'project-1',
    k: 7,
    raw: true,
    tenant_id: 'tenant-a',
    policy_id: 'policy-a',
    knowledge_profile_id: 'profile-a',
  };
  assert.deepEqual(buildNativeSearchBody(args), {
    schema_version: '1',
    context: {
      tenant_id: 'tenant-a',
      project_id: 'project-1',
      policy_id: 'policy-a',
      knowledge_profile_id: 'profile-a',
    },
    query_text: 'rollout evidence',
    k: 7,
    include_raw_candidates: true,
  });
  assert.deepEqual(buildLegacyRetrieveBody(args), {
    query: 'rollout evidence',
    filter: { project_id: 'project-1' },
    k: 7,
  });
  assert.deepEqual(buildNativeSearchBody({ query: 'x' }), {
    schema_version: '1',
    context: { tenant_id: 'internal', project_id: '', policy_id: 'default' },
    query_text: 'x',
    k: 20,
    include_raw_candidates: false,
  });
  assert.deepEqual(buildLegacyRetrieveBody({ query: 'x' }), {
    query: 'x',
    filter: {},
    k: 20,
  });
});

test('native v1 search maps representatives and retains evidence metadata', async () => {
  const fixture = nativeFixture();
  await withMock((request, response) => {
    assert.equal(request.path, NATIVE_ENDPOINT);
    sendJSON(response, 200, fixture, { pretty: true });
  }, async (mock) => {
    const result = await callTool({
      query: '  needle evidence  ',
      project_id: 'project-1',
      k: 8,
      tenant_id: 'tenant-override',
      policy_id: 'policy-override',
      knowledge_profile_id: 'profile-v1',
    }, configFor(mock));

    assert.deepEqual(Object.keys(result), [
      'api_mode',
      'endpoint',
      'tool',
      'request',
      'http_status',
      'raw_response_bytes',
      'response',
    ]);
    assert.equal(result.api_mode, 'v1');
    assert.equal(result.endpoint, NATIVE_ENDPOINT);
    assert.equal(result.tool, 'query');
    assert.equal(result.http_status, 200);
    assert.equal(result.raw_response_bytes, Buffer.byteLength(JSON.stringify(fixture, null, 2)));
    assert.deepEqual(mock.requests[0].body, {
      schema_version: '1',
      context: {
        tenant_id: 'tenant-override',
        project_id: 'project-1',
        policy_id: 'policy-override',
        knowledge_profile_id: 'profile-v1',
      },
      query_text: 'needle evidence',
      k: 8,
      include_raw_candidates: false,
    });
    assert.equal(mock.requests[0].headers.authorization, 'Bearer test-token');
    assert.deepEqual(result.request.context, {
      tenant_id: 'tenant-override',
      project_id: 'project-1',
      policy_id: 'policy-override',
      knowledge_profile_id: 'profile-v1',
      config_hash: 'bundle-hash',
    });
    assert.equal(result.request.tenant_id, 'tenant-override');
    assert.equal(result.request.project_id, 'project-1');
    assert.equal(result.request.policy_id, 'policy-override');
    assert.equal(result.request.knowledge_profile_id, 'profile-v1');
    assert.equal(result.request.config_hash, 'bundle-hash');
    assert.equal(result.request.scope_applied, true);
    assert.equal(result.request.scope_source, 'native_context');

    const compact = result.response;
    assert.equal(compact.total_hits, 8);
    assert.equal(compact.returned_hits, DEFAULT_MAX_HITS);
    assert.equal(compact.hits.length, 6);
    assert.equal(compact.excerpt_strategy, 'query_term_window');
    assert.equal(compact.pool_size, 19);
    assert.equal(compact.folded, 11);
    assert.equal(compact.index_version, 'index-7');
    assert.equal(compact.policy_version, 'policy-v3');
    assert.equal(compact.request_id, 'request-1');
    assert.equal(compact.trace_id, 'trace-1');
    assert.equal(compact.snapshot_fact_seq, 42);
    assert.deepEqual(compact.citations, fixture.evidence_bundle.citations);
    assert.deepEqual(compact.context, result.request.context);

    const first = compact.hits[0];
    assert.equal(first.evidence_id, 'evidence-1');
    assert.equal(first.chunk_id, 'chunk-1');
    assert.equal(first.entry_id, 'entry-1');
    assert.equal(first.source_ref, 'docs/doc-1.md#section~0');
    assert.equal(first.project_id, 'project-1');
    assert.equal(first.scope, 'project:project-1');
    assert.equal(first.status, 'active');
    assert.equal(first.source_type, 'project_doc');
    assert.equal(first.anchor_state, 'resolved');
    assert.equal(first.version, 1);
    assert.equal(first.qualified, true);
    assert.deepEqual(first.matched_by, ['dense', 'bm25']);
    assert.equal(first.sim, 0.9);
    assert.equal(first.rrf, 0.03);
    assert.equal(first.bm25, 4.5);
    assert.equal(first.text_truncated, true);
    assert.equal(first.text_chars, fixture.representatives[0].text.length);
    assert.equal(first.excerpt_strategy, 'query_term_window');
    assert.ok(first.excerpt_start > 0);
    assert.equal(first.excerpt_end - first.excerpt_start, DEFAULT_TEXT_LIMIT);
    assert.ok(first.text.includes('needle evidence'));
    assert.ok(first.text.startsWith('[…before…]\n'));
    assert.ok(first.text.endsWith('\n[…after…]'));
    assert.equal(compact.hits[1].text_truncated, true);
  });
});

test('native and legacy governance matrices compare every mapped field', () => {
  const native = nativeFixture();
  const nativeCompact = compactNativeResponse(native, 'needle');
  const nativeMatrix = [
    ['evidence_id', 'evidence-1'],
    ['chunk_id', 'chunk-1'],
    ['entry_id', 'entry-1'],
    ['source_ref', 'docs/doc-1.md#section~0'],
    ['tenant_id', 'tenant-evidence'],
    ['project_id', 'project-1'],
    ['scope', 'project:project-1'],
    ['status', 'active'],
    ['source_type', 'project_doc'],
    ['anchor_state', 'resolved'],
    ['version', 1],
    ['qualified', true],
    ['canonical_id', 'canonical-1'],
    ['alias', false],
    ['conflict', false],
    ['conflict_with', []],
    ['date', '2026-01-02'],
    ['folded_into', null],
    ['document_id', 'document-1'],
    ['current_document_version', 3],
    ['supersedes_id', null],
    ['rank', 1],
    ['text_sha256', 'text-sha-1'],
    ['fetch_handle', 'fetch-1'],
    ['matched_by', ['dense', 'bm25']],
    ['text_truncated', true],
    ['excerpt_strategy', 'query_term_window'],
  ];
  for (const [field, expected] of nativeMatrix) {
    assert.deepEqual(nativeCompact.hits[0][field], expected, `native governance field: ${field}`);
  }
  assert.equal(nativeCompact.hits[0].text_chars, native.representatives[0].text.length);
  assert.equal(nativeCompact.hits[0].excerpt_end - nativeCompact.hits[0].excerpt_start, DEFAULT_TEXT_LIMIT);

  const nativeMissing = compactNativeResponse({ representatives: [{ text: 'short' }] }, 'x').hits[0];
  const nativeMissingMatrix = [
    ['tenant_id', null],
    ['canonical_id', null],
    ['alias', null],
    ['conflict', null],
    ['conflict_with', []],
    ['date', null],
    ['folded_into', null],
    ['document_id', null],
    ['current_document_version', null],
    ['supersedes_id', null],
    ['rank', null],
    ['text_sha256', null],
    ['fetch_handle', null],
  ];
  for (const [field, expected] of nativeMissingMatrix) {
    assert.deepEqual(nativeMissing[field], expected, `native missing governance field: ${field}`);
  }

  const legacy = legacyFixture();
  const legacyCompact = compactLegacyResponse(legacy, 'needle legacy');
  const legacyMatrix = [
    ['evidence_id', 'legacy-evidence-1'],
    ['chunk_id', 'legacy-chunk-1'],
    ['entry_ids', ['legacy-entry-1']],
    ['source_ref', 'legacy/doc-1.md#part~0'],
    ['tenant_id', 'legacy-tenant'],
    ['project_id', 'project-legacy'],
    ['scope', 'project:project-legacy'],
    ['status', 'active'],
    ['source_type', 'meeting'],
    ['auth', 0.75],
    ['anchor_state', 'resolved'],
    ['conflict', false],
    ['conflict_with', ['legacy-conflict-1']],
    ['alias', true],
    ['canonical_id', 'legacy-canonical-1'],
    ['date', '2026-02-03'],
    ['version', 1],
    ['qualified', true],
    ['matched_by', ['dense']],
    ['text_truncated', true],
    ['excerpt_strategy', 'query_term_window'],
  ];
  for (const [field, expected] of legacyMatrix) {
    assert.deepEqual(legacyCompact.hits[0][field], expected, `legacy governance field: ${field}`);
  }

  const legacyMissing = compactLegacyResponse({ hits: [{}] }, 'x').hits[0];
  const legacyMissingMatrix = [
    ['tenant_id', null],
    ['auth', null],
    ['conflict_with', []],
    ['alias', null],
    ['canonical_id', null],
    ['date', null],
  ];
  for (const [field, expected] of legacyMissingMatrix) {
    assert.deepEqual(legacyMissing[field], expected, `legacy missing governance field: ${field}`);
  }
  assert.equal(
    compactLegacyResponse({ tenant_id: 'response-tenant', hits: [{}] }, 'x').hits[0].tenant_id,
    'response-tenant',
  );

  nativeCompact.hits[2].conflict_with.push('mutated');
  legacyCompact.hits[0].conflict_with.push('mutated');
  assert.deepEqual(native.representatives[2].conflict_with, ['evidence-8']);
  assert.deepEqual(legacy.hits[0].meta.conflict_with, ['legacy-conflict-1']);
});

test('native request and response context prefer backend authority over input', async () => {
  const fixture = nativeFixture();
  fixture.context = { knowledge_profile_id: 'authoritative-profile' };
  Object.assign(fixture.evidence_bundle, {
    tenant_id: 'authoritative-tenant',
    project_id: 'authoritative-project',
    policy_id: 'authoritative-policy',
    config_hash: 'authoritative-config-hash',
  });
  await withMock((request, response) => {
    sendJSON(response, 200, fixture);
  }, async (mock) => {
    const result = await callTool({
      query: 'needle',
      project_id: 'input-project',
      tenant_id: 'input-tenant',
      policy_id: 'input-policy',
      knowledge_profile_id: 'input-profile',
    }, configFor(mock));
    assert.deepEqual(mock.requests[0].body.context, {
      tenant_id: 'input-tenant',
      project_id: 'input-project',
      policy_id: 'input-policy',
      knowledge_profile_id: 'input-profile',
    });
    const expectedContext = {
      tenant_id: 'authoritative-tenant',
      project_id: 'authoritative-project',
      policy_id: 'authoritative-policy',
      knowledge_profile_id: 'authoritative-profile',
      config_hash: 'authoritative-config-hash',
    };
    assert.deepEqual(result.request.context, expectedContext);
    assert.deepEqual(result.response.context, expectedContext);
    assert.equal(result.request.tenant_id, expectedContext.tenant_id);
    assert.equal(result.request.project_id, expectedContext.project_id);
    assert.equal(result.request.policy_id, expectedContext.policy_id);
    assert.equal(result.request.knowledge_profile_id, expectedContext.knowledge_profile_id);
    assert.equal(result.request.config_hash, expectedContext.config_hash);
    assert.equal(result.request.scope_applied, true);
    assert.equal(result.request.scope_source, 'native_context');
  });
});

test('legacy retrieve keeps old hit fields and adds evidence_id when available', async () => {
  const fixture = legacyFixture();
  await withMock((request, response) => {
    assert.equal(request.path, LEGACY_ENDPOINT);
    sendJSON(response, 200, fixture);
  }, async (mock) => {
    const result = await callTool({ query: 'needle legacy', k: 7 }, configFor(mock, { apiMode: 'legacy' }));
    assert.equal(result.api_mode, 'legacy');
    assert.equal(result.endpoint, LEGACY_ENDPOINT);
    assert.deepEqual(mock.requests[0].body, { query: 'needle legacy', filter: {}, k: 7 });
    assert.equal(mock.requests.length, 1);
    assert.equal(result.request.tenant_id, null);
    assert.equal(result.request.policy_id, null);
    assert.equal(result.request.knowledge_profile_id, null);
    assert.equal(result.request.config_hash, null);
    assert.equal(result.request.context, null);
    assert.equal(result.request.scope_applied, false);
    assert.equal(result.request.scope_source, 'token_claims');
    assert.match(result.request.scope_note, /token claims/);

    const compact = result.response;
    assert.equal(compact.total_hits, 7);
    assert.equal(compact.returned_hits, 6);
    assert.equal(compact.pool_size, 11);
    assert.equal(compact.folded, 4);
    assert.equal(compact.correlation_id, 'legacy-correlation-1');
    const first = compact.hits[0];
    assert.equal(first.evidence_id, 'legacy-evidence-1');
    assert.equal(first.chunk_id, 'legacy-chunk-1');
    assert.deepEqual(first.entry_ids, ['legacy-entry-1']);
    assert.equal(first.source_ref, 'legacy/doc-1.md#part~0');
    assert.equal(first.tenant_id, 'legacy-tenant');
    assert.equal(first.project_id, 'project-legacy');
    assert.equal(first.scope, 'project:project-legacy');
    assert.equal(first.status, 'active');
    assert.equal(first.source_type, 'meeting');
    assert.equal(first.auth, 0.75);
    assert.equal(first.anchor_state, 'resolved');
    assert.equal(first.conflict, false);
    assert.deepEqual(first.conflict_with, ['legacy-conflict-1']);
    assert.equal(first.alias, true);
    assert.equal(first.canonical_id, 'legacy-canonical-1');
    assert.equal(first.date, '2026-02-03');
    assert.equal(first.version, 1);
    assert.equal(first.qualified, true);
    assert.deepEqual(first.matched_by, ['dense']);
    assert.equal(first.sim, 0.8);
    assert.equal(first.rrf, 0.02);
    assert.equal(first.bm25, 3);
    assert.equal(first.text_truncated, true);
    assert.equal(first.excerpt_end - first.excerpt_start, DEFAULT_TEXT_LIMIT);
    assert.ok(first.text.includes('needle legacy'));
    assert.equal(compact.hits[1].evidence_id, 'legacy-evidence-2');
    assert.equal(compact.hits[1].auth, 0);
    assert.equal('evidence_id' in compact.hits[2], false);
    assert.equal(compact.hits[2].tenant_id, null);
    assert.equal(compact.hits[2].auth, null);
    assert.deepEqual(compact.hits[2].conflict_with, []);
    assert.equal(compact.hits[2].alias, null);
    assert.equal(compact.hits[2].canonical_id, null);
    assert.equal(compact.hits[2].date, null);
  });
});

test('auto mode uses v1 first and falls back on 404 or 405', async () => {
  for (const statusCode of [404, 405]) {
    await withMock((request, response) => {
      if (request.path === NATIVE_ENDPOINT) {
        sendJSON(response, statusCode, { error: 'native unavailable' });
      } else if (request.path === LEGACY_ENDPOINT) {
        sendJSON(response, 200, legacyFixture());
      } else {
        sendJSON(response, 500, { error: 'unexpected path' });
      }
    }, async (mock) => {
      const result = await callTool({ query: 'needle legacy', project_id: 'project-legacy' }, configFor(mock, { apiMode: 'auto' }));
      assert.deepEqual(mock.requests.map((request) => request.path), [NATIVE_ENDPOINT, LEGACY_ENDPOINT]);
      assert.deepEqual(mock.requests[0].body.context, {
        tenant_id: 'internal',
        project_id: 'project-legacy',
        policy_id: 'default',
      });
      assert.deepEqual(mock.requests[1].body, {
        query: 'needle legacy',
        filter: { project_id: 'project-legacy' },
        k: 20,
      });
      assert.equal(result.api_mode, 'legacy');
      assert.equal(result.endpoint, LEGACY_ENDPOINT);
      assert.equal(result.http_status, 200);
      assert.equal(result.request.tenant_id, null);
      assert.equal(result.request.policy_id, null);
      assert.equal(result.request.knowledge_profile_id, null);
      assert.equal(result.request.scope_applied, false);
      assert.equal(result.request.scope_source, 'token_claims');
      assert.match(result.request.scope_note, /token claims/);
    });
  }
});

test('auto mode does not silently fall back for authoritative HTTP errors', async () => {
  for (const statusCode of [400, 401, 403, 500, 503]) {
    await withMock((request, response) => {
      assert.equal(request.path, NATIVE_ENDPOINT);
      sendJSON(response, statusCode, { error: `status-${statusCode}` });
    }, async (mock) => {
      await assert.rejects(
        callTool({ query: 'needle' }, configFor(mock, { apiMode: 'auto' })),
        (error) => {
          assert.equal(error.code, 'QAQ_HTTP_ERROR');
          assert.equal(error.statusCode, statusCode);
          assert.equal(error.apiMode, 'v1');
          assert.equal(error.endpoint, NATIVE_ENDPOINT);
          return true;
        },
      );
      assert.equal(mock.requests.length, 1);
    });
  }
});

test('explicit v1 mode never falls back, while auto v1 success never calls legacy', async () => {
  await withMock((request, response) => {
    assert.equal(request.path, NATIVE_ENDPOINT);
    sendJSON(response, 404, { error: 'missing' });
  }, async (mock) => {
    await assert.rejects(callTool({ query: 'x' }, configFor(mock, { apiMode: 'v1' })), { statusCode: 404 });
    assert.equal(mock.requests.length, 1);
  });

  await withMock((request, response) => {
    assert.equal(request.path, NATIVE_ENDPOINT);
    sendJSON(response, 200, nativeFixture());
  }, async (mock) => {
    const result = await callTool({ query: 'needle' }, configFor(mock, { apiMode: 'auto' }));
    assert.equal(result.api_mode, 'v1');
    assert.equal(mock.requests.length, 1);
  });
});

test('raw mode requests native raw candidates and preserves backend fields plus compact summaries', async () => {
  const fixture = nativeFixture();
  await withMock((request, response) => {
    sendJSON(response, 200, fixture);
  }, async (mock) => {
    const result = await callTool({ query: 'needle', raw: true, k: 8 }, configFor(mock));
    assert.equal(mock.requests[0].body.include_raw_candidates, true);
    assert.deepEqual(result.response.raw_candidates, fixture.raw_candidates);
    assert.deepEqual(result.response.representatives, fixture.representatives);
    assert.equal(result.response.hits.length, 6);
    assert.equal(result.response.total_hits, 8);
    assert.equal(result.response.returned_hits, 6);
    assert.equal(result.response.index_version, 'index-7');
    assert.equal(result.response.context.tenant_id, 'tenant-override');
    assert.equal(result.response.context.config_hash, 'bundle-hash');
  });

  const legacy = legacyFixture();
  await withMock((request, response) => {
    sendJSON(response, 200, legacy);
  }, async (mock) => {
    const result = await callTool({ query: 'needle legacy', raw: true, k: 7 }, configFor(mock, { apiMode: 'legacy' }));
    assert.deepEqual(result.response.hits, legacy.hits);
    assert.equal(result.response.total_hits, 7);
    assert.equal(result.response.returned_hits, 6);
    assert.equal(result.response.correlation_id, 'legacy-correlation-1');
  });
});

test('invalid arguments fail before any HTTP request and invalid JSON is authoritative', async () => {
  await withMock((request, response) => {
    sendJSON(response, 200, nativeFixture());
  }, async (mock) => {
    await assert.rejects(callTool({ query: '' }, configFor(mock)), { code: 'QAQ_INVALID_ARGUMENTS' });
    await assert.rejects(callTool({ query: 'x', raw: 'yes' }, configFor(mock)), { code: 'QAQ_INVALID_ARGUMENTS' });
    assert.equal(mock.requests.length, 0);
  });

  await withMock((request, response) => {
    response.writeHead(200, { 'content-type': 'application/json' });
    response.end('{not-json');
  }, async (mock) => {
    await assert.rejects(callTool({ query: 'x' }, configFor(mock, { apiMode: 'auto' })), (error) => {
      assert.equal(error.code, 'QAQ_INVALID_JSON');
      assert.equal(error.statusCode, 200);
      return true;
    });
    assert.equal(mock.requests.length, 1);
  });
});

test('query-term excerpts are deterministic, compact, and preserve source offsets', () => {
  assert.deepEqual(queryTerms('The alpha alpha and beta'), ['alpha', 'beta']);
  assert.deepEqual(queryTerms('政策发布'), ['政策', '策发', '发布']);
  assert.deepEqual(queryTerms('政策发布 alpha'), ['政策', '策发', '发布', 'alpha']);
  assert.deepEqual(relevantExcerpt('short text', 'short'), {
    text: 'short text',
    truncated: false,
    start: 0,
    end: 10,
    strategy: 'full',
  });

  const head = relevantExcerpt('x'.repeat(1300), '没有匹配词');
  assert.equal(head.strategy, 'head');
  assert.equal(head.start, 0);
  assert.equal(head.end, 1200);
  assert.ok(head.text.includes('[…truncated by qaq-query plugin…]'));

  const text = `${'a'.repeat(5000)}needle${'b'.repeat(5000)}`;
  const window = relevantExcerpt(text, 'needle');
  assert.equal(window.strategy, 'query_term_window');
  assert.equal(window.start, 4600);
  assert.equal(window.end, 5800);
  assert.equal(text.slice(window.start, window.end), 'a'.repeat(400) + 'needle' + 'b'.repeat(794));
  assert.ok(window.text.includes('needle'));

  const large = `${'alpha '.repeat(5000)}needle${' beta'.repeat(5000)}`;
  const largeWindow = relevantExcerpt(large, 'needle');
  assert.equal(largeWindow.end - largeWindow.start, 1200);
  assert.ok(largeWindow.text.includes('needle'));

  const chineseText = `${'甲'.repeat(5000)}政策发布${'乙'.repeat(5000)}`;
  const chineseWindow = relevantExcerpt(chineseText, '政策发布');
  assert.equal(chineseWindow.strategy, 'query_term_window');
  assert.equal(chineseWindow.end - chineseWindow.start, 1200);
  assert.ok(chineseWindow.text.includes('政策发布'));
});

test('compact functions are detached from inputs and honor first-appearance hit order', () => {
  const native = nativeFixture();
  const original = structuredClone(native);
  const compact = compactNativeResponse(native, 'needle', 6, 1200);
  assert.deepEqual(native, original);
  assert.deepEqual(compact.hits.map((hit) => hit.chunk_id), [
    'chunk-1', 'chunk-2', 'chunk-3', 'chunk-4', 'chunk-5', 'chunk-6',
  ]);
  compact.hits[0].matched_by.push('mutated');
  compact.citations[0].citation_id = 'mutated';
  assert.deepEqual(native, original);

  const genericNative = compactResponse(native, 'needle');
  assert.deepEqual(genericNative.context, compact.context);
  assert.deepEqual(genericNative.hits.map((hit) => hit.chunk_id), compact.hits.map((hit) => hit.chunk_id));

  const legacy = legacyFixture();
  const legacyOriginal = structuredClone(legacy);
  const legacyCompact = compactLegacyResponse(legacy, 'needle legacy');
  assert.deepEqual(legacy, legacyOriginal);
  legacyCompact.hits[0].entry_ids.push('mutated');
  assert.deepEqual(legacy, legacyOriginal);
  assert.equal(compactResponse(legacy, 'needle legacy', { mode: 'legacy' }).hits[0].chunk_id, 'legacy-chunk-1');
});

for (const configuredToolName of [null, 'query_arch']) {
  const expectedToolName = configuredToolName || 'query';
  test(`MCP stdio server advertises 0.2.0 and serves ${expectedToolName}`, { timeout: 15000 }, async () => {
    const fixture = nativeFixture();
    await withMock((request, response) => {
      sendJSON(response, 200, fixture);
    }, async (mock) => {
      const serverPath = fileURLToPath(new URL('./server.mjs', import.meta.url));
      const child = spawn(process.execPath, [serverPath], {
        env: {
          ...process.env,
          QAQ_BASE_URL: mock.url,
          QAQ_TOKEN: 'stdio-token',
          QAQ_API_MODE: 'v1',
          QAQ_TOOL_NAME: configuredToolName || '',
          QAQ_TENANT_ID: 'internal',
          QAQ_POLICY_ID: 'default',
          QAQ_KNOWLEDGE_PROFILE_ID: '',
        },
        stdio: ['pipe', 'pipe', 'pipe'],
      });
      const lines = readline.createInterface({ input: child.stdout });
      const iterator = lines[Symbol.asyncIterator]();
      let stderr = '';
      child.stderr.on('data', (chunk) => { stderr += chunk.toString(); });
      try {
        child.stdin.write(`${JSON.stringify({
          jsonrpc: '2.0',
          id: 1,
          method: 'initialize',
          params: { protocolVersion: '2024-11-05' },
        })}\n`);
        child.stdin.write(`${JSON.stringify({ jsonrpc: '2.0', id: 2, method: 'tools/list' })}\n`);
        child.stdin.write(`${JSON.stringify({
          jsonrpc: '2.0',
          id: 3,
          method: 'tools/call',
          params: { name: expectedToolName, arguments: { query: 'needle' } },
        })}\n`);

        const replies = [];
        for (let index = 0; index < 3; index += 1) {
          const next = await iterator.next();
          assert.equal(next.done, false, `server closed early: ${stderr}`);
          replies.push(JSON.parse(next.value));
        }
        assert.equal(replies[0].result.serverInfo.name, SERVER_NAME);
        assert.equal(replies[0].result.serverInfo.version, SERVER_VERSION);
        assert.equal(replies[0].result.serverInfo.description, SERVER_DESCRIPTION);
        assert.match(replies[0].result.serverInfo.description, /dual-mode: qaq-arch native \/v1\/search \+ legacy \/v1\/retrieve/);
        const definition = replies[1].result.tools[0];
        assert.equal(definition.name, expectedToolName);
        assert.deepEqual(definition.inputSchema.required, ['query']);
        for (const key of ['query', 'project_id', 'k', 'raw', 'tenant_id', 'policy_id', 'knowledge_profile_id']) {
          assert.ok(definition.inputSchema.properties[key]);
        }
        const toolResult = JSON.parse(replies[2].result.content[0].text);
        assert.equal(toolResult.api_mode, 'v1');
        assert.equal(toolResult.tool, expectedToolName);
        assert.equal(toolResult.response.hits.length, 6);
      } finally {
        lines.close();
        child.stdin.end();
        child.kill();
      }
    });
  });
}

test('configured tool name is enforced by tools/list and tools/call', async () => {
  await withMock((request, response) => {
    sendJSON(response, 200, nativeFixture());
  }, async (mock) => {
    const config = configFor(mock, { toolName: 'query_arch' });
    const listed = await handleJsonRpcRequest({ jsonrpc: '2.0', id: 1, method: 'tools/list' }, config);
    assert.equal(listed.result.tools[0].name, 'query_arch');

    const wrongName = await handleJsonRpcRequest({
      jsonrpc: '2.0',
      id: 2,
      method: 'tools/call',
      params: { name: 'query', arguments: { query: 'needle' } },
    }, config);
    assert.equal(wrongName.error.code, -32602);
    assert.equal(mock.requests.length, 0);

    const configuredName = await handleJsonRpcRequest({
      jsonrpc: '2.0',
      id: 3,
      method: 'tools/call',
      params: { name: 'query_arch', arguments: { query: 'needle' } },
    }, config);
    assert.equal(configuredName.error, undefined);
    assert.equal(JSON.parse(configuredName.result.content[0].text).tool, 'query_arch');
    assert.equal(mock.requests.length, 1);
  });
});

test('initialize echoes only supported protocol versions', async () => {
  for (const protocolVersion of SUPPORTED_PROTOCOL_VERSIONS) {
    const reply = await handleJsonRpcRequest({
      jsonrpc: '2.0',
      id: 1,
      method: 'initialize',
      params: { protocolVersion },
    });
    assert.equal(reply.result.protocolVersion, protocolVersion);
  }
  for (const protocolVersion of [undefined, '', '2099-01-01', 123]) {
    const reply = await handleJsonRpcRequest({
      jsonrpc: '2.0',
      id: 1,
      method: 'initialize',
      params: { protocolVersion },
    });
    assert.equal(reply.result.protocolVersion, DEFAULT_PROTOCOL_VERSION);
  }
});

test('MCP tool execution errors use isError results while parameter errors use -32602', { timeout: 10000 }, async () => {
  const request = {
    jsonrpc: '2.0',
    id: 1,
    method: 'tools/call',
    params: { name: 'query', arguments: { query: 'needle' } },
  };

  await withMock((incoming, response) => {
    sendJSON(response, 500, { error: 'backend failed' });
  }, async (mock) => {
    const reply = await handleJsonRpcRequest(request, configFor(mock));
    assert.equal(reply.error, undefined);
    assert.equal(reply.result.isError, true);
    const detail = JSON.parse(reply.result.content[0].text).error;
    assert.equal(detail.code, 'QAQ_HTTP_ERROR');
    assert.equal(detail.statusCode, 500);
  });

  const closedMock = await startMock(() => {});
  await closedMock.close();
  const networkReply = await handleJsonRpcRequest(request, configFor(closedMock, { timeoutMs: 100 }));
  assert.equal(networkReply.error, undefined);
  assert.equal(networkReply.result.isError, true);
  assert.equal(JSON.parse(networkReply.result.content[0].text).error.code, 'QAQ_NETWORK_ERROR');

  await withMock(() => {}, async (mock) => {
    const timeoutReply = await handleJsonRpcRequest(request, configFor(mock, { timeoutMs: 25 }));
    assert.equal(timeoutReply.error, undefined);
    assert.equal(timeoutReply.result.isError, true);
    assert.equal(JSON.parse(timeoutReply.result.content[0].text).error.code, 'QAQ_TIMEOUT');
  });

  const parameterReply = await handleJsonRpcRequest({
    jsonrpc: '2.0',
    id: 2,
    method: 'tools/call',
    params: { name: 'query', arguments: { query: '' } },
  });
  assert.equal(parameterReply.error.code, -32602);
  assert.equal(parameterReply.result, undefined);
});

test('JSON-RPC validation, manifest defaults, and exported tool definition stay consistent', async () => {
  assert.equal((await handleJsonRpcRequest(null)).error.code, -32600);
  assert.equal(await handleJsonRpcRequest({ jsonrpc: '2.0', method: 'ping' }), null);
  assert.equal((await handleJsonRpcRequest({ jsonrpc: '2.0', id: 1, method: 'missing' })).error.code, -32601);
  assert.equal((await handleJsonRpcRequest({
    jsonrpc: '2.0',
    id: 2,
    method: 'tools/call',
    params: { name: 'other', arguments: {} },
  })).error.code, -32602);

  const definition = getToolDefinition();
  assert.equal(definition.name, 'query');
  assert.equal(getToolDefinition('query_arch').name, 'query_arch');
  assert.equal(getToolDefinition({ toolName: 'query_arch' }).name, 'query_arch');
  assert.equal(getToolDefinition(loadConfig({ QAQ_TOOL_NAME: 'query_arch' })).name, 'query_arch');
  assert.throws(() => getToolDefinition('query-arch'), { code: 'QAQ_INVALID_CONFIG' });
  definition.inputSchema.properties.query.description = 'mutated';
  assert.notEqual(getToolDefinition().inputSchema.properties.query.description, 'mutated');

  const manifestPath = fileURLToPath(new URL('./kimi.plugin.json', import.meta.url));
  const manifest = JSON.parse(await readFile(manifestPath, 'utf8'));
  assert.ok(['qaq-query', 'qaq-query-arch'].includes(manifest.name));
  assert.equal(manifest.version, '0.2.0');
  assert.match(manifest.description, /dual-mode: qaq-arch native \/v1\/search \+ legacy \/v1\/retrieve/);
  const server = manifest.mcpServers[manifest.name];
  assert.ok(server);
  assert.equal(server.env.QAQ_BASE_URL, 'http://127.0.0.1:18080');
  assert.equal(server.env.QAQ_TOKEN, 'dev-token');
  assert.equal(server.env.QAQ_API_MODE, 'auto');
  assert.equal(server.env.QAQ_TOOL_NAME, manifest.name === 'qaq-query-arch' ? 'query_arch' : 'query');
  assert.equal(server.env.QAQ_TENANT_ID, 'internal');
  assert.equal(server.env.QAQ_POLICY_ID, 'default');
  assert.equal(server.env.QAQ_TIMEOUT_MS, '120000');
});
