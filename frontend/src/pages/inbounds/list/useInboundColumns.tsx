import { useMemo, type ReactElement } from 'react';
import { useTranslation } from 'react-i18next';
import { Popover, Switch, Tag, Tooltip, type TableColumnType } from 'antd';
import { TeamOutlined } from '@ant-design/icons';

import { SizeFormatter, IntlUtil, ColorUtils } from '@/utils';
import { InfinityIcon } from '@/components/ui';
import { useDatepicker } from '@/hooks/useDatepicker';
import type { NodeRecord } from '@/api/queries/useNodesQuery';
import { coerceInboundJsonField } from '@/models/dbinbound';

import { RowActionsCell } from './RowActions';
import { VpnRowActionsCell, type VpnRowAction } from './VpnRowActions';
import { kindLabelKey } from '../vpn/VpnInboundModals';
import {
  SPEED_COLUMN_WIDTH,
  SPEED_TAG_CLASS_NAME,
  SPEED_TAG_STYLE,
} from '@/components/utility/speedTagStyle';
import { InboundSpeedTag, isActiveSpeed } from './InboundSpeedTag';
import {
  readStreamHints,
  networkLabel,
  networkL4,
  shadowsocksNetworkLabel,
  tunnelNetworkLabel,
  mixedNetworkLabel,
  formatHostRemarksLabel,
} from './helpers';
import type { ClientCountEntry, DBInboundRecord, InboundSpeedEntry, RowAction } from './types';

interface UseInboundColumnsParams {
  hasAnyRemark: boolean;
  hasAnySubSortIndex: boolean;
  hasActiveNode: boolean;
  nodesById: Map<number, NodeRecord>;
  hostRemarksByInboundId: Map<number, string[]>;
  clientCount: Record<number, ClientCountEntry>;
  inboundSpeed: Record<number, InboundSpeedEntry>;
  subEnable: boolean;
  expireDiff: number;
  trafficDiff: number;
  canEdit?: boolean;
  canDelete?: boolean;
  canClone?: boolean;
  canResetUsage?: boolean;
  onRowAction: (action: { key: RowAction; dbInbound: DBInboundRecord }) => void;
  onSwitchEnable: (dbInbound: DBInboundRecord, next: boolean) => void;
  /** VPN registry rows (merged unified list): owner-gated module writes. */
  canManageVpn?: boolean;
  onVpnRowAction?: (action: { key: VpnRowAction; dbInbound: DBInboundRecord }) => void;
  onVpnSwitchEnable?: (dbInbound: DBInboundRecord, next: boolean) => void;
}

export function useInboundColumns({
  hasAnyRemark,
  hasAnySubSortIndex,
  hasActiveNode,
  nodesById,
  hostRemarksByInboundId,
  clientCount,
  inboundSpeed,
  subEnable,
  expireDiff,
  trafficDiff,
  canEdit = true,
  canDelete = true,
  canClone = true,
  canResetUsage = true,
  onRowAction,
  onSwitchEnable,
  canManageVpn = false,
  onVpnRowAction,
  onVpnSwitchEnable,
}: UseInboundColumnsParams): TableColumnType<DBInboundRecord>[] {
  const { t } = useTranslation();
  const { datepicker } = useDatepicker();

  return useMemo(() => {
    const compareText = (a: string | undefined | null, b: string | undefined | null) =>
      (a || '').localeCompare(b || '', undefined, { numeric: true, sensitivity: 'base' });

    const nodeName = (record: DBInboundRecord) => {
      if (record.nodeId == null) return t('pages.inbounds.localPanel');
      return nodesById.get(record.nodeId)?.name || `node #${record.nodeId}`;
    };

    const clientTotal = (record: DBInboundRecord) =>
      record.vpnKind
        ? (record.vpnClientCount ?? 0)
        : ((clientCount[record.id] || fallbackClientCount(record))?.clients ?? 0);

    const speedTotal = (record: DBInboundRecord) => {
      if (record.vpnKind) return 0;
      const speed = inboundSpeed[record.id];
      return speed ? speed.up + speed.down : 0;
    };

    const expirySortValue = (record: DBInboundRecord) =>
      record.expiryTime > 0 ? record.expiryTime : Number.MAX_SAFE_INTEGER;

    const fallbackClientCount = (record: DBInboundRecord): ClientCountEntry | null => {
      const settings = coerceInboundJsonField(record.settings) as {
        clients?: { email?: string; enable?: boolean }[];
      };
      const clients = Array.isArray(settings.clients) ? settings.clients : [];
      if (clients.length === 0) return null;
      const active = clients
        .filter((client) => client.email && client.enable !== false)
        .map((client) => client.email!);
      const deactive = clients
        .filter((client) => client.email && client.enable === false)
        .map((client) => client.email!);
      return {
        clients: clients.length,
        active,
        deactive,
        depleted: [],
        expiring: [],
        online: [],
      };
    };

    const cols: TableColumnType<DBInboundRecord>[] = [
      {
        title: 'ID',
        dataIndex: 'id',
        key: 'id',
        align: 'right',
        width: 48,
        sorter: (a, b) => a.id - b.id,
      },
      ...(canEdit
        ? [
            {
              title: t('pages.inbounds.operate'),
              key: 'action',
              align: 'center' as const,
              width: 60,
              render: (_: unknown, record: DBInboundRecord) =>
                record.vpnKind ? (
                  <VpnRowActionsCell
                    record={record}
                    canManage={canManageVpn}
                    subEnable={subEnable}
                    onClick={(key: VpnRowAction) => onVpnRowAction?.({ key, dbInbound: record })}
                  />
                ) : (
                  <RowActionsCell
                    record={record}
                    subEnable={subEnable}
                    hasClients={(clientCount[record.id]?.clients || 0) > 0}
                    onClick={(key: RowAction) => onRowAction({ key, dbInbound: record })}
                    canEdit={canEdit}
                    canDelete={canDelete}
                    canClone={canClone}
                    canResetUsage={canResetUsage}
                  />
                ),
            },
          ]
        : []),
      {
        title: t('pages.inbounds.enable'),
        key: 'enable',
        align: 'center',
        width: 75,
        render: (_, record) => (
          <div className="inb-switch-cell">
            <Switch
              size="small"
              checked={record.enable}
              disabled={record.vpnKind ? !canManageVpn : !canEdit}
              onChange={(next) =>
                record.vpnKind ? onVpnSwitchEnable?.(record, next) : onSwitchEnable(record, next)
              }
            />
            <span className={`inb-switch-label ${record.enable ? 'is-armed' : 'is-off'}`}>
              {record.enable ? 'ARMED' : 'OFF'}
            </span>
          </div>
        ),
      },
    ];

    if (hasAnyRemark) {
      cols.push({
        title: t('pages.inbounds.remark'),
        dataIndex: 'remark',
        key: 'remark',
        align: 'center',
        width: 120,
        sorter: (a, b) => compareText(a.remark, b.remark),
        render: (_, record) => {
          if (record.vpnKind) {
            return (
              <div className="inbound-remark-cell">
                <div className="inbound-remark">{record.remark || record.vpnName}</div>
                {record.vpnName && record.remark && record.remark !== record.vpnName && (
                  <div className="inbound-host-remarks">{record.vpnName}</div>
                )}
                {record.vpnIsDefault && (
                  <Tag color="blue">{t('pages.inbounds.unified.defaultBadge')}</Tag>
                )}
              </div>
            );
          }
          const hostRemarks = hostRemarksByInboundId.get(record.id) ?? [];
          if (hostRemarks.length === 0) {
            return record.remark || null;
          }
          const { display, full } = formatHostRemarksLabel(hostRemarks);
          return (
            <div className="inbound-remark-cell">
              <div className="inbound-remark">{record.remark}</div>
              <Tooltip title={full}>
                <div className="inbound-host-remarks">({display})</div>
              </Tooltip>
            </div>
          );
        },
      });
    }

    if (hasActiveNode) {
      cols.push({
        title: t('pages.inbounds.node'),
        key: 'node',
        align: 'center',
        width: 130,
        sorter: (a, b) => compareText(nodeName(a), nodeName(b)),
        render: (_, record) => {
          if (record.nodeId == null) {
            return <Tag color="default">{t('pages.inbounds.localPanel')}</Tag>;
          }
          const node = nodesById.get(record.nodeId);
          if (!node) {
            return <Tag color="orange">node #{record.nodeId}</Tag>;
          }
          return <Tag color={node.status === 'online' ? 'blue' : 'red'}>{node.name}</Tag>;
        },
      });
    }

    if (hasAnySubSortIndex) {
      cols.push({
        title: (
          <Tooltip title={t('pages.inbounds.form.subSortIndex')}>
            {t('pages.inbounds.subSortIndex')}
          </Tooltip>
        ),
        dataIndex: 'subSortIndex',
        key: 'subSortIndex',
        align: 'right',
        width: 90,
        sorter: (a, b) => (a.subSortIndex ?? 1) - (b.subSortIndex ?? 1),
      });
    }

    cols.push(
      {
        title: t('pages.inbounds.port'),
        dataIndex: 'port',
        key: 'port',
        align: 'center',
        width: 70,
        sorter: (a, b) => a.port - b.port,
        render: (port: number, record: DBInboundRecord) => {
          if (record.vpnKind) {
            const shown = record.vpnRemotePort || port;
            return <span className="inb-port-cyber">{shown > 0 ? `:${shown}` : '—'}</span>;
          }
          return <span className="inb-port-cyber">:{port}</span>;
        },
      },
      {
        title: t('pages.inbounds.protocol'),
        key: 'protocol',
        align: 'left',
        width: 145,
        sorter: (a, b) => compareText(a.protocol, b.protocol),
        render: (_, record) => {
          if (record.vpnKind) {
            return (
              <div className="inb-protocol-group">
                <Tag color="geekblue" style={{ marginInlineEnd: 0 }}>
                  {t(kindLabelKey(record.vpnKind))}
                </Tag>
                {record.vpnProto && (
                  <span className="inb-proto-cyber inb-proto-transport">
                    {record.vpnProto.toUpperCase()}
                  </span>
                )}
                {record.vpnSubnet && (
                  <span className="inb-proto-cyber inb-proto-transport">{record.vpnSubnet}</span>
                )}
              </div>
            );
          }
          const tags: ReactElement[] = [
            <span key="p" className="inb-proto-cyber inb-proto-main">
              {record.protocol.toUpperCase()}
            </span>,
          ];
          if (record.isWireguard || record.isAmneziawg || record.isHysteria || record.isTuic) {
            tags.push(
              <span key="n" className="inb-proto-cyber inb-proto-transport">
                UDP
              </span>,
            );
          } else if (record.isSS) {
            const stream = readStreamHints(record.streamSettings);
            tags.push(
              <span key="n" className="inb-proto-cyber inb-proto-transport">
                {shadowsocksNetworkLabel(record.settings)}
              </span>,
            );
            if (stream.isTls)
              tags.push(
                <span key="tls" className="inb-proto-cyber inb-proto-sec">
                  TLS
                </span>,
              );
          } else if (record.isTunnel) {
            tags.push(
              <span key="n" className="inb-proto-cyber inb-proto-transport">
                {tunnelNetworkLabel(record.settings)}
              </span>,
            );
          } else if (record.isMixed) {
            tags.push(
              <span key="n" className="inb-proto-cyber inb-proto-transport">
                {mixedNetworkLabel(record.settings)}
              </span>,
            );
          } else if (record.isVMess || record.isVLess || record.isTrojan) {
            const stream = readStreamHints(record.streamSettings);
            tags.push(
              <span key="n" className="inb-proto-cyber inb-proto-transport">
                {networkLabel(stream.network).toUpperCase()}
              </span>,
            );
            const l4 = networkL4(stream.network);
            if (l4)
              tags.push(
                <span key="l4" className="inb-proto-cyber inb-proto-transport">
                  {l4.toUpperCase()}
                </span>,
              );
            if (stream.isTls)
              tags.push(
                <span key="tls" className="inb-proto-cyber inb-proto-sec">
                  TLS
                </span>,
              );
            if (stream.isReality)
              tags.push(
                <span key="reality" className="inb-proto-cyber inb-proto-sec">
                  REALITY
                </span>,
              );
          }
          return <div className="inb-protocol-group">{tags}</div>;
        },
      },
      {
        title: t('clients'),
        key: 'clients',
        align: 'center',
        width: 140,
        sorter: (a, b) => clientTotal(a) - clientTotal(b),
        render: (_, record) => {
          if (record.vpnKind) {
            return (
              <div className="inb-clients-cell">
                <div className="inb-clients-total-row">
                  <Tooltip title={t('pages.inbounds.unified.manageClients')}>
                    <Tag
                      className="client-count-tag is-total"
                      style={{ cursor: 'pointer' }}
                      onClick={() => onVpnRowAction?.({ key: 'manage', dbInbound: record })}
                    >
                      <TeamOutlined /> <span>{record.vpnClientCount ?? 0}</span>
                    </Tag>
                  </Tooltip>
                </div>
                <div className="inb-clients-sub-row">
                  <span className="inb-clients-placeholder">—</span>
                </div>
              </div>
            );
          }
          const cc = clientCount[record.id] || fallbackClientCount(record);
          if (!cc) return null;

          const hasActive = cc.active.length > 0;
          const hasOnline = cc.online.length > 0;
          const hasDeactive = cc.deactive.length > 0;
          const hasDepleted = cc.depleted.length > 0;
          const hasAnySub = hasActive || hasOnline || hasDeactive || hasDepleted;

          return (
            <div className="inb-clients-cell">
              <div className="inb-clients-total-row">
                <Tag className="client-count-tag is-total">
                  <TeamOutlined /> <span>{cc.clients}</span>
                </Tag>
              </div>
              <div className="inb-clients-sub-row">
                {hasAnySub ? (
                  <>
                    {hasActive && (
                      <Popover
                        title={t('subscription.active')}
                        content={
                          <div className="client-email-list">
                            {cc.active.map((e) => (
                              <div key={e}>{e}</div>
                            ))}
                          </div>
                        }
                      >
                        <Tag className="client-count-tag is-sub is-active">
                          <span className="inb-status-dot is-active" />
                          <span>{cc.active.length}</span>
                        </Tag>
                      </Popover>
                    )}
                    {hasOnline && (
                      <Popover
                        title={t('online')}
                        content={
                          <div className="client-email-list">
                            {cc.online.map((e) => (
                              <div key={e}>{e}</div>
                            ))}
                          </div>
                        }
                      >
                        <Tag className="client-count-tag is-sub is-online">
                          <span className="inb-status-dot is-online" />
                          <span>{cc.online.length}</span>
                        </Tag>
                      </Popover>
                    )}
                    {hasDeactive && (
                      <Popover
                        title={t('disabled')}
                        content={
                          <div className="client-email-list">
                            {cc.deactive.map((e) => (
                              <div key={e}>{e}</div>
                            ))}
                          </div>
                        }
                      >
                        <Tag className="client-count-tag is-sub is-deactive">
                          <span className="inb-status-dot is-deactive" />
                          <span>{cc.deactive.length}</span>
                        </Tag>
                      </Popover>
                    )}
                    {hasDepleted && (
                      <Popover
                        title={t('depleted')}
                        content={
                          <div className="client-email-list">
                            {cc.depleted.map((e) => (
                              <div key={e}>{e}</div>
                            ))}
                          </div>
                        }
                      >
                        <Tag className="client-count-tag is-sub is-depleted">
                          <span className="inb-status-dot is-depleted" />
                          <span>{cc.depleted.length}</span>
                        </Tag>
                      </Popover>
                    )}
                  </>
                ) : (
                  <span className="inb-clients-placeholder">—</span>
                )}
              </div>
            </div>
          );
        },
      },
      {
        title: t('pages.inbounds.traffic'),
        key: 'traffic',
        align: 'center',
        width: 120,
        sorter: (a, b) => a.up + a.down - (b.up + b.down),
        render: (_, record) => (
          <Popover
            content={
              <table cellPadding={2}>
                <tbody>
                  <tr>
                    <td>↑ {SizeFormatter.sizeFormat(record.up)}</td>
                    <td>↓ {SizeFormatter.sizeFormat(record.down)}</td>
                  </tr>
                  {record.total > 0 && record.up + record.down < record.total && (
                    <tr>
                      <td>{t('remained')}</td>
                      <td>{SizeFormatter.sizeFormat(record.total - record.up - record.down)}</td>
                    </tr>
                  )}
                </tbody>
              </table>
            }
          >
            <Tag color={ColorUtils.usageColor(record.up + record.down, trafficDiff, record.total)}>
              {SizeFormatter.sizeFormat(record.up + record.down)} /{' '}
              {record.total > 0 ? SizeFormatter.sizeFormat(record.total) : <InfinityIcon />}
            </Tag>
          </Popover>
          ),
      },
      {
        title: t('pages.inbounds.speed'),
        key: 'speed',
        align: 'center',
        width: SPEED_COLUMN_WIDTH,
        sorter: (a, b) => speedTotal(a) - speedTotal(b),
        render: (_, record) => {
          if (record.vpnKind) {
            return (
              <Tag color="default" className={SPEED_TAG_CLASS_NAME} style={SPEED_TAG_STYLE}>
                —
              </Tag>
            );
          }
          const speed = inboundSpeed[record.id];
          if (!isActiveSpeed(speed)) {
            return (
              <Tag color="default" className={SPEED_TAG_CLASS_NAME} style={SPEED_TAG_STYLE}>
                —
              </Tag>
            );
          }
          return <InboundSpeedTag speed={speed} withTooltip tableCell />;
        },
      },
      {
        title: t('pages.inbounds.expireDate'),
        key: 'expiryTime',
        align: 'center',
        width: 85,
        sorter: (a, b) => expirySortValue(a) - expirySortValue(b),
        render: (_, record) => {
          if (record.vpnKind) {
            return <Tag color="default">—</Tag>;
          }
          if (record.expiryTime > 0) {
            return (
              <Popover content={IntlUtil.formatDate(record.expiryTime, datepicker)}>
                <Tag
                  color={ColorUtils.usageColor(Date.now(), expireDiff, record._expiryTime)}
                  style={{ minWidth: 50 }}
                >
                  {IntlUtil.formatRelativeTime(record.expiryTime)}
                </Tag>
              </Popover>
            );
          }
          return (
            <Tag color="purple">
              <InfinityIcon />
            </Tag>
          );
        },
      },
    );

    return cols;
  }, [
    t,
    hasAnyRemark,
    hasAnySubSortIndex,
    hasActiveNode,
    nodesById,
    hostRemarksByInboundId,
    clientCount,
    inboundSpeed,
    subEnable,
    expireDiff,
    trafficDiff,
    datepicker,
    onRowAction,
    onSwitchEnable,
    canEdit,
    canDelete,
    canClone,
    canResetUsage,
    canManageVpn,
    onVpnRowAction,
    onVpnSwitchEnable,
  ]);
}
