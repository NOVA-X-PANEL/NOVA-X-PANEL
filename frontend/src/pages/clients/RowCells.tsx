import { Fragment, memo } from 'react';
import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Popover, Tag, Tooltip } from 'antd';
import {
  DeleteOutlined,
  EditOutlined,
  InfoCircleOutlined,
  QrcodeOutlined,
  RetweetOutlined,
  UserSwitchOutlined,
} from '@ant-design/icons';

import { formatInboundLabel } from '@/lib/inbounds/label';
import { vpnKindLabelKey } from '@/lib/clients/vpn-picker';
import type { VpnInboundKind } from '@/api/queries/useUnifiedInbounds';
import type { InboundOption } from '@/hooks/useClients';
import type { ClientVpnAttachment } from '@/schemas/client';

interface ClientRowActionsProps {
  email: string;
  onShowQr: (email: string) => void;
  onShowInfo: (email: string) => void;
  onResetTraffic: (email: string) => void;
  onEdit: (email: string) => void;
  onDelete: (email: string) => void;
  onTransfer?: (email: string) => void;
}

// Five Tooltip-wrapped buttons per row, none of which depend on traffic. Left
// inline they re-ran rc-tooltip's alignment machinery for every visible row on
// every traffic push — 125 Tooltips on a 25-row page, five seconds apart.
// Keyed on the email rather than the row object, because a push replaces the row
// object of every client whose counters moved; the page resolves the live row.
export const ClientRowActions = memo(function ClientRowActions({
  email,
  onShowQr,
  onShowInfo,
  onResetTraffic,
  onEdit,
  onDelete,
  onTransfer,
}: ClientRowActionsProps) {
  const { t } = useTranslation();
  return (
    <div className="nx-client-action-bar">
      <Tooltip title={t('pages.clients.qrCode')}>
        <Button
          size="small"
          type="text"
          className="nx-row-btn nx-btn-qr"
          icon={<QrcodeOutlined />}
          aria-label={t('pages.clients.qrCode')}
          onClick={() => onShowQr(email)}
        />
      </Tooltip>
      <Tooltip title={t('pages.clients.clientInfo')}>
        <Button
          size="small"
          type="text"
          className="nx-row-btn nx-btn-info"
          icon={<InfoCircleOutlined />}
          aria-label={t('pages.clients.clientInfo')}
          onClick={() => onShowInfo(email)}
        />
      </Tooltip>
      <Tooltip title={t('pages.inbounds.resetTraffic')}>
        <Button
          size="small"
          type="text"
          className="nx-row-btn nx-btn-reset"
          icon={<RetweetOutlined />}
          aria-label={t('pages.inbounds.resetTraffic')}
          onClick={() => onResetTraffic(email)}
        />
      </Tooltip>
      <Tooltip title={t('edit')}>
        <Button
          size="small"
          type="text"
          className="nx-row-btn nx-btn-edit"
          icon={<EditOutlined />}
          aria-label={t('edit')}
          onClick={() => onEdit(email)}
        />
      </Tooltip>
      <Tooltip title={t('delete')}>
        <Button
          size="small"
          type="text"
          className="nx-row-btn nx-btn-delete"
          icon={<DeleteOutlined />}
          aria-label={t('delete')}
          onClick={() => onDelete(email)}
        />
      </Tooltip>
      {onTransfer && (
        <Tooltip title={t('pages.clients.transferToAdmin')}>
          <Button
            size="small"
            type="text"
            className="nx-row-btn nx-btn-transfer"
            icon={<UserSwitchOutlined />}
            aria-label={t('pages.clients.transferToAdmin')}
            onClick={() => onTransfer(email)}
          />
        </Tooltip>
      )}
    </div>
  );
});

const CHIP_STYLE = { margin: 2 } as const;
const OVERFLOW_CHIP_STYLE = { margin: 2, cursor: 'pointer' } as const;
const OVERFLOW_LIST_STYLE = {
  display: 'flex',
  flexDirection: 'column' as const,
  gap: 4,
  maxWidth: 280,
  maxHeight: 280,
  overflowY: 'auto' as const,
};

interface ClientInboundChipsProps {
  ids: number[];
  inboundsById: Record<number, InboundOption>;
  protocolColors: Record<string, string>;
  chipLimit: number;
  /** VPN module attachments folded onto the same identity; they share
   * the chip budget and the +N overflow count with the Xray chips. */
  vpnItems?: ClientVpnAttachment[];
}

// Attachments never change on a traffic push either, so the same memoisation
// applies: one Tooltip per visible chip plus a Popover for the overflow.
export const ClientInboundChips = memo(function ClientInboundChips({
  ids,
  inboundsById,
  protocolColors,
  chipLimit,
  vpnItems,
}: ClientInboundChipsProps) {
  const { t } = useTranslation();
  const vpn = vpnItems ?? [];
  if (ids.length === 0 && vpn.length === 0) return <span className="cell-empty">—</span>;

  const label = (id: number) => {
    const ib = inboundsById[id];
    return formatInboundLabel(ib?.tag, ib?.remark);
  };
  const chip = (id: number) => {
    const proto = (inboundsById[id]?.protocol || '').toLowerCase();
    return (
      <Tooltip key={`xray-${id}`} title={label(id)}>
        <Tag color={protocolColors[proto] ?? 'default'} style={CHIP_STYLE}>
          {label(id)}
        </Tag>
      </Tooltip>
    );
  };
  const vpnLabel = (item: ClientVpnAttachment) => {
    const kind = t(vpnKindLabelKey(item.kind as VpnInboundKind));
    return item.remark ? `${kind} · ${item.remark}` : kind;
  };
  const vpnChip = (item: ClientVpnAttachment) => (
    <Tooltip key={`vpn-${item.kind}-${item.inboundId}`} title={vpnLabel(item)}>
      <Tag color="purple" style={CHIP_STYLE}>
        {vpnLabel(item)}
      </Tag>
    </Tooltip>
  );

  // One shared budget: Xray chips first, then VPN badges; the +N
  // overflow counts every attachment kind.
  const renderers: Array<() => ReactNode> = [
    ...ids.map((id) => () => chip(id)),
    ...vpn.map((item) => () => vpnChip(item)),
  ];
  const visible = renderers.slice(0, chipLimit);
  const overflow = renderers.slice(chipLimit);
  return (
    <>
      {visible.map((render, i) => (
        <Fragment key={i}>{render()}</Fragment>
      ))}
      {overflow.length > 0 && (
        <Popover
          trigger="click"
          placement="bottomRight"
          content={
            <div style={OVERFLOW_LIST_STYLE}>
              {overflow.map((render, i) => (
                <Fragment key={i}>{render()}</Fragment>
              ))}
            </div>
          }
        >
          <Tag color="default" style={OVERFLOW_CHIP_STYLE}>
            +{overflow.length}
          </Tag>
        </Popover>
      )}
    </>
  );
});
