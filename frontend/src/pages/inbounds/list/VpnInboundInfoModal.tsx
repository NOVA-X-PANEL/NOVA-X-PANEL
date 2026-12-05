import { useTranslation } from 'react-i18next';
import { Descriptions, Modal, Tag } from 'antd';

import { kindLabelKey } from '../vpn/VpnInboundModals';
import type { DBInboundRecord } from './types';

interface VpnInboundInfoModalProps {
  record: DBInboundRecord | null;
  onClose: () => void;
}

/**
 * Read-only details for a VPN registry row — the parity counterpart of
 * the Xray rows' inbound-info action, which opens protocol statistics
 * a module inbound does not have. Everything shown comes from the
 * unified-list projection; no extra fetch is needed.
 */
export default function VpnInboundInfoModal({ record, onClose }: VpnInboundInfoModalProps) {
  const { t } = useTranslation();
  const kind = record?.vpnKind;
  return (
    <Modal
      open={!!record}
      title={t('pages.inbounds.inboundInfo')}
      footer={null}
      onCancel={onClose}
      destroyOnHidden
    >
      {record && kind && (
        <Descriptions column={1} size="small" bordered>
          <Descriptions.Item label={t('pages.inbounds.remark')}>
            {record.remark}
            {record.vpnIsDefault && (
              <Tag color="gold" style={{ marginInlineStart: 8 }}>
                {t('pages.inbounds.unified.defaultBadge')}
              </Tag>
            )}
          </Descriptions.Item>
          <Descriptions.Item label={t('pages.inbounds.unified.pickKind')}>
            {t(kindLabelKey(kind))}
          </Descriptions.Item>
          <Descriptions.Item label={t('pages.inbounds.unified.name')}>
            {record.vpnName || '—'}
          </Descriptions.Item>
          <Descriptions.Item label={t('pages.inbounds.unified.port')}>
            {record.vpnRemotePort || record.port || '—'}
          </Descriptions.Item>
          {record.vpnProto && (
            <Descriptions.Item label={t('pages.inbounds.unified.proto')}>
              {record.vpnProto}
            </Descriptions.Item>
          )}
          {record.vpnSubnet && (
            <Descriptions.Item label={t('pages.inbounds.unified.subnet')}>
              {record.vpnSubnet}
            </Descriptions.Item>
          )}
          {record.vpnRemoteHost && (
            <Descriptions.Item label={t('pages.inbounds.unified.remoteHost')}>
              {record.vpnRemoteHost}
            </Descriptions.Item>
          )}
          <Descriptions.Item label={t('pages.inbounds.unified.enable')}>
            {record.enable ? t('enable') : t('disable')}
          </Descriptions.Item>
        </Descriptions>
      )}
    </Modal>
  );
}
