import type { UnifiedVpnInbound, VpnInboundKind } from '@/api/queries/useUnifiedInbounds';
import type { ClientVpnInboundSelection } from '@/schemas/client';

/*
 * Value plumbing for the Clients form's unified inbound picker.
 *
 * The picker is ONE multi-select holding two id spaces at once: Xray
 * inbound ids stay plain numbers (their historical value semantics —
 * the form's protocol-specific sections key off them), while VPN
 * registry inbounds are encoded as `vpn:<kind>:<id>` strings so a VPN
 * id can never collide with an Xray id that happens to share it.
 */

export const VPN_KINDS: VpnInboundKind[] = ['openvpn', 'openconnect', 'ikev2', 'l2tp'];

export type PickerValue = number | string;

export function vpnInboundKey(kind: VpnInboundKind, id: number): string {
  return `vpn:${kind}:${id}`;
}

export function parseVpnInboundKey(
  value: PickerValue,
): { kind: VpnInboundKind; id: number } | null {
  if (typeof value !== 'string') return null;
  const m = /^vpn:(openvpn|openconnect|ikev2|l2tp):(\d+)$/.exec(value);
  if (!m) return null;
  return { kind: m[1] as VpnInboundKind, id: Number(m[2]) };
}

/** The i18n key naming one picker group (Xray uses kindXray). */
export function vpnKindLabelKey(kind: VpnInboundKind): string {
  switch (kind) {
    case 'openvpn':
      return 'pages.inbounds.unified.kindOpenvpn';
    case 'openconnect':
      return 'pages.inbounds.unified.kindOpenconnect';
    case 'ikev2':
      return 'pages.inbounds.unified.kindIkev2';
    case 'l2tp':
      return 'pages.inbounds.unified.kindL2tp';
  }
}

/** Option label for a VPN inbound, mirroring the unified-customer modal. */
export function vpnInboundLabel(ib: UnifiedVpnInbound): string {
  const base = ib.remark || ib.name;
  const port = ib.remotePort || ib.port;
  return port ? `${base} (:${port})` : base;
}

/** Flatten an attachments payload into picker keys. */
export function selectionToKeys(sel: ClientVpnInboundSelection | null | undefined): string[] {
  if (!sel) return [];
  const keys: string[] = [];
  for (const kind of VPN_KINDS) {
    for (const id of sel[kind] ?? []) {
      keys.push(vpnInboundKey(kind, id));
    }
  }
  return keys;
}

/**
 * Build the submission payload from the selected keys. Only the
 * represented kinds appear as keys in the result: the backend treats a
 * present kind (even with an empty list) as "sync this kind" and an
 * absent kind as "do not touch", so kinds the caller cannot see in the
 * picker must stay absent.
 */
export function keysToSelection(
  keys: string[],
  representedKinds: Iterable<VpnInboundKind>,
): ClientVpnInboundSelection {
  const sel: ClientVpnInboundSelection = {};
  for (const kind of representedKinds) {
    sel[kind] = [];
  }
  for (const key of keys) {
    const parsed = parseVpnInboundKey(key);
    if (!parsed) continue;
    if (!sel[parsed.kind]) sel[parsed.kind] = [];
    if (!sel[parsed.kind]!.includes(parsed.id)) sel[parsed.kind]!.push(parsed.id);
  }
  return sel;
}
