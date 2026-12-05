import { HttpUtil } from '@/utils';
import type { VpnInboundKind } from '@/api/queries/useUnifiedInbounds';

/**
 * Dispatch layer between the unified Inbounds page and the standalone
 * VPN modules' own /inbounds endpoints. The unified page never writes
 * to a unified endpoint: every create/update/delete/enable lands on the
 * same module endpoint (and payload shape) the module pages use, so
 * daemon sync behaviour is identical by construction.
 */

/** Full registry row as the module /inbounds endpoints return it. */
export interface ModuleInboundRow {
  id: number;
  kind?: string;
  name: string;
  remark?: string;
  port?: number;
  proto?: string;
  subnet?: string;
  remoteHost?: string;
  remotePort?: number;
  settings?: string;
  enable: boolean;
  scope?: string;
  isDefault?: boolean;
}

/**
 * The listen-address mode of the VPN inbound form, mirroring the Xray
 * form's share-address strategies: 'auto' = the panel resolves the
 * server's public address at delivery (remoteHost stays empty);
 * 'custom' = the admin-entered address is stored in remoteHost and is
 * what clients receive. UI-only — buildBody folds it into remoteHost.
 */
export type VpnListenMode = 'auto' | 'custom';

export function listenModeFor(remoteHost: string | undefined | null): VpnListenMode {
  return remoteHost && remoteHost.trim() !== '' ? 'custom' : 'auto';
}

const LISTEN_ADDR_HOSTNAME_RE =
  /^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$/;

/**
 * Validates a custom listen address with the same rules the Xray form
 * applies to its custom share address (isValidShareAddrInput): a bare IP
 * or hostname — no scheme, port, path or credentials. Empty is valid
 * (it means automatic).
 */
export function isValidListenAddress(value: string): boolean {
  const v = value.trim();
  if (v.length === 0) return true;
  if (v.includes('://') || v.startsWith('//') || /[/?#@]/.test(v)) return false;
  if (v.startsWith('[')) {
    if (!v.endsWith(']')) return false;
    try {
      new URL(`http://${v}`);
      return true;
    } catch {
      return false;
    }
  }
  if (v.includes(':')) {
    try {
      new URL(`http://[${v}]`);
      return true;
    } catch {
      return false;
    }
  }
  return LISTEN_ADDR_HOSTNAME_RE.test(v);
}

/** All fields of the per-kind inbound form (superset across kinds). */
export interface VpnInboundFormValues {
  name?: string;
  remark?: string;
  port?: number;
  proto?: string;
  subnet?: string;
  remoteHost?: string;
  listenMode?: VpnListenMode;
  remotePort?: number;
  enable?: boolean;
  // OpenVPN settings.
  authMode?: string;
  tlsCrypt?: boolean;
  extraDirectives?: string;
  // OpenConnect settings.
  udpPort?: number;
  dtls?: boolean;
  ciscoClientCompat?: boolean;
  camouflageSecret?: string;
  cookieTimeout?: number;
  idleTimeout?: number;
  dpd?: number;
  mobileDpd?: number;
  // L2TP settings.
  psk?: string;
  dns1?: string;
  dns2?: string;
}

export function moduleBaseForKind(kind: VpnInboundKind): string {
  switch (kind) {
    case 'openvpn':
      return '/panel/api/openvpn';
    case 'openconnect':
      return '/panel/api/openconnect';
    case 'ikev2':
    case 'l2tp':
      return '/panel/api/l2tp';
  }
}

/** The module page that manages a kind's clients (deep link target). */
export function modulePageForKind(kind: VpnInboundKind): string {
  switch (kind) {
    case 'openvpn':
      return '/openvpn';
    case 'openconnect':
      return '/openconnect';
    case 'ikev2':
    case 'l2tp':
      return '/l2tp';
  }
}

/**
 * The OpenVPN module endpoints serve two fully separate surfaces: the
 * legacy module section (module scope, the default when no scope is
 * sent) and this unified page. For OpenVPN the unified page identifies
 * itself with scope=inbound on every call, so it only ever lists,
 * creates, edits or deletes its own scope's inbounds.
 */
function scopeParamsForKind(kind: VpnInboundKind): { scope: string } | undefined {
  return kind === 'openvpn' ? { scope: 'inbound' } : undefined;
}

export async function fetchModuleInbounds(kind: VpnInboundKind): Promise<ModuleInboundRow[]> {
  const res = await HttpUtil.get<ModuleInboundRow[]>(
    `${moduleBaseForKind(kind)}/inbounds`,
    scopeParamsForKind(kind),
  );
  if (!res?.success) throw new Error(res?.msg || 'Failed to fetch module inbounds');
  const rows = Array.isArray(res.obj) ? res.obj : [];
  // The L2TP endpoint serves both IPsec kinds from one list.
  if (kind === 'ikev2' || kind === 'l2tp') {
    return rows.filter((r) => !r.kind || r.kind === kind);
  }
  return rows;
}

export async function fetchModuleInbound(
  kind: VpnInboundKind,
  id: number,
): Promise<ModuleInboundRow | null> {
  const rows = await fetchModuleInbounds(kind);
  return rows.find((r) => r.id === id) ?? null;
}

/** Parse a registry row's settings JSON the way the module editors do. */
export function formValuesFromRow(row: ModuleInboundRow): VpnInboundFormValues {
  let parsed: Record<string, unknown> = {};
  if (row.settings) {
    try {
      parsed = JSON.parse(row.settings) as Record<string, unknown>;
    } catch {
      parsed = {};
    }
  }
  return {
    name: row.name || '',
    remark: row.remark || '',
    port: row.port || 0,
    proto: row.proto || 'udp',
    subnet: row.subnet || '',
    remoteHost: row.remoteHost || '',
    listenMode: listenModeFor(row.remoteHost),
    remotePort: row.remotePort || 0,
    enable: row.enable ?? true,
    authMode: (parsed.authMode as string) || 'userpass',
    tlsCrypt: (parsed.tlsCrypt as boolean) ?? false,
    extraDirectives: (parsed.extraDirectives as string) || '',
    udpPort: (parsed.udpPort as number) || row.port || 0,
    dtls: (parsed.dtls as boolean) ?? true,
    ciscoClientCompat: (parsed.ciscoClientCompat as boolean) ?? true,
    camouflageSecret: (parsed.camouflageSecret as string) || '',
    cookieTimeout: (parsed.cookieTimeout as number) ?? 300,
    idleTimeout: (parsed.idleTimeout as number) ?? 0,
    dpd: (parsed.dpd as number) ?? 0,
    mobileDpd: (parsed.mobileDpd as number) ?? 0,
    psk: (parsed.psk as string) || '',
    dns1: (parsed.dns1 as string) || '',
    dns2: (parsed.dns2 as string) || '',
  };
}

function settingsForKind(
  kind: VpnInboundKind,
  values: VpnInboundFormValues,
): Record<string, unknown> {
  switch (kind) {
    case 'openvpn':
      return {
        authMode: values.authMode || 'userpass',
        tlsCrypt: values.tlsCrypt ?? false,
        extraDirectives: values.extraDirectives || '',
      };
    case 'openconnect':
      return {
        udpPort: values.udpPort || values.port || 0,
        dtls: values.dtls ?? true,
        ciscoClientCompat: values.ciscoClientCompat ?? true,
        camouflageSecret: values.camouflageSecret || '',
        cookieTimeout: values.cookieTimeout ?? 300,
        idleTimeout: values.idleTimeout || 0,
        dpd: values.dpd || 0,
        mobileDpd: values.mobileDpd || 0,
      };
    case 'l2tp':
      return { psk: values.psk || '', dns1: values.dns1 || '', dns2: values.dns2 || '' };
    case 'ikev2':
      return {};
  }
}

function buildBody(kind: VpnInboundKind, id: number, values: VpnInboundFormValues) {
  return {
    id,
    // The L2TP endpoint requires the kind; the others pin it server-side
    // (sending it is harmless — their forms ignore unknown fields).
    kind,
    // OpenVPN only: this page is the inbound surface (see
    // scopeParamsForKind). Other kinds ignore the field.
    ...(kind === 'openvpn' ? { scope: 'inbound' } : {}),
    name: (values.name || '').trim().toLowerCase(),
    remark: values.remark || '',
    port: values.port || 0,
    proto: kind === 'openvpn' ? values.proto || 'udp' : '',
    subnet: values.subnet || '',
    // Automatic listen mode stores an empty remoteHost (resolved at
    // delivery); custom mode stores the entered address.
    remoteHost:
      (values.listenMode ?? listenModeFor(values.remoteHost)) === 'custom'
        ? (values.remoteHost || '').trim()
        : '',
    remotePort: values.remotePort || 0,
    settings: JSON.stringify(settingsForKind(kind, values)),
    enable: values.enable ?? true,
  };
}

export async function createVpnInbound(kind: VpnInboundKind, values: VpnInboundFormValues) {
  const res = await HttpUtil.post(`${moduleBaseForKind(kind)}/inbounds/add`, buildBody(kind, 0, values));
  if (!res?.success) throw new Error(res?.msg || 'Failed to create inbound');
  return res;
}

export async function updateVpnInbound(
  kind: VpnInboundKind,
  id: number,
  values: VpnInboundFormValues,
) {
  const res = await HttpUtil.post(
    `${moduleBaseForKind(kind)}/inbounds/update`,
    buildBody(kind, id, values),
  );
  if (!res?.success) throw new Error(res?.msg || 'Failed to update inbound');
  return res;
}

export async function deleteVpnInbound(kind: VpnInboundKind, id: number) {
  const res = await HttpUtil.post(`${moduleBaseForKind(kind)}/inbounds/del`, {
    id,
    ...(kind === 'openvpn' ? { scope: 'inbound' } : {}),
  });
  if (!res?.success) throw new Error(res?.msg || 'Failed to delete inbound');
  return res;
}

/** One entitled user's URLs, as the row menu's Export actions render them. */
export interface VpnExportEntry {
  name: string;
  subId: string;
  subUrl: string;
  configUrl: string;
  infoUrl: string;
}

export async function fetchVpnInboundExportData(
  kind: VpnInboundKind,
  id: number,
): Promise<VpnExportEntry[]> {
  const res = await HttpUtil.get<{ users: VpnExportEntry[] }>(
    `${moduleBaseForKind(kind)}/inbounds/exportData`,
    { id, ...scopeParamsForKind(kind) },
  );
  if (!res?.success) throw new Error(res?.msg || 'Failed to fetch export data');
  return Array.isArray(res.obj?.users) ? res.obj.users : [];
}

/** A module user not yet entitled to an inbound (attach picker row). */
export interface VpnAttachCandidate {
  name: string;
  subId: string;
  enable: boolean;
  up: number;
  down: number;
}

export async function fetchVpnAttachCandidates(
  kind: VpnInboundKind,
  id: number,
): Promise<VpnAttachCandidate[]> {
  const res = await HttpUtil.get<VpnAttachCandidate[]>(
    `${moduleBaseForKind(kind)}/inbounds/attachCandidates`,
    { id, ...scopeParamsForKind(kind) },
  );
  if (!res?.success) throw new Error(res?.msg || 'Failed to fetch attach candidates');
  return Array.isArray(res.obj) ? res.obj : [];
}

export interface VpnAttachResult {
  attached: string[];
  skipped: string[];
  errors: string[];
}

export async function attachVpnInboundClients(
  kind: VpnInboundKind,
  id: number,
  names: string[],
): Promise<VpnAttachResult> {
  const res = await HttpUtil.post<VpnAttachResult>(`${moduleBaseForKind(kind)}/inbounds/attach`, {
    id,
    ...(kind === 'openvpn' ? { scope: 'inbound' } : {}),
    names,
  });
  if (!res?.success) throw new Error(res?.msg || 'Failed to attach clients');
  return res.obj ?? { attached: [], skipped: [], errors: [] };
}

export async function resetVpnInboundTraffic(kind: VpnInboundKind, id: number) {
  const res = await HttpUtil.post(`${moduleBaseForKind(kind)}/inbounds/resetTraffic`, {
    id,
    ...(kind === 'openvpn' ? { scope: 'inbound' } : {}),
  });
  if (!res?.success) throw new Error(res?.msg || 'Failed to reset traffic');
  return res;
}

export async function cloneVpnInbound(
  kind: VpnInboundKind,
  id: number,
  name: string,
  port: number,
): Promise<ModuleInboundRow> {
  const res = await HttpUtil.post<ModuleInboundRow>(`${moduleBaseForKind(kind)}/inbounds/clone`, {
    id,
    ...(kind === 'openvpn' ? { scope: 'inbound' } : {}),
    name,
    port,
  });
  if (!res?.success) throw new Error(res?.msg || 'Failed to clone inbound');
  return res.obj as ModuleInboundRow;
}

/**
 * Enable/disable goes through the module's update endpoint with the
 * stored row sent back verbatim (settings string untouched, so module
 * secrets never round-trip through form state) and only enable flipped.
 */
export async function setVpnInboundEnable(kind: VpnInboundKind, id: number, enable: boolean) {
  const row = await fetchModuleInbound(kind, id);
  if (!row) throw new Error('Inbound not found');
  const res = await HttpUtil.post(`${moduleBaseForKind(kind)}/inbounds/update`, {
    id: row.id,
    kind,
    ...(kind === 'openvpn' ? { scope: 'inbound' } : {}),
    name: row.name,
    remark: row.remark || '',
    port: row.port || 0,
    proto: row.proto || '',
    subnet: row.subnet || '',
    remoteHost: row.remoteHost || '',
    remotePort: row.remotePort || 0,
    settings: row.settings || '',
    enable,
  });
  if (!res?.success) throw new Error(res?.msg || 'Failed to update inbound');
  return res;
}
