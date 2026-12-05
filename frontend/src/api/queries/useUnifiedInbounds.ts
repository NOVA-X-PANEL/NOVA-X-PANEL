import { useQuery } from '@tanstack/react-query';
import { useMemo } from 'react';

import { HttpUtil } from '@/utils';
import { keys } from '@/api/queryKeys';

export type VpnInboundKind = 'openvpn' | 'openconnect' | 'ikev2' | 'l2tp';

/** One row of GET /panel/api/unified-inbounds (family "vpn"). */
export interface UnifiedVpnInbound {
  family: 'vpn';
  kind: VpnInboundKind;
  id: number;
  remark: string;
  port: number;
  enable: boolean;
  name: string;
  proto?: string;
  subnet?: string;
  remoteHost?: string;
  remotePort?: number;
  isDefault?: boolean;
  /** OpenVPN sign-in mode ("userpass" | "cert" | "certpass"); openvpn kind only. */
  authMode?: string;
  /** Module users entitled to this inbound (default-fallback resolved). */
  clientCount: number;
  /** Cumulative traffic of those users, bytes (per user, never split). */
  up?: number;
  down?: number;
}

/** One row of GET /panel/api/unified-inbounds (family "xray"). */
export interface UnifiedXrayInbound {
  family: 'xray';
  kind: 'xray';
  id: number;
  remark: string;
  port: number;
  enable: boolean;
  protocol?: string;
  clientCount: number;
}

export type UnifiedInboundEntry = UnifiedXrayInbound | UnifiedVpnInbound;

async function fetchUnifiedInbounds(): Promise<UnifiedInboundEntry[]> {
  const msg = await HttpUtil.get('/panel/api/unified-inbounds', undefined, { silent: true });
  if (!msg?.success) throw new Error(msg?.msg || 'Failed to fetch unified inbounds');
  return Array.isArray(msg.obj) ? (msg.obj as UnifiedInboundEntry[]) : [];
}

/**
 * The merged inbound list behind the Inbounds page. The page keeps using
 * its live Xray pipeline for Xray rows; this hook supplies the VPN
 * registry rows (and the Xray projection for consumers that want the
 * whole merged shape).
 */
export function useUnifiedInbounds(enabled = true) {
  const query = useQuery({
    queryKey: keys.inbounds.unified(),
    queryFn: fetchUnifiedInbounds,
    enabled,
  });

  const entries = useMemo(() => query.data ?? [], [query.data]);
  const vpnInbounds = useMemo(
    () => entries.filter((e): e is UnifiedVpnInbound => e.family === 'vpn'),
    [entries],
  );
  const xrayInbounds = useMemo(
    () => entries.filter((e): e is UnifiedXrayInbound => e.family === 'xray'),
    [entries],
  );

  return { ...query, entries, vpnInbounds, xrayInbounds };
}
