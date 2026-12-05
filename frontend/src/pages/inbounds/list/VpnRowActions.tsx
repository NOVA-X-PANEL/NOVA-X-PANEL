import { useTranslation } from 'react-i18next';
import { Button, Dropdown, type MenuProps } from 'antd';
import {
  BlockOutlined,
  CopyOutlined,
  DeleteOutlined,
  EditOutlined,
  ExportOutlined,
  InfoCircleOutlined,
  MoreOutlined,
  RetweetOutlined,
  TeamOutlined,
  UsergroupAddOutlined,
} from '@ant-design/icons';

import type { DBInboundRecord } from './types';

export type VpnRowAction =
  | 'edit'
  | 'delete'
  | 'manage'
  | 'info'
  | 'export'
  | 'subs'
  | 'clipboard'
  | 'resetTraffic'
  | 'clone'
  | 'attachExisting';

/**
 * The VPN row menu mirrors the Xray row menu item-for-item and in the
 * same order (Export All URLs, Export All URLs — Subscription, Export
 * Inbound, Reset Traffic, Clone, Attach Existing Clients…, Delete),
 * with the VPN rows' own Info / Manage clients entries kept between
 * the attach item and the delete divider. The write actions are
 * owner-only (canManage), exactly like edit/delete were before.
 */
export function buildVpnRowActionsMenu({
  t,
  canManage,
  subEnable = true,
}: {
  /** Kept in the signature for call-site symmetry with the Xray builder. */
  record: DBInboundRecord;
  t: (k: string) => string;
  canManage: boolean;
  subEnable?: boolean;
}): MenuProps['items'] {
  const items: MenuProps['items'] = [];
  if (canManage) {
    items.push({ key: 'export', icon: <ExportOutlined />, label: t('pages.inbounds.export') });
    if (subEnable) {
      items.push({
        key: 'subs',
        icon: <ExportOutlined />,
        label: `${t('pages.inbounds.export')} — ${t('pages.settings.subSettings')}`,
      });
    }
    items.push({
      key: 'clipboard',
      icon: <CopyOutlined />,
      label: t('pages.inbounds.exportInbound'),
    });
    items.push({
      key: 'resetTraffic',
      icon: <RetweetOutlined />,
      label: t('pages.inbounds.resetTraffic'),
    });
    items.push({ key: 'clone', icon: <BlockOutlined />, label: t('pages.inbounds.clone') });
    items.push({
      key: 'attachExisting',
      icon: <UsergroupAddOutlined />,
      label: t('pages.inbounds.attachExistingClients'),
    });
  }
  items.push(
    {
      key: 'info',
      icon: <InfoCircleOutlined />,
      label: t('pages.inbounds.inboundInfo'),
    },
    {
      key: 'manage',
      icon: <TeamOutlined />,
      label: t('pages.inbounds.unified.manageClients'),
    },
  );
  if (canManage) {
    items.push({ key: 'edit', icon: <EditOutlined />, label: t('edit') });
    items.push({ type: 'divider' });
    items.push({
      key: 'delete',
      icon: <DeleteOutlined />,
      label: t('delete'),
      danger: true,
    });
  }
  return items;
}

interface VpnRowActionsCellProps {
  record: DBInboundRecord;
  /** VPN inbound writes are owner-only on the module endpoints. */
  canManage: boolean;
  subEnable?: boolean;
  onClick: (key: VpnRowAction) => void;
}

/** Actions cell for VPN registry rows in the unified inbound list. */
export function VpnRowActionsCell({ record, canManage, subEnable, onClick }: VpnRowActionsCellProps) {
  const { t } = useTranslation();
  return (
    <div className="action-buttons cyber-action-buttons">
      {canManage && (
        <Button
          type="text"
          size="small"
          className="cyber-action-btn cyber-edit-btn"
          style={{ fontSize: 16 }}
          icon={<EditOutlined />}
          aria-label={t('edit')}
          onClick={() => onClick('edit')}
        />
      )}
      <Dropdown
        trigger={['click']}
        overlayClassName="cyber-action-dropdown"
        menu={{
          items: buildVpnRowActionsMenu({ record, t, canManage, subEnable }),
          onClick: ({ key }) => onClick(key as VpnRowAction),
        }}
      >
        <Button
          type="text"
          size="small"
          className="cyber-action-btn"
          style={{ fontSize: 16 }}
          icon={<MoreOutlined />}
          aria-label={t('more')}
        />
      </Dropdown>
    </div>
  );
}
