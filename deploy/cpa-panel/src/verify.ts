// Identity verification for the restricted CPA panel. It uses the same
// Gateway endpoints as the dashboard; no secret or pending operation is
// stored in the browser.

export type VerifyMethod = 'passkey' | 'password' | 'oidc';
export type LoginMethods = Record<VerifyMethod, boolean>;

// Navigation-only metadata read by the SSO callback page to return here.
export const oidcReturnKey = 'cg_oidc_reauth_return';
export const verifiedReturnValue = 'water5';

type CredentialDescriptor = { id: string; type: string; transports?: string[] };
type AssertionEnvelope = {
  publicKey: Record<string, unknown> & { challenge: string; allowCredentials?: CredentialDescriptor[] };
  mediation?: CredentialMediationRequirement;
};

async function post<T>(path: string, body: unknown): Promise<T> {
  const response = await fetch(path, {
    method: 'POST',
    credentials: 'same-origin',
    redirect: 'error',
    cache: 'no-store',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  const payload = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(payload?.error?.message || `身份验证未完成 (${response.status})`);
  return payload as T;
}

export function webAuthnSupported(): boolean {
  return typeof window !== 'undefined' && Boolean(window.PublicKeyCredential && navigator.credentials);
}

export function fromBase64URL(value: string): Uint8Array<ArrayBuffer> {
  const base64 = value.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((value.length + 3) % 4);
  const binary = atob(base64);
  return Uint8Array.from(binary, character => character.charCodeAt(0));
}

export function toBase64URL(value: ArrayBuffer | null | undefined): string | null {
  if (value == null) return null;
  let binary = '';
  for (const byte of new Uint8Array(value)) binary += String.fromCharCode(byte);
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

export function assertionOptions(envelope: AssertionEnvelope): CredentialRequestOptions {
  const source = envelope.publicKey;
  const publicKey = {
    ...source,
    challenge: fromBase64URL(source.challenge),
    allowCredentials: (source.allowCredentials || []).map(item => ({ ...item, id: fromBase64URL(item.id) })),
  } as unknown as PublicKeyCredentialRequestOptions;
  return envelope.mediation ? { publicKey, mediation: envelope.mediation } : { publicKey };
}

export function serializeAssertion(credential: PublicKeyCredential) {
  const response = credential.response as AuthenticatorAssertionResponse;
  return {
    id: credential.id,
    rawId: toBase64URL(credential.rawId),
    type: credential.type,
    authenticatorAttachment: credential.authenticatorAttachment,
    clientExtensionResults: credential.getClientExtensionResults(),
    response: {
      clientDataJSON: toBase64URL(response.clientDataJSON),
      authenticatorData: toBase64URL(response.authenticatorData),
      signature: toBase64URL(response.signature),
      userHandle: toBase64URL(response.userHandle),
    },
  };
}

// availableMethods reads the signed-in user's verification methods. A Passkey
// counts only where this browser supports WebAuthn.
export async function availableMethods(): Promise<LoginMethods> {
  const response = await fetch('/admin/state', { credentials: 'same-origin', redirect: 'error', cache: 'no-store' });
  if (!response.ok) throw new Error('无法读取可用的验证方式，请刷新后重试');
  const state = await response.json().catch(() => ({}));
  const methods = state?.login_methods || {};
  return { passkey: methods.passkey === true && webAuthnSupported(), password: methods.password === true, oidc: methods.oidc === true };
}

export async function verifyPasskey(): Promise<void> {
  if (!webAuthnSupported()) throw new Error('此浏览器不支持 Passkey，请改用其他验证方式');
  const ceremony = await post<{ flow_id: string; options: AssertionEnvelope }>('/auth/reauth/begin', {});
  const credential = await navigator.credentials.get(assertionOptions(ceremony.options));
  if (!credential) throw new Error('Passkey 验证未完成');
  await post('/auth/reauth/finish', { flow_id: ceremony.flow_id, credential: serializeAssertion(credential as PublicKeyCredential) });
}

export async function verifyPassword(password: string): Promise<void> {
  if (!password) throw new Error('请输入密码');
  await post('/auth/password/reauth', { password });
}

// beginOIDCVerification starts 吾水阁 account verification and returns the
// provider address. The callback page comes back to this panel.
export async function beginOIDCVerification(): Promise<string> {
  const result = await post<{ authorization_url?: unknown }>('/auth/oidc/reauth/begin', {});
  const url = new URL(typeof result.authorization_url === 'string' ? result.authorization_url : '');
  if (url.protocol !== 'https:' || url.username || url.password) throw new Error('验证地址无效');
  try { sessionStorage.setItem(oidcReturnKey, JSON.stringify({ page: 'cpa' })); } catch { /* The callback falls back to the dashboard. */ }
  return url.href;
}

// takeVerifiedReturn consumes the marker the SSO callback adds on its way back.
export function takeVerifiedReturn(): boolean {
  const url = new URL(location.href);
  const values = url.searchParams.getAll('verified');
  if (values.length === 0) return false;
  url.searchParams.delete('verified');
  history.replaceState(null, '', url.pathname + url.search + url.hash);
  return values.length === 1 && values[0] === verifiedReturnValue;
}
