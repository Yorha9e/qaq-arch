#!/usr/bin/env node
import http from 'node:http';
import https from 'node:https';
import readline from 'node:readline';
import { pathToFileURL } from 'node:url';

export const SERVER_NAME = 'qaq-query';
export const SERVER_VERSION = '0.2.0';
export const SERVER_DESCRIPTION =
  'QAQ Query Plugin (dual-mode: qaq-arch native /v1/search + legacy /v1/retrieve).';

export const DEFAULT_CONFIG = Object.freeze({
  baseUrl: 'http://127.0.0.1:18080',
  token: 'dev-token',
  apiMode: 'auto',
  toolName: 'query',
  tenantId: 'internal',
  policyId: 'default',
  knowledgeProfileId: null,
  timeoutMs: 120000,
});

export const NATIVE_ENDPOINT = '/v1/search';
export const LEGACY_ENDPOINT = '/v1/retrieve';
export const DEFAULT_MAX_HITS = 6;
export const DEFAULT_TEXT_LIMIT = 1200;
export const DEFAULT_PROTOCOL_VERSION = '2024-11-05';
export const SUPPORTED_PROTOCOL_VERSIONS = Object.freeze([
  '2024-11-05',
  '2025-03-26',
  '2025-06-18',
]);

const CJK_WORD_PATTERN = /[a-z0-9]+|[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]+/gu;

const ARGUMENT_KEYS = new Set([
  'query',
  'project_id',
  'k',
  'raw',
  'tenant_id',
  'policy_id',
  'knowledge_profile_id',
]);

const STOP_WORDS = new Set([
  'what', 'when', 'where', 'which', 'who', 'why', 'how', 'the', 'and', 'for', 'are', 'was', 'were', 'with',
  'from', 'into', 'onto', 'that', 'this', 'these', 'those', 'after', 'before', 'afterward', 'should', 'would', 'could',
  'can', 'does', 'did', 'doing', 'have', 'has', 'had', 'not', 'but', 'all', 'any', 'each', 'other', 'than', 'then',
  'them', 'their', 'there', 'here', 'out', 'off', 'over', 'under', 'again', 'once', 'same', 'some', 'such', 'only',
]);

export class QueryPluginError extends Error {
  constructor(message, options = {}) {
    super(message, options.cause === undefined ? undefined : { cause: options.cause });
    this.name = 'QueryPluginError';
    this.code = options.code || 'QAQ_QUERY_ERROR';
    if (options.statusCode !== undefined) {
      this.statusCode = options.statusCode;
      this.status = options.statusCode;
      this.httpStatus = options.statusCode;
    }
    if (options.endpoint !== undefined) this.endpoint = options.endpoint;
    if (options.apiMode !== undefined) this.apiMode = options.apiMode;
    if (options.body !== undefined) this.body = options.body;
  }
}

function isRecord(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function clone(value) {
  return value === undefined ? undefined : structuredClone(value);
}

function deepFreeze(value) {
  if (value === null || typeof value !== 'object' || Object.isFrozen(value)) return value;
  for (const item of Object.values(value)) deepFreeze(item);
  return Object.freeze(value);
}

export const toolDefinition = deepFreeze({
  name: 'query',
  description:
    'Query QAQ knowledge through dual-mode: qaq-arch native /v1/search + legacy /v1/retrieve. Returns compact evidence hits by default; raw=true preserves backend fields and requests native raw candidates.',
  inputSchema: {
    type: 'object',
    properties: {
      query: { type: 'string', minLength: 1, maxLength: 8192, description: 'Natural-language query.' },
      project_id: { type: 'string', description: 'Optional project_id filter.' },
      k: { type: 'integer', minimum: 1, maximum: 50, default: 20, description: 'Number of hits to request.' },
      raw: { type: 'boolean', default: false, description: 'Preserve backend response fields and request native raw candidates.' },
      tenant_id: { type: 'string', minLength: 1, description: 'Optional tenant_id override for native /v1/search.' },
      policy_id: { type: 'string', minLength: 1, description: 'Optional policy_id override for native /v1/search.' },
      knowledge_profile_id: { type: 'string', minLength: 1, description: 'Optional knowledge profile override for native /v1/search.' },
    },
    required: ['query'],
    additionalProperties: false,
  },
});

export function normalizeToolName(value) {
  if (typeof value !== 'string') {
    throw new QueryPluginError('QAQ_TOOL_NAME must be a string', { code: 'QAQ_INVALID_CONFIG' });
  }
  const toolName = value.trim();
  if (!/^[a-z][a-z0-9_]*$/.test(toolName)) {
    throw new QueryPluginError('QAQ_TOOL_NAME must match ^[a-z][a-z0-9_]*$', {
      code: 'QAQ_INVALID_CONFIG',
    });
  }
  return toolName;
}

export function getToolDefinition(config = DEFAULT_CONFIG) {
  const toolName = typeof config === 'string'
    ? normalizeToolName(config)
    : normalizeConfig(config).toolName;
  const definition = clone(toolDefinition);
  definition.name = toolName;
  return definition;
}

export function normalizeBaseUrl(value) {
  if (typeof value !== 'string' || !value.trim()) {
    throw new QueryPluginError('QAQ_BASE_URL must be a non-empty absolute http(s) URL', {
      code: 'QAQ_INVALID_CONFIG',
    });
  }
  let parsed;
  try {
    parsed = new URL(value.trim());
  } catch (error) {
    throw new QueryPluginError(`invalid QAQ_BASE_URL: ${error.message}`, {
      code: 'QAQ_INVALID_CONFIG',
      cause: error,
    });
  }
  if ((parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || !parsed.hostname || parsed.username || parsed.password) {
    throw new QueryPluginError('QAQ_BASE_URL must be an absolute http(s) URL without user info', {
      code: 'QAQ_INVALID_CONFIG',
    });
  }
  if (parsed.search || parsed.hash) {
    throw new QueryPluginError('QAQ_BASE_URL must not contain a query string or fragment', {
      code: 'QAQ_INVALID_CONFIG',
    });
  }
  const pathname = parsed.pathname.replace(/\/+$/, '');
  return `${parsed.origin}${pathname}`;
}

function requiredConfigString(value, field, fallback) {
  const selected = value === undefined || value === null || value === '' ? fallback : value;
  if (typeof selected !== 'string' || !selected.trim()) {
    throw new QueryPluginError(`${field} must be a non-empty string`, { code: 'QAQ_INVALID_CONFIG' });
  }
  return selected.trim();
}

function optionalConfigString(value, field) {
  if (value === undefined || value === null || value === '') return null;
  if (typeof value !== 'string' || !value.trim()) {
    throw new QueryPluginError(`${field} must be a non-empty string when set`, { code: 'QAQ_INVALID_CONFIG' });
  }
  return value.trim();
}

function positiveIntegerConfig(value, field, fallback) {
  if (value === undefined || value === null || value === '') return fallback;
  let parsed = value;
  if (typeof parsed === 'string') {
    const text = parsed.trim();
    if (!/^[0-9]+$/.test(text)) {
      throw new QueryPluginError(`${field} must be a positive integer`, { code: 'QAQ_INVALID_CONFIG' });
    }
    parsed = Number(text);
  }
  if (!Number.isSafeInteger(parsed) || parsed <= 0) {
    throw new QueryPluginError(`${field} must be a positive integer`, { code: 'QAQ_INVALID_CONFIG' });
  }
  return parsed;
}

export function normalizeConfig(config = DEFAULT_CONFIG) {
  if (!isRecord(config)) {
    throw new QueryPluginError('plugin config must be an object', { code: 'QAQ_INVALID_CONFIG' });
  }
  const merged = { ...DEFAULT_CONFIG, ...config };
  const apiMode = requiredConfigString(merged.apiMode, 'QAQ_API_MODE', DEFAULT_CONFIG.apiMode).toLowerCase();
  if (!['auto', 'v1', 'legacy'].includes(apiMode)) {
    throw new QueryPluginError('QAQ_API_MODE must be one of: auto, v1, legacy', {
      code: 'QAQ_INVALID_CONFIG',
    });
  }
  if (typeof merged.token !== 'string') {
    throw new QueryPluginError('QAQ_TOKEN must be a string', { code: 'QAQ_INVALID_CONFIG' });
  }
  const timeoutMs = positiveIntegerConfig(merged.timeoutMs, 'QAQ_TIMEOUT_MS', DEFAULT_CONFIG.timeoutMs);
  return Object.freeze({
    baseUrl: normalizeBaseUrl(merged.baseUrl),
    token: merged.token,
    apiMode,
    toolName: normalizeToolName(merged.toolName === undefined ? DEFAULT_CONFIG.toolName : merged.toolName),
    tenantId: requiredConfigString(merged.tenantId, 'QAQ_TENANT_ID', DEFAULT_CONFIG.tenantId),
    policyId: requiredConfigString(merged.policyId, 'QAQ_POLICY_ID', DEFAULT_CONFIG.policyId),
    knowledgeProfileId: optionalConfigString(merged.knowledgeProfileId, 'QAQ_KNOWLEDGE_PROFILE_ID'),
    timeoutMs,
  });
}

export function loadConfig(env = process.env) {
  if (!isRecord(env)) {
    throw new QueryPluginError('environment must be an object', { code: 'QAQ_INVALID_CONFIG' });
  }
  return normalizeConfig({
    baseUrl: env.QAQ_BASE_URL || DEFAULT_CONFIG.baseUrl,
    token: env.QAQ_TOKEN || DEFAULT_CONFIG.token,
    apiMode: env.QAQ_API_MODE || DEFAULT_CONFIG.apiMode,
    toolName: env.QAQ_TOOL_NAME || DEFAULT_CONFIG.toolName,
    tenantId: env.QAQ_TENANT_ID || DEFAULT_CONFIG.tenantId,
    policyId: env.QAQ_POLICY_ID || DEFAULT_CONFIG.policyId,
    knowledgeProfileId: env.QAQ_KNOWLEDGE_PROFILE_ID || null,
    timeoutMs: env.QAQ_TIMEOUT_MS,
  });
}

export const resolveConfig = loadConfig;

function optionalArgumentString(args, key, { allowEmpty = false } = {}) {
  if (args[key] === undefined) return null;
  if (typeof args[key] !== 'string') {
    throw new QueryPluginError(`${key} must be a string`, { code: 'QAQ_INVALID_ARGUMENTS' });
  }
  const value = args[key].trim();
  if (!allowEmpty && !value) {
    throw new QueryPluginError(`${key} requires a non-empty string`, { code: 'QAQ_INVALID_ARGUMENTS' });
  }
  return value || null;
}

export function validateQueryArguments(args, config = DEFAULT_CONFIG) {
  const cfg = normalizeConfig(config);
  if (!isRecord(args)) {
    throw new QueryPluginError('query arguments must be an object', { code: 'QAQ_INVALID_ARGUMENTS' });
  }
  const prototype = Object.getPrototypeOf(args);
  if (prototype !== Object.prototype && prototype !== null) {
    throw new QueryPluginError('query arguments must be a plain object', { code: 'QAQ_INVALID_ARGUMENTS' });
  }
  for (const key of Object.keys(args)) {
    if (!ARGUMENT_KEYS.has(key)) {
      throw new QueryPluginError(`unexpected query argument: ${key}`, { code: 'QAQ_INVALID_ARGUMENTS' });
    }
  }
  if (typeof args.query !== 'string' || !args.query.trim()) {
    throw new QueryPluginError('query requires a non-empty string', { code: 'QAQ_INVALID_ARGUMENTS' });
  }
  const query = args.query.trim();
  if (query.length > 8192) {
    throw new QueryPluginError('query must be at most 8192 characters', { code: 'QAQ_INVALID_ARGUMENTS' });
  }

  let k = args.k === undefined ? 20 : args.k;
  if (!Number.isInteger(k)) {
    throw new QueryPluginError('k must be an integer', { code: 'QAQ_INVALID_ARGUMENTS' });
  }
  k = Math.min(50, Math.max(1, k));

  if (args.raw !== undefined && typeof args.raw !== 'boolean') {
    throw new QueryPluginError('raw must be a boolean', { code: 'QAQ_INVALID_ARGUMENTS' });
  }

  const projectId = optionalArgumentString(args, 'project_id', { allowEmpty: true });
  const tenantId = optionalArgumentString(args, 'tenant_id') || cfg.tenantId;
  const policyId = optionalArgumentString(args, 'policy_id') || cfg.policyId;
  const knowledgeProfileId = optionalArgumentString(args, 'knowledge_profile_id') || cfg.knowledgeProfileId;

  return Object.freeze({
    query,
    project_id: projectId,
    k,
    raw: args.raw === true,
    tenant_id: tenantId,
    policy_id: policyId,
    knowledge_profile_id: knowledgeProfileId,
  });
}

function nativeBodyFromNormalized(input) {
  const context = {
    tenant_id: input.tenant_id,
    project_id: input.project_id || '',
    policy_id: input.policy_id,
  };
  if (input.knowledge_profile_id) context.knowledge_profile_id = input.knowledge_profile_id;
  return {
    schema_version: '1',
    context,
    query_text: input.query,
    k: input.k,
    include_raw_candidates: input.raw,
  };
}

function legacyBodyFromNormalized(input) {
  return {
    query: input.query,
    filter: input.project_id ? { project_id: input.project_id } : {},
    k: input.k,
  };
}

export function buildNativeSearchBody(args, config = DEFAULT_CONFIG) {
  return nativeBodyFromNormalized(validateQueryArguments(args, config));
}

export function buildLegacyRetrieveBody(args, config = DEFAULT_CONFIG) {
  return legacyBodyFromNormalized(validateQueryArguments(args, config));
}

export const buildV1Body = buildNativeSearchBody;
export const buildRetrieveBody = buildLegacyRetrieveBody;

export function queryTerms(query) {
  const text = String(query || '').toLowerCase();
  const terms = [];
  const seen = new Set();
  for (const match of text.matchAll(CJK_WORD_PATTERN)) {
    const token = match[0];
    const characters = Array.from(token);
    const candidates = /^[a-z0-9]+$/.test(token)
      ? [token]
      : characters.slice(0, -1).map((character, index) => character + characters[index + 1]);
    for (const term of candidates) {
      if (/^[a-z0-9]+$/.test(term) && (term.length < 4 || STOP_WORDS.has(term))) continue;
      if (seen.has(term)) continue;
      seen.add(term);
      terms.push(term);
    }
  }
  return terms;
}

export function relevantExcerpt(text, query, limit = DEFAULT_TEXT_LIMIT) {
  if (typeof text !== 'string') throw new TypeError('text must be a string');
  if (!Number.isInteger(limit) || limit <= 0) throw new TypeError('limit must be a positive integer');
  if (text.length <= limit) {
    return { text, truncated: false, start: 0, end: text.length, strategy: 'full' };
  }

  const positions = [];
  const lower = text.toLowerCase();
  for (const term of queryTerms(query)) {
    let from = 0;
    while (from < text.length) {
      const index = lower.indexOf(term, from);
      if (index < 0) break;
      positions.push(index);
      from = index + term.length;
    }
  }

  if (positions.length === 0) {
    return {
      text: `${text.slice(0, limit)}\n[…truncated by qaq-query plugin…]`,
      truncated: true,
      start: 0,
      end: limit,
      strategy: 'head',
    };
  }

  positions.sort((a, b) => a - b);
  let bestStart = 0;
  let bestScore = -1;
  let left = 0;
  let right = 0;
  for (const position of positions) {
    const start = Math.max(0, position - Math.floor(limit / 3));
    const end = Math.min(text.length, start + limit);
    while (left < positions.length && positions[left] < start) left += 1;
    if (right < left) right = left;
    while (right < positions.length && positions[right] < end) right += 1;
    const score = right - left;
    if (score > bestScore) {
      bestScore = score;
      bestStart = start;
    }
  }

  const end = Math.min(text.length, bestStart + limit);
  const prefix = bestStart > 0 ? '[…before…]\n' : '';
  const suffix = end < text.length ? '\n[…after…]' : '';
  return {
    text: `${prefix}${text.slice(bestStart, end)}${suffix}`,
    truncated: true,
    start: bestStart,
    end,
    strategy: 'query_term_window',
  };
}

function validateCompactOptions(maxHits, textLimit) {
  if (!Number.isInteger(maxHits) || maxHits < 0) throw new TypeError('maxHits must be a non-negative integer');
  if (!Number.isInteger(textLimit) || textLimit <= 0) throw new TypeError('textLimit must be a positive integer');
}

function stringOrNull(value) {
  return typeof value === 'string' ? value : null;
}

function numberOrNull(value) {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function booleanOrNull(value) {
  return typeof value === 'boolean' ? value : null;
}

function stringList(value) {
  return Array.isArray(value) ? [...value] : [];
}

function hasOwnValue(record, key) {
  return Object.prototype.hasOwnProperty.call(record, key) && record[key] !== undefined;
}

function nativeContext(response, fallback = {}) {
  const source = isRecord(response) ? response : {};
  const bundle = isRecord(source.evidence_bundle) ? source.evidence_bundle : {};
  const context = isRecord(source.context) ? source.context : {};
  const pick = (key) => {
    if (hasOwnValue(bundle, key)) return clone(bundle[key]);
    if (hasOwnValue(context, key)) return clone(context[key]);
    return hasOwnValue(fallback, key) ? clone(fallback[key]) : null;
  };
  return {
    tenant_id: pick('tenant_id'),
    project_id: pick('project_id'),
    policy_id: pick('policy_id'),
    knowledge_profile_id: pick('knowledge_profile_id'),
    config_hash: pick('config_hash'),
  };
}

function mapNativeHit(representative, query, textLimit) {
  const hit = isRecord(representative) ? representative : {};
  const fullText = typeof hit.text === 'string' ? hit.text : '';
  const excerpt = relevantExcerpt(fullText, query, textLimit);
  return {
    evidence_id: stringOrNull(hit.evidence_id),
    chunk_id: stringOrNull(hit.chunk_id),
    entry_id: stringOrNull(hit.entry_id),
    source_ref: stringOrNull(hit.source_ref),
    tenant_id: stringOrNull(hit.tenant_id),
    project_id: stringOrNull(hit.project_id),
    scope: stringOrNull(hit.scope),
    status: stringOrNull(hit.status),
    source_type: stringOrNull(hit.source_type),
    anchor_state: stringOrNull(hit.anchor_state),
    version: numberOrNull(hit.version),
    qualified: booleanOrNull(hit.qualified),
    canonical_id: stringOrNull(hit.canonical_id),
    alias: booleanOrNull(hit.alias),
    conflict: booleanOrNull(hit.conflict),
    conflict_with: stringList(hit.conflict_with),
    date: stringOrNull(hit.date),
    folded_into: stringOrNull(hit.folded_into),
    document_id: stringOrNull(hit.document_id),
    current_document_version: numberOrNull(hit.current_document_version),
    supersedes_id: stringOrNull(hit.supersedes_id),
    rank: numberOrNull(hit.rank),
    text_sha256: stringOrNull(hit.text_sha256),
    fetch_handle: stringOrNull(hit.fetch_handle),
    matched_by: stringList(hit.matched_by),
    sim: numberOrNull(hit.sim),
    rrf: numberOrNull(hit.rrf),
    bm25: numberOrNull(hit.bm25),
    text: excerpt.text,
    text_truncated: hit.text_truncated === true || excerpt.truncated,
    text_chars: fullText.length,
    excerpt_start: excerpt.start,
    excerpt_end: excerpt.end,
    excerpt_strategy: excerpt.strategy,
  };
}

function nativeRepresentatives(response, bundle) {
  if (Array.isArray(response.representatives)) return response.representatives;
  if (Array.isArray(bundle.evidence)) return bundle.evidence;
  return [];
}

export function compactNativeResponse(response, query, maxHits = DEFAULT_MAX_HITS, textLimit = DEFAULT_TEXT_LIMIT) {
  validateCompactOptions(maxHits, textLimit);
  const source = isRecord(response) ? response : {};
  const bundle = isRecord(source.evidence_bundle) ? source.evidence_bundle : {};
  const context = isRecord(source.context) ? source.context : {};
  const allHits = nativeRepresentatives(source, bundle);
  const hits = allHits.slice(0, maxHits).map((hit) => mapNativeHit(hit, query, textLimit));
  return {
    hits,
    total_hits: allHits.length,
    returned_hits: hits.length,
    excerpt_strategy: 'query_term_window',
    pool_size: source.pool_size ?? bundle.pool_size ?? 0,
    folded: source.folded ?? bundle.folded ?? 0,
    context: nativeContext(source),
    index_version: source.index_version ?? bundle.index_version ?? null,
    policy_version: source.policy_version ?? bundle.policy_version ?? null,
    request_id: bundle.request_id ?? source.request_id ?? context.request_id ?? null,
    trace_id: bundle.trace_id ?? source.trace_id ?? context.trace_id ?? null,
    citations: clone(Array.isArray(bundle.citations) ? bundle.citations : Array.isArray(source.citations) ? source.citations : []),
    snapshot_fact_seq: source.snapshot_fact_seq ?? 0,
  };
}

function legacyEvidenceId(hit, meta) {
  for (const candidate of [hit.evidence_id, hit.evidenceId, meta.evidence_id, meta.evidenceId]) {
    if (typeof candidate === 'string' && candidate) return candidate;
  }
  return null;
}

function mapLegacyHit(hit, query, textLimit, response) {
  const source = isRecord(hit) ? hit : {};
  const meta = isRecord(source.meta) ? source.meta : {};
  const responseSource = isRecord(response) ? response : {};
  const fullText = typeof source.text === 'string' ? source.text : '';
  const excerpt = relevantExcerpt(fullText, query, textLimit);
  const mapped = {
    chunk_id: stringOrNull(source.chunk_id),
    entry_ids: stringList(source.entry_ids),
    source_ref: stringOrNull(meta.source_ref),
    tenant_id: stringOrNull(source.tenant_id ?? meta.tenant_id ?? responseSource.tenant_id),
    project_id: stringOrNull(meta.project_id),
    scope: stringOrNull(meta.scope),
    status: stringOrNull(meta.status),
    source_type: stringOrNull(meta.source_type),
    auth: numberOrNull(meta.auth ?? source.auth),
    anchor_state: stringOrNull(meta.anchor_state),
    conflict: booleanOrNull(meta.conflict),
    conflict_with: stringList(meta.conflict_with ?? source.conflict_with),
    alias: booleanOrNull(meta.alias ?? source.alias),
    canonical_id: stringOrNull(meta.canonical_id ?? source.canonical_id),
    date: stringOrNull(meta.date ?? source.date),
    version: numberOrNull(meta.version),
    qualified: booleanOrNull(meta.qualified),
    matched_by: stringList(meta.matched_by),
    sim: numberOrNull(source.sim),
    rrf: numberOrNull(meta.rrf),
    bm25: numberOrNull(meta.bm25),
    text: excerpt.text,
    text_truncated: excerpt.truncated,
    text_chars: fullText.length,
    excerpt_start: excerpt.start,
    excerpt_end: excerpt.end,
    excerpt_strategy: excerpt.strategy,
  };
  const evidenceId = legacyEvidenceId(source, meta);
  if (evidenceId) mapped.evidence_id = evidenceId;
  return mapped;
}

export function compactLegacyResponse(response, query, maxHits = DEFAULT_MAX_HITS, textLimit = DEFAULT_TEXT_LIMIT) {
  validateCompactOptions(maxHits, textLimit);
  const source = isRecord(response) ? response : {};
  const allHits = Array.isArray(source.hits) ? source.hits : [];
  const hits = allHits.slice(0, maxHits).map((hit) => mapLegacyHit(hit, query, textLimit, source));
  return {
    hits,
    total_hits: allHits.length,
    returned_hits: hits.length,
    excerpt_strategy: 'query_term_window',
    folded: source.folded ?? 0,
    pool_size: source.pool_size ?? 0,
    correlation_id: source.correlation_id,
  };
}

export const compactV1Response = compactNativeResponse;

export function compactResponse(response, query, options = {}, textLimit = DEFAULT_TEXT_LIMIT, mode = 'v1') {
  let maxHits = DEFAULT_MAX_HITS;
  let selectedMode = mode;
  let selectedTextLimit = textLimit;
  if (typeof options === 'number') {
    maxHits = options;
  } else if (typeof options === 'string') {
    selectedMode = options;
  } else if (isRecord(options)) {
    maxHits = options.maxHits ?? DEFAULT_MAX_HITS;
    selectedTextLimit = options.textLimit ?? DEFAULT_TEXT_LIMIT;
    selectedMode = options.mode ?? options.apiMode ?? 'v1';
  }
  return selectedMode === 'v1' || selectedMode === 'native'
    ? compactNativeResponse(response, query, maxHits, selectedTextLimit)
    : compactLegacyResponse(response, query, maxHits, selectedTextLimit);
}

export function postJSONRequest({ baseUrl, token, endpoint, body, timeoutMs = DEFAULT_CONFIG.timeoutMs }) {
  const base = normalizeBaseUrl(baseUrl);
  if (typeof endpoint !== 'string' || !endpoint.startsWith('/')) {
    throw new QueryPluginError('endpoint must be an absolute API path', { code: 'QAQ_INVALID_CONFIG' });
  }
  const url = new URL(`${base}${endpoint}`);
  const payload = Buffer.from(JSON.stringify(body), 'utf8');
  const headers = {
    accept: 'application/json',
    'content-type': 'application/json',
    'content-length': payload.length,
  };
  if (token) headers.authorization = `Bearer ${token}`;
  const transport = url.protocol === 'https:' ? https : http;

  return new Promise((resolve, reject) => {
    const request = transport.request(
      url,
      { method: 'POST', headers },
      (response) => {
        const chunks = [];
        response.on('data', (chunk) => chunks.push(chunk));
        response.on('error', (error) => {
          reject(new QueryPluginError(`QAQ response error: ${error.message}`, {
            code: 'QAQ_NETWORK_ERROR',
            endpoint,
            cause: error,
          }));
        });
        response.on('end', () => {
          const responseBody = Buffer.concat(chunks);
          resolve({
            statusCode: response.statusCode || 0,
            body: responseBody,
            text: responseBody.toString('utf8'),
            rawResponseBytes: responseBody.length,
          });
        });
      },
    );
    request.setTimeout(timeoutMs, () => {
      request.destroy(new QueryPluginError(`QAQ request timeout after ${timeoutMs}ms`, {
        code: 'QAQ_TIMEOUT',
        endpoint,
      }));
    });
    request.on('error', (error) => {
      reject(new QueryPluginError(`QAQ request failed: ${error.message}`, {
        code: error?.code === 'QAQ_TIMEOUT' ? 'QAQ_TIMEOUT' : 'QAQ_NETWORK_ERROR',
        endpoint,
        cause: error,
      }));
    });
    request.end(payload);
  });
}

function httpError(result, endpoint, apiMode) {
  return new QueryPluginError(`QAQ ${endpoint} HTTP ${result.statusCode}: ${result.text}`, {
    code: 'QAQ_HTTP_ERROR',
    statusCode: result.statusCode,
    endpoint,
    apiMode,
    body: result.text,
  });
}

function decodeJSON(result, endpoint, apiMode) {
  if (result.statusCode < 200 || result.statusCode >= 300) throw httpError(result, endpoint, apiMode);
  try {
    return JSON.parse(result.text);
  } catch (error) {
    throw new QueryPluginError(`QAQ returned invalid JSON: ${error.message}; body=${result.text}`, {
      code: 'QAQ_INVALID_JSON',
      statusCode: result.statusCode,
      endpoint,
      apiMode,
      body: result.text,
      cause: error,
    });
  }
}

function responseWithRawFields(rawResponse, compact, apiMode) {
  const raw = isRecord(rawResponse) ? clone(rawResponse) : { raw: clone(rawResponse) };
  if (apiMode === 'legacy' && Array.isArray(raw.hits)) {
    return { ...raw, ...compact, hits: raw.hits };
  }
  const merged = { ...raw, ...compact };
  if (apiMode === 'v1') {
    merged.context = isRecord(raw.context)
      ? { ...raw.context, ...compact.context }
      : compact.context;
  }
  return merged;
}

function requestSummary(input, apiMode, authoritativeContext) {
  if (apiMode === 'legacy') {
    return {
      query: input.query,
      project_id: input.project_id,
      tenant_id: null,
      policy_id: null,
      knowledge_profile_id: null,
      config_hash: null,
      context: null,
      k: input.k,
      raw: input.raw,
      scope_applied: false,
      scope_source: 'token_claims',
      scope_note: 'legacy scope is derived from token claims',
    };
  }
  return {
    query: input.query,
    project_id: authoritativeContext.project_id,
    tenant_id: authoritativeContext.tenant_id,
    policy_id: authoritativeContext.policy_id,
    knowledge_profile_id: authoritativeContext.knowledge_profile_id,
    config_hash: authoritativeContext.config_hash,
    context: clone(authoritativeContext),
    k: input.k,
    raw: input.raw,
    scope_applied: true,
    scope_source: 'native_context',
    scope_note: 'native scope is authoritative from evidence_bundle/context',
  };
}

export async function callTool(args, config) {
  const cfg = config === undefined ? loadConfig() : normalizeConfig(config);
  const input = validateQueryArguments(args, cfg);
  const requestedMode = cfg.apiMode;
  let apiMode = requestedMode === 'legacy' ? 'legacy' : 'v1';
  let endpoint = apiMode === 'v1' ? NATIVE_ENDPOINT : LEGACY_ENDPOINT;
  let body = apiMode === 'v1' ? nativeBodyFromNormalized(input) : legacyBodyFromNormalized(input);
  let result = await postJSONRequest({
    baseUrl: cfg.baseUrl,
    token: cfg.token,
    endpoint,
    body,
    timeoutMs: cfg.timeoutMs,
  });

  if (requestedMode === 'auto' && (result.statusCode === 404 || result.statusCode === 405)) {
    apiMode = 'legacy';
    endpoint = LEGACY_ENDPOINT;
    body = legacyBodyFromNormalized(input);
    result = await postJSONRequest({
      baseUrl: cfg.baseUrl,
      token: cfg.token,
      endpoint,
      body,
      timeoutMs: cfg.timeoutMs,
    });
  }

  const rawResponse = decodeJSON(result, endpoint, apiMode);
  const compact = apiMode === 'v1'
    ? compactNativeResponse(rawResponse, input.query)
    : compactLegacyResponse(rawResponse, input.query);
  const authoritativeContext = apiMode === 'v1'
    ? nativeContext(rawResponse, {
      tenant_id: input.tenant_id,
      project_id: input.project_id,
      policy_id: input.policy_id,
      knowledge_profile_id: input.knowledge_profile_id,
      config_hash: null,
    })
    : null;

  return {
    api_mode: apiMode,
    endpoint,
    tool: cfg.toolName,
    request: requestSummary(input, apiMode, authoritativeContext),
    http_status: result.statusCode,
    raw_response_bytes: result.rawResponseBytes,
    response: input.raw ? responseWithRawFields(rawResponse, compact, apiMode) : compact,
  };
}

function resultReply(id, result) {
  return { jsonrpc: '2.0', id: id ?? null, result };
}

function errorReply(id, code, message) {
  return { jsonrpc: '2.0', id: id ?? null, error: { code, message } };
}

function toolErrorResult(error) {
  const detail = {
    code: error?.code || 'QAQ_TOOL_ERROR',
    message: error?.message || String(error),
  };
  if (error?.statusCode !== undefined) detail.statusCode = error.statusCode;
  if (error?.endpoint !== undefined) detail.endpoint = error.endpoint;
  if (error?.apiMode !== undefined) detail.apiMode = error.apiMode;
  return {
    isError: true,
    content: [{ type: 'text', text: JSON.stringify({ error: detail }) }],
  };
}

export async function handleJsonRpcRequest(request, config) {
  if (!isRecord(request) || request.jsonrpc !== '2.0' || typeof request.method !== 'string') {
    return errorReply(request?.id, -32600, 'Invalid Request');
  }
  if (request.id === undefined) return null;

  try {
    const cfg = config === undefined ? loadConfig() : normalizeConfig(config);
    switch (request.method) {
      case 'initialize': {
        const requestedProtocol = request.params?.protocolVersion;
        return resultReply(request.id, {
          protocolVersion: SUPPORTED_PROTOCOL_VERSIONS.includes(requestedProtocol)
            ? requestedProtocol
            : DEFAULT_PROTOCOL_VERSION,
          capabilities: { tools: {} },
          serverInfo: {
            name: SERVER_NAME,
            version: SERVER_VERSION,
            description: SERVER_DESCRIPTION,
          },
        });
      }
      case 'ping':
        return resultReply(request.id, {});
      case 'tools/list':
        return resultReply(request.id, { tools: [getToolDefinition(cfg)] });
      case 'tools/call': {
        const name = request.params?.name;
        if (name !== cfg.toolName) {
          throw new QueryPluginError(`unknown tool: ${name}`, { code: 'QAQ_INVALID_ARGUMENTS' });
        }
        const args = request.params?.arguments === undefined ? {} : request.params.arguments;
        let result;
        try {
          result = await callTool(args, cfg);
        } catch (error) {
          if (error?.code === 'QAQ_INVALID_ARGUMENTS') throw error;
          return resultReply(request.id, toolErrorResult(error));
        }
        return resultReply(request.id, {
          content: [{ type: 'text', text: JSON.stringify(result) }],
        });
      }
      default:
        return errorReply(request.id, -32601, `Method not found: ${request.method}`);
    }
  } catch (error) {
    const code = error?.code === 'QAQ_INVALID_ARGUMENTS' ? -32602 : -32603;
    return errorReply(request.id, code, error?.message || String(error));
  }
}

export function createStdioServer({ input = process.stdin, output = process.stdout, config } = {}) {
  const readLine = readline.createInterface({ input, crlfDelay: Infinity });
  let queue = Promise.resolve();
  readLine.on('line', (line) => {
    queue = queue.then(async () => {
      const text = line.trim();
      if (!text) return;
      let request;
      try {
        request = JSON.parse(text);
      } catch (error) {
        output.write(`${JSON.stringify(errorReply(null, -32700, `Parse error: ${error.message}`))}\n`);
        return;
      }
      const reply = await handleJsonRpcRequest(request, config);
      if (reply) output.write(`${JSON.stringify(reply)}\n`);
    }).catch((error) => {
      output.write(`${JSON.stringify(errorReply(null, -32603, error?.message || String(error)))}\n`);
    });
  });
  return readLine;
}

export function main() {
  return createStdioServer();
}

const invokedDirectly = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href;
if (invokedDirectly) main();
