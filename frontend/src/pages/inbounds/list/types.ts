import type { NodeRecord } from '@/api/queries/useNodesQuery';
import type { HostRecord } from '@/schemas/api/host';

export interface StreamHints {
  network: string;
  isTls: boolean;
  isReality: boolean;
}

export type ProtocolFlags = {
  isVMess?: boolean;
  isVLess?: boolean;
  isTrojan?: boolean;
  isSS?: boolean;
  isHysteria?: boolean;
  isMixed?: boolean;
  isHTTP?: boolean;
  isWireguard?: boolean;
  isAmneziawg?: boolean;
  isTuic?: boolean;
  isTunnel?: boolean;
};

export interface DBInboundRecord extends ProtocolFlags {
  id: number;
  enable: boolean;
  remark: string;
  subSortIndex: number;
  port: number;
  protocol: string;
  up: number;
  down: number;
  total: number;
  expiryTime: number;
  _expiryTime: { valueOf(): number } | null;
  nodeId?: number | null;
  settings: unknown;
  streamSettings: unknown;
  /**
   * Set when this row is a standalone VPN module registry entry
   * (vpn_inbounds) merged into the unified list. `id` is the registry
   * id (its own sequence, unrelated to Xray inbound ids); the kind is
   * the discriminator for every VPN-specific render/action branch.
   */
  vpnKind?: import('@/api/queries/useUnifiedInbounds').VpnInboundKind;
  vpnName?: string;
  vpnProto?: string;
  vpnSubnet?: string;
  vpnRemoteHost?: string;
  vpnRemotePort?: number;
  vpnIsDefault?: boolean;
  /** Entitled module-user count for VPN rows (from the unified payload). */
  vpnClientCount?: number;
}

export interface ClientCountEntry {
  clients: number;
  active: string[];
  deactive: string[];
  depleted: string[];
  expiring: string[];
  online: string[];
}

export interface InboundSpeedEntry {
  up: number;
  down: number;
}

export type RowAction =
  | 'edit'
  | 'showInfo'
  | 'export'
  | 'subs'
  | 'clipboard'
  | 'delete'
  | 'resetTraffic'
  | 'delAllClients'
  | 'clone';

export type GeneralAction = 'import' | 'export' | 'subs' | 'resetInbounds';

/**
 * A bulk-delete request spanning both row families of the unified
 * list. Xray ids go to the bulk endpoint; VPN rows are deleted one by
 * one through their own module endpoints (there is no VPN bulk
 * endpoint), with the kind's default rows flagged so the caller can
 * skip them with the guard's message.
 */
export interface BulkDeleteSelection {
  xrayIds: number[];
  vpnRows: {
    kind: import('@/api/queries/useUnifiedInbounds').VpnInboundKind;
    id: number;
    isDefault: boolean;
  }[];
}

export interface InboundListProps {
  dbInbounds: DBInboundRecord[];
  clientCount: Record<number, ClientCountEntry>;
  onlineClients: string[];
  lastOnlineMap: Record<string, number>;
  inboundSpeed: Record<number, InboundSpeedEntry>;
  expireDiff: number;
  trafficDiff: number;
  pageSize: number;
  isMobile: boolean;
  subEnable: boolean;
  nodesById: Map<number, NodeRecord>;
  hasActiveNode: boolean;
  hosts: HostRecord[];
  onAddInbound: () => void;
  onGeneralAction: (key: GeneralAction) => void;
  onRowAction: (action: { key: RowAction; dbInbound: DBInboundRecord }) => void;
  onBulkDelete: (selection: BulkDeleteSelection) => Promise<boolean>;
  canEdit?: boolean;
  canCreate?: boolean;
  canDelete?: boolean;
  canResetUsage?: boolean;
  /** VPN registry rows merged into the same table (unified list). */
  vpnInbounds?: import('@/api/queries/useUnifiedInbounds').UnifiedVpnInbound[];
  /** VPN inbound writes are owner-only on the module endpoints. */
  canManageVpn?: boolean;
  onVpnRowAction?: (action: {
    key: import('./VpnRowActions').VpnRowAction;
    dbInbound: DBInboundRecord;
  }) => void;
  onVpnSwitchEnable?: (dbInbound: DBInboundRecord, next: boolean) => void;
}
