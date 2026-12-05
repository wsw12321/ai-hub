import {afterEach, describe, expect, test} from 'bun:test';
import { APIError, api, credentialMessage,accountIdentity, authorizationURL, callbackFields, importFields, setVerifier} from '../src/api';
import { fromBase64URL, toBase64URL } from '../src/verify';

describe('Anthropic account credential boundary', () => {
  test('accepts only the exact HTTPS authorization host', () => {
    expect(authorizationURL('https://claude.ai/oauth/authorize?state=test', 'anthropic')).toBe('https://claude.ai/oauth/authorize?state=test');
    for (const url of ['http://claude.ai/oauth', 'https://claude.ai.attacker.test/oauth', 'https://user:secret@claude.ai/oauth', 'https://claude.ai:8443/oauth', 'https://accounts.google.com/oauth']) {
      expect(() => authorizationURL(url, 'anthropic')).toThrow();
    }
  });
  test('extracts only required tokens from Claude Code credentials', () => {
    expect(importFields(JSON.stringify({claudeAiOauth: {refreshToken: 'synthetic-refresh', accessToken: 'synthetic-access', subscriptionType: 'forged', organizationUuid: 'forged', scopes: ['ignored']}, arbitrary: 'ignored'}), 'anthropic')).toEqual({refresh_token: 'synthetic-refresh', access_token: 'synthetic-access'});
    expect(importFields(JSON.stringify({refresh_token: 'synthetic-refresh', access_token: 'synthetic-access', id_token: 'ignored', account_uuid: 'ignored'}), 'anthropic')).toEqual({refresh_token: 'synthetic-refresh', access_token: 'synthetic-access'});
    for (const value of [[], null, {claudeAiOauth: []}, {claudeAiOauth: null}, {claudeAiOauth: {}}]) expect(() => importFields(JSON.stringify(value), 'anthropic')).toThrow();
  });
  test('accepts an access token alone only for Anthropic and validates token bounds and types', () => {
    expect(importFields(JSON.stringify({access_token: 'synthetic-access', id_token: 'ignored'}), 'anthropic')).toEqual({access_token: 'synthetic-access'});
    expect(importFields(JSON.stringify({claudeAiOauth: {accessToken: 'synthetic-access'}}), 'anthropic')).toEqual({access_token: 'synthetic-access'});
    expect(importFields(JSON.stringify({refresh_token: 'synthetic-refresh'}), 'anthropic')).toEqual({refresh_token: 'synthetic-refresh'});
    for (const provider of ['codex', 'antigravity'] as const) expect(() => importFields(JSON.stringify({access_token: 'synthetic-access'}), provider)).toThrow('refresh_token');
    for (const tokens of [{}, {access_token: ' ', refresh_token: ''}, {access_token: 123}, {refresh_token: null, access_token: 'valid'}, {access_token: 'a'.repeat(32769)}, {access_token: '字'.repeat(10923)}]) expect(() => importFields(JSON.stringify(tokens), 'anthropic')).toThrow();
    expect(importFields(JSON.stringify({access_token: 'a'.repeat(32768)}), 'anthropic').access_token.length).toBe(32768);
  });
  test('local callbacks reject duplicate and ambiguous authorization parameters', () => {
    expect(callbackFields('http://localhost:54545/callback?code=synthetic-code&state=synthetic-state')).toEqual({code: 'synthetic-code', state: 'synthetic-state'});
    for (const url of ['https://claude.ai/callback?code=a&state=b', 'http://localhost/callback?code=a&code=b&state=c', 'http://localhost/callback?code=a&state=b&state=c', 'http://localhost/callback?code=a&state=b&error=']) expect(() => callbackFields(url)).toThrow();
  });
});

describe('account identity', () => {
  test('names an account by alias, then CPA name, then masked email, then ID', () => {
    expect(accountIdentity({id: 'acct-1', alias: '主力 Max', display_name: 'Claude 团队账号', email_masked: 'te***@example.test'})).toEqual({title: '主力 Max', details: ['Claude 团队账号', 'te***@example.test']});
    expect(accountIdentity({id: 'acct-1', alias: '', display_name: 'Claude 团队账号', email_masked: 'te***@example.test'})).toEqual({title: 'Claude 团队账号', details: ['te***@example.test']});
    expect(accountIdentity({id: 'acct-1', alias: '主力', email_masked: 'te***@example.test'})).toEqual({title: '主力', details: ['te***@example.test']});
    expect(accountIdentity({id: 'acct-1', email_masked: 'te***@example.test'})).toEqual({title: 'te***@example.test', details: []});
    expect(accountIdentity({id: 'acct-1', email_masked: ''})).toEqual({title: 'acct-1', details: []});
  });
});

test('credential messages distinguish a new account and reauthorization', () => {
  expect(credentialMessage(false)).toBe('账号已添加。');
  expect(credentialMessage(true)).toBe('该账号已存在，已重新授权。');
  expect(credentialMessage(true, true)).toBe('该账号已存在，凭据已更新。');
  expect(credentialMessage(undefined)).toBe('授权完成');
});

describe('recent identity verification', () => {
  const realFetch = globalThis.fetch;
  afterEach(() => { globalThis.fetch = realFetch; setVerifier(null); });
  const refused = () => new Response(JSON.stringify({error: {code: 'recent_identity_verification_required', message: '此操作需要在 5 分钟内再次验证身份'}}), {status: 403});
  function serve(responses: (() => Response)[]) {
    const calls: {path: string; method: string; body?: string}[] = [];
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      calls.push({path: String(input), method: init?.method || 'GET', body: typeof init?.body === 'string' ? init.body : undefined});
      const next = responses.shift();
      if (!next) throw new Error('unexpected request');
      return next();
    }) as typeof fetch;
    return calls;
  }

  test('a refused write asks for verification once and repeats the same request', async () => {
    const calls = serve([refused, () => new Response('{}', {status: 200})]);
    let asked = 0;
    setVerifier(async () => { asked++; });
    await api.status('codex', 'acct-1', true);
    expect(asked).toBe(1);
    expect(calls.map(call => call.method + ' ' + call.path)).toEqual(['PUT /admin/cpa/api/codex/accounts/acct-1/status', 'PUT /admin/cpa/api/codex/accounts/acct-1/status']);
    expect(calls[0].body).toBe(calls[1].body);
  });

  test('a cancelled verification leaves the operation undone', async () => {
    const calls = serve([refused]);
    setVerifier(async () => { throw new Error('身份验证已取消，操作未执行。'); });
    await expect(api.remove('codex', 'acct-1')).rejects.toThrow('身份验证已取消');
    expect(calls.length).toBe(1);
  });

  test('concurrent refusals share one verification', async () => {
    serve([refused, refused, () => new Response('{}'), () => new Response('{}')]);
    let asked = 0;
    let release = () => {};
    setVerifier(() => { asked++; return new Promise<void>(resolve => { release = resolve; }); });
    const first = api.refresh('codex', 'a');
    const second = api.refresh('codex', 'b');
    await new Promise(resolve => setTimeout(resolve, 0));
    release();
    await Promise.all([first, second]);
    expect(asked).toBe(1);
  });

  test('other refusals, a second refusal and reads are not retried', async () => {
    serve([() => new Response(JSON.stringify({error: {code: 'owner_required', message: '仅 Owner 可执行此操作'}}), {status: 403})]);
    let asked = 0;
    setVerifier(async () => { asked++; });
    await expect(api.refresh('codex', 'a')).rejects.toMatchObject({code: 'owner_required', status: 403});
    serve([refused, refused]);
    await expect(api.refresh('codex', 'a')).rejects.toBeInstanceOf(APIError);
    expect(asked).toBe(1);
    const reads = serve([refused]);
    await expect(api.accounts('codex')).rejects.toMatchObject({code: 'recent_identity_verification_required'});
    expect(reads.length).toBe(1);
    expect(asked).toBe(1);
  });

  test('without a verifier the refusal is reported as before', async () => {
    serve([refused]);
    await expect(api.refresh('codex', 'a')).rejects.toThrow('5 分钟内再次验证身份');
  });
});

test('Passkey buffers round-trip through base64url', () => {
  const bytes = Uint8Array.from([0, 1, 250, 251, 252, 253, 254, 255]);
  const encoded = toBase64URL(bytes.buffer);
  expect(encoded).toBe('AAH6-_z9_v8');
  expect([...fromBase64URL(encoded!)]).toEqual([...bytes]);
  expect(toBase64URL(null)).toBeNull();
});
