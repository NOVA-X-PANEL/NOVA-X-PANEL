import { memo } from 'react';
import { useTranslation } from 'react-i18next';
import { Popover, Tag } from 'antd';
import {
  CopyOutlined,
  DeleteOutlined,
  EditOutlined,
  InfoCircleOutlined,
  QrcodeOutlined,
  RetweetOutlined,
  UserSwitchOutlined,
} from '@ant-design/icons';

import { formatInboundLabel } from '@/lib/inbounds/label';
import type { InboundOption } from '@/hooks/useClients';

interface ClientRowActionsProps {
  email: string;
  onShowQr: (email: string) => void;
  onShowInfo: (email: string) => void;
  onResetTraffic: (email: string) => void;
  onEdit: (email: string) => void;
  onTransfer?: (email: string) => void;
  onClone: (email: string) => void;
  onDelete: (email: string) => void;
}

// A native control keeps the icon, keyboard access and label without mounting
// a separate overlay and gesture handler for every button on every row.
export const ClientRowActions = memo(function ClientRowActions({
  email,
  onShowQr,
  onShowInfo,
  onResetTraffic,
  onEdit,
  onTransfer,
  onClone,
  onDelete,
}: ClientRowActionsProps) {
  const { t } = useTranslation();
  const action = (
    kind: string,
    label: string,
    icon: React.ReactNode,
    run: (email: string) => void,
  ) => (
    <button
      type="button"
      className={`nx-row-btn nx-btn-${kind}`}
      title={label}
      aria-label={label}
      onClick={() => run(email)}
    >
      {icon}
    </button>
  );
  return (
    <div className="nx-client-action-bar">
      {action('qr', t('pages.clients.qrCode'), <QrcodeOutlined aria-hidden />, onShowQr)}
      {action(
        'info',
        t('pages.clients.clientInfo'),
        <InfoCircleOutlined aria-hidden />,
        onShowInfo,
      )}
      {action('clone', t('pages.inbounds.clone'), <CopyOutlined aria-hidden />, onClone)}
      {action(
        'reset',
        t('pages.inbounds.resetTraffic'),
        <RetweetOutlined aria-hidden />,
        onResetTraffic,
      )}
      {action('edit', t('edit'), <EditOutlined aria-hidden />, onEdit)}
      {action('delete', t('delete'), <DeleteOutlined aria-hidden />, onDelete)}
      {onTransfer &&
        action(
          'transfer',
          t('pages.clients.transferToAdmin'),
          <UserSwitchOutlined aria-hidden />,
          onTransfer,
        )}
    </div>
  );
});

const POPOVER_CHIP_STYLE = { margin: 2 } as const;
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
}

// Attachments never change on a traffic push either, so the same memoisation
// applies: only mount a Popover for overflow.
export const ClientInboundChips = memo(function ClientInboundChips({
  ids,
  inboundsById,
  protocolColors,
  chipLimit,
}: ClientInboundChipsProps) {
  if (ids.length === 0) return <span className="cell-empty">—</span>;

  const label = (id: number) => {
    const ib = inboundsById[id];
    return formatInboundLabel(ib?.tag, ib?.remark);
  };
  const chip = (id: number, inPopover = false) => {
    const proto = (inboundsById[id]?.protocol || '').toLowerCase();
    return (
      <Tag
        key={id}
        title={label(id)}
        color={protocolColors[proto] ?? 'default'}
        className={inPopover ? undefined : 'client-inbound-chip'}
        style={inPopover ? POPOVER_CHIP_STYLE : undefined}
      >
        {label(id)}
      </Tag>
    );
  };

  const visible = ids.slice(0, chipLimit);
  const overflow = ids.slice(chipLimit);
  return (
    <div className="client-inbound-chips">
      {visible.map((id) => chip(id))}
      {overflow.length > 0 && (
        <Popover
          trigger="click"
          placement="bottomRight"
          content={<div style={OVERFLOW_LIST_STYLE}>{overflow.map((id) => chip(id, true))}</div>}
        >
          <Tag color="default" className="client-inbound-overflow" data-row-click-ignore>
            +{overflow.length}
          </Tag>
        </Popover>
      )}
    </div>
  );
});
