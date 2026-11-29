import { useState, useEffect, useCallback } from 'react';
import {
  Modal,
  Form,
  Input,
  InputNumber,
  DatePicker,
  Checkbox,
  Button,
  Typography,
  message,
} from 'antd';
import { UserAddOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import type { Dayjs } from 'dayjs';

import { HttpUtil } from '@/utils';
import type { VpnInboundInfo } from './VpnModulePage';

const { Text, Paragraph } = Typography;

/** Registry snapshot returned by GET /panel/api/unified-clients/inbounds. */
interface UnifiedInboundGroups {
  openvpn: VpnInboundInfo[];
  openconnect: VpnInboundInfo[];
  ikev2: VpnInboundInfo[];
  l2tp: VpnInboundInfo[];
}

/** Success payload of POST /panel/api/unified-clients/add. */
interface UnifiedCreateResult {
  name: string;
  password: string;
  subId: string;
  subUrl: string;
  openvpn: boolean;
  openconnect: boolean;
  ipsec: boolean;
}

interface UnifiedFormValues {
  name: string;
  password?: string;
  subId?: string;
  totalGB?: number;
  expiryDate?: Dayjs | null;
  limitIp?: number;
  openvpnInboundIds?: number[];
  openconnectInboundIds?: number[];
  ikev2InboundIds?: number[];
  l2tp?: boolean;
}

const enabledOnly = (rows: VpnInboundInfo[] | undefined): VpnInboundInfo[] =>
  (rows || []).filter((ib) => ib.enable !== false);

const defaultIds = (rows: VpnInboundInfo[]): number[] => {
  const def = rows.find((ib) => ib.isDefault);
  return def ? [def.id] : [];
};

const inboundLabel = (ib: VpnInboundInfo): string => {
  const base = ib.remark || ib.name;
  return ib.port ? `${base} (:${ib.port})` : base;
};

interface UnifiedClientModalProps {
  open: boolean;
  onClose: () => void;
  onCreated?: () => void;
}

/**
 * One form that provisions a customer in every selected VPN module
 * (OpenVPN, OpenConnect, IKEv2/L2TP) with a shared name, password, plan
 * and subscription ID, ending in a single combined subscription link.
 * Backed by POST /panel/api/unified-clients/add (owner role only).
 */
export function UnifiedClientModal({ open, onClose, onCreated }: UnifiedClientModalProps) {
  const { t } = useTranslation();
  const [messageApi, contextHolder] = message.useMessage();
  const [form] = Form.useForm<UnifiedFormValues>();
  const [groups, setGroups] = useState<UnifiedInboundGroups | null>(null);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<UnifiedCreateResult | null>(null);

  const fetchInbounds = useCallback(async () => {
    try {
      const res = await HttpUtil.get<UnifiedInboundGroups>(
        '/panel/api/unified-clients/inbounds',
        undefined,
        { silent: true },
      );
      if (res && res.success && res.obj) {
        const g: UnifiedInboundGroups = {
          openvpn: enabledOnly(res.obj.openvpn),
          openconnect: enabledOnly(res.obj.openconnect),
          ikev2: enabledOnly(res.obj.ikev2),
          l2tp: enabledOnly(res.obj.l2tp),
        };
        setGroups(g);
        form.setFieldsValue({
          openvpnInboundIds: defaultIds(g.openvpn),
          openconnectInboundIds: defaultIds(g.openconnect),
          ikev2InboundIds: defaultIds(g.ikev2),
          l2tp: g.l2tp.length > 0,
        });
      } else {
        messageApi.error(t('pages.unifiedClient.loadError'));
      }
    } catch {
      messageApi.error(t('pages.unifiedClient.loadError'));
    }
  }, [form, messageApi, t]);

  useEffect(() => {
    if (open) {
      setResult(null);
      form.resetFields();
      void fetchInbounds();
    }
  }, [open, fetchInbounds, form]);

  const handleSubmit = async (values: UnifiedFormValues) => {
    const openvpnInboundIds = values.openvpnInboundIds || [];
    const openconnectInboundIds = values.openconnectInboundIds || [];
    const ikev2InboundIds = values.ikev2InboundIds || [];
    const l2tp = values.l2tp ?? false;
    if (
      openvpnInboundIds.length === 0 &&
      openconnectInboundIds.length === 0 &&
      ikev2InboundIds.length === 0 &&
      !l2tp
    ) {
      messageApi.warning(t('pages.unifiedClient.selectAtLeastOne'));
      return;
    }
    setBusy(true);
    try {
      const res = await HttpUtil.post<UnifiedCreateResult>(
        '/panel/api/unified-clients/add',
        {
          name: (values.name || '').trim(),
          password: values.password || '',
          totalGB: values.totalGB || 0,
          expiryTime: values.expiryDate ? values.expiryDate.valueOf() : 0,
          limitIp: values.limitIp || 0,
          subId: (values.subId || '').trim(),
          openvpnInboundIds,
          openconnectInboundIds,
          ikev2InboundIds,
          l2tp,
        },
        { silent: true },
      );
      if (res && res.success && res.obj) {
        setResult(res.obj);
        messageApi.success(t('pages.unifiedClient.created'));
        onCreated?.();
      } else {
        messageApi.error(res?.msg || t('pages.unifiedClient.createError'));
      }
    } catch {
      messageApi.error(t('pages.unifiedClient.createError'));
    } finally {
      setBusy(false);
    }
  };

  const inboundGroup = (
    field: 'openvpnInboundIds' | 'openconnectInboundIds' | 'ikev2InboundIds',
    labelKey: string,
    rows: VpnInboundInfo[],
  ) => (
    <Form.Item label={labelKey} style={{ marginBottom: 8 }}>
      {rows.length === 0 ? (
        <Text type="secondary">{t('pages.unifiedClient.noInbounds')}</Text>
      ) : (
        <Form.Item name={field} noStyle>
          <Checkbox.Group
            options={rows.map((ib) => ({ label: inboundLabel(ib), value: ib.id }))}
          />
        </Form.Item>
      )}
    </Form.Item>
  );

  return (
    <Modal
      open={open}
      title={t('pages.unifiedClient.title')}
      onCancel={onClose}
      footer={
        result
          ? [
              <Button key="close" type="primary" onClick={onClose}>
                {t('close')}
              </Button>,
            ]
          : [
              <Button key="cancel" onClick={onClose}>
                {t('cancel')}
              </Button>,
              <Button
                key="create"
                type="primary"
                loading={busy}
                onClick={() => form.submit()}
              >
                {t('pages.unifiedClient.create')}
              </Button>,
            ]
      }
      destroyOnClose
      width={560}
    >
      {contextHolder}
      {result ? (
        <>
          <Paragraph type="secondary">{t('pages.unifiedClient.created')}</Paragraph>
          <Text strong>{t('pages.unifiedClient.subLink')}</Text>
          <Paragraph copyable={{ text: result.subUrl }} style={{ wordBreak: 'break-all' }}>
            {result.subUrl}
          </Paragraph>
          <Text strong>{t('pages.unifiedClient.name')}</Text>
          <Paragraph>{result.name}</Paragraph>
          <Text strong>{t('pages.unifiedClient.password')}</Text>
          <Paragraph copyable={{ text: result.password }}>{result.password}</Paragraph>
          <Text strong>{t('pages.unifiedClient.subId')}</Text>
          <Paragraph copyable={{ text: result.subId }}>{result.subId}</Paragraph>
        </>
      ) : (
        <Form form={form} layout="vertical" onFinish={handleSubmit}>
          <Paragraph type="secondary">{t('pages.unifiedClient.desc')}</Paragraph>
          <Form.Item
            name="name"
            label={t('pages.unifiedClient.name')}
            rules={[{ required: true, message: t('pages.unifiedClient.nameRequired') }]}
          >
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item
            name="password"
            label={t('pages.unifiedClient.password')}
            extra={t('pages.unifiedClient.passwordHint')}
          >
            <Input autoComplete="new-password" />
          </Form.Item>
          <Form.Item name="totalGB" label={t('pages.unifiedClient.totalGB')}>
            <InputNumber min={0} style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item name="expiryDate" label={t('pages.unifiedClient.expiryDate')}>
            <DatePicker style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item name="limitIp" label={t('pages.unifiedClient.limitIp')}>
            <InputNumber min={0} style={{ width: '100%' }} />
          </Form.Item>
          <Form.Item
            name="subId"
            label={t('pages.unifiedClient.subId')}
            extra={t('pages.unifiedClient.subIdHint')}
          >
            <Input autoComplete="off" />
          </Form.Item>
          <Text strong>{t('pages.unifiedClient.protocols')}</Text>
          <div style={{ marginTop: 8 }}>
            {inboundGroup(
              'openvpnInboundIds',
              t('pages.unifiedClient.openvpn'),
              groups?.openvpn || [],
            )}
            {inboundGroup(
              'openconnectInboundIds',
              t('pages.unifiedClient.openconnect'),
              groups?.openconnect || [],
            )}
            {inboundGroup('ikev2InboundIds', t('pages.unifiedClient.ikev2'), groups?.ikev2 || [])}
            <Form.Item label={t('pages.unifiedClient.l2tp')} style={{ marginBottom: 0 }}>
              {(groups?.l2tp || []).length === 0 ? (
                <Text type="secondary">{t('pages.unifiedClient.noInbounds')}</Text>
              ) : (
                <Form.Item name="l2tp" valuePropName="checked" noStyle>
                  <Checkbox>{(groups?.l2tp || []).map(inboundLabel).join(', ')}</Checkbox>
                </Form.Item>
              )}
            </Form.Item>
          </div>
        </Form>
      )}
    </Modal>
  );
}

/**
 * Self-contained "Unified customer" button + modal, for the module pages'
 * headers. The endpoint behind it is owner-only, so pages should render
 * this for owners only.
 */
export function UnifiedClientButton({ onCreated }: { onCreated?: () => void }) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button icon={<UserAddOutlined />} onClick={() => setOpen(true)}>
        {t('pages.unifiedClient.button')}
      </Button>
      <UnifiedClientModal
        open={open}
        onClose={() => setOpen(false)}
        onCreated={onCreated}
      />
    </>
  );
}
