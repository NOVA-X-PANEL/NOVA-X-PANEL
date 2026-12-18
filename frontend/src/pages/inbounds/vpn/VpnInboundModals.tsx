import { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';
import {
  Button,
  Card,
  Col,
  Form,
  Input,
  InputNumber,
  Modal,
  Row,
  Select,
  Space,
  Switch,
  message,
} from 'antd';

import type { VpnInboundKind } from '@/api/queries/useUnifiedInbounds';
import {
  createVpnInbound,
  fetchModuleInbound,
  formValuesFromRow,
  isValidListenAddress,
  updateVpnInbound,
  type VpnInboundFormValues,
  type VpnListenMode,
} from './api';

export type InboundKindChoice = 'xray' | VpnInboundKind;

const KIND_ORDER: InboundKindChoice[] = ['xray', 'openvpn', 'openconnect', 'ikev2', 'l2tp'];

export function kindLabelKey(kind: InboundKindChoice): string {
  switch (kind) {
    case 'xray':
      return 'pages.inbounds.unified.kindXray';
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

function kindDescKey(kind: InboundKindChoice): string {
  switch (kind) {
    case 'xray':
      return 'pages.inbounds.unified.descXray';
    case 'openvpn':
      return 'pages.inbounds.unified.descOpenvpn';
    case 'openconnect':
      return 'pages.inbounds.unified.descOpenconnect';
    case 'ikev2':
      return 'pages.inbounds.unified.descIkev2';
    case 'l2tp':
      return 'pages.inbounds.unified.descL2tp';
  }
}

interface AddInboundPickerModalProps {
  open: boolean;
  /** True when an L2TP inbound already exists (max one per host). */
  l2tpExists: boolean;
  onClose: () => void;
  onPick: (kind: InboundKindChoice) => void;
}

/**
 * Step one of the unified creation flow (Ovira's model): pick the
 * protocol kind first, then the kind's own form opens. Xray hands off
 * to the existing inbound form; VPN kinds open VpnInboundFormModal.
 */
export function AddInboundPickerModal({
  open,
  l2tpExists,
  onClose,
  onPick,
}: AddInboundPickerModalProps) {
  const { t } = useTranslation();
  return (
    <Modal
      title={t('pages.inbounds.unified.addTitle')}
      open={open}
      onCancel={onClose}
      footer={null}
      destroyOnClose
      width={720}
    >
      <p style={{ marginTop: 0 }}>{t('pages.inbounds.unified.pickKind')}</p>
      <Row gutter={[12, 12]}>
        {KIND_ORDER.map((kind) => {
          const disabled = kind === 'l2tp' && l2tpExists;
          return (
            <Col key={kind} xs={24} sm={12}>
              <Card
                size="small"
                hoverable={!disabled}
                onClick={disabled ? undefined : () => onPick(kind)}
                style={disabled ? { opacity: 0.55, cursor: 'not-allowed' } : { cursor: 'pointer' }}
              >
                <div style={{ fontWeight: 600, marginBottom: 4 }}>{t(kindLabelKey(kind))}</div>
                <div style={{ color: 'rgba(128,128,128,0.95)', fontSize: 12.5 }}>
                  {t(kindDescKey(kind))}
                </div>
                {disabled && (
                  <div style={{ marginTop: 6, fontSize: 12 }}>
                    {t('pages.inbounds.unified.l2tpExists')}
                  </div>
                )}
              </Card>
            </Col>
          );
        })}
      </Row>
    </Modal>
  );
}

interface VpnInboundFormModalProps {
  open: boolean;
  kind: VpnInboundKind;
  /** Registry id when editing; null when creating. */
  editingId: number | null;
  onClose: () => void;
  onSaved: () => void;
}

/**
 * The listen-address section shared by every VPN kind's form, mirroring
 * the Xray form's share-address UX: Automatic (the panel resolves the
 * server's public address when delivering configs) or Custom (the
 * entered IP/hostname is stored as the inbound's remoteHost and is what
 * clients receive). The custom field only renders in custom mode.
 */
function ListenAddressFields() {
  const { t } = useTranslation();
  const listenMode = Form.useWatch('listenMode') as VpnListenMode | undefined;
  return (
    <>
      <Form.Item name="listenMode" label={t('pages.inbounds.unified.listenAddress')}>
        <Select
          options={[
            { value: 'auto', label: t('pages.inbounds.unified.listenAuto') },
            { value: 'custom', label: t('pages.inbounds.unified.listenCustom') },
          ]}
        />
      </Form.Item>
      {listenMode === 'custom' && (
        <Form.Item
          name="remoteHost"
          label={t('pages.inbounds.unified.remoteHost')}
          rules={[
            {
              validator: (_, value) =>
                isValidListenAddress(String(value ?? ''))
                  ? Promise.resolve()
                  : Promise.reject(new Error(t('pages.inbounds.unified.listenInvalid'))),
            },
          ]}
        >
          <Input placeholder="vpn.example.com" />
        </Form.Item>
      )}
    </>
  );
}

function createDefaults(kind: VpnInboundKind): VpnInboundFormValues {
  return {
    name: '',
    remark: '',
    port: kind === 'openvpn' ? 1194 : 0,
    proto: 'udp',
    subnet: '',
    remoteHost: '',
    listenMode: 'auto',
    remotePort: 0,
    enable: true,
    authMode: 'userpass',
    tlsCrypt: false,
    extraDirectives: '',
    udpPort: 0,
    dtls: true,
    ciscoClientCompat: true,
    camouflageSecret: '',
    cookieTimeout: 300,
    idleTimeout: 0,
    dpd: 0,
    mobileDpd: 0,
    psk: '',
    dns1: '',
    dns2: '',
  };
}

/**
 * The per-kind VPN inbound form of the unified flow. Fields and payload
 * mirror the module pages' inbound editors exactly (same settings JSON
 * assembly in ./api), only the entry point is shared.
 */
export function VpnInboundFormModal({
  open,
  kind,
  editingId,
  onClose,
  onSaved,
}: VpnInboundFormModalProps) {
  const { t } = useTranslation();
  // NOTE: message.useMessage(), not App.useApp() — the app never
  // mounts antd's <App> provider, so useApp() hands back the default
  // context whose message API is an empty object; calling .success /
  // .error on it throws inside the submit handler, which used to
  // swallow the create result (no toast, no onSaved, modal stuck).
  const [messageApi, messageContextHolder] = message.useMessage();
  const [form] = Form.useForm<VpnInboundFormValues>();
  const [busy, setBusy] = useState(false);
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (!open) return;
    if (editingId == null) {
      form.setFieldsValue(createDefaults(kind));
      return;
    }
    setLoading(true);
    fetchModuleInbound(kind, editingId)
      .then((row) => {
        if (row) form.setFieldsValue(formValuesFromRow(row));
      })
      .catch(() => messageApi.error(t(`pages.inbounds.unified.msgFailed`)))
      .finally(() => setLoading(false));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, kind, editingId]);

  const handleSubmit = async (values: VpnInboundFormValues) => {
    setBusy(true);
    try {
      if (editingId == null) {
        await createVpnInbound(kind, values);
        messageApi.success(t(`pages.inbounds.unified.msgCreated`));
      } else {
        await updateVpnInbound(kind, editingId, values);
        messageApi.success(t(`pages.inbounds.unified.msgUpdated`));
      }
      onSaved();
      onClose();
    } catch (e) {
      messageApi.error(e instanceof Error ? e.message : t(`pages.inbounds.unified.msgFailed`));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      {messageContextHolder}
      <Modal
      title={t(editingId == null ? `pages.inbounds.unified.createTitle` : `pages.inbounds.unified.editTitle`, {
        kind: t(kindLabelKey(kind)),
      })}
      open={open}
      onCancel={onClose}
      footer={null}
      destroyOnClose
      width={620}
    >
      <Form form={form} layout="vertical" onFinish={(v) => void handleSubmit(v)}>
        <Form.Item
          name="name"
          label={t(`pages.inbounds.unified.name`)}
          rules={[
            { required: true },
            {
              pattern: /^[a-z0-9][a-z0-9_-]{0,23}$/i,
              message: t(`pages.inbounds.unified.namePattern`),
            },
          ]}
        >
          <Input autoComplete="off" disabled={editingId != null} placeholder="eu-west" />
        </Form.Item>
        <Form.Item name="remark" label={t('remark')}>
          <Input autoComplete="off" />
        </Form.Item>

        {kind === 'openvpn' && (
          <>
            <Form.Item name="port" label={t(`pages.inbounds.unified.port`)}>
              <InputNumber min={1} max={65535} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="proto" label={t(`pages.inbounds.unified.proto`)}>
              <Select
                options={[
                  { value: 'udp', label: 'UDP' },
                  { value: 'tcp', label: 'TCP' },
                ]}
              />
            </Form.Item>
            <Form.Item name="subnet" label={t(`pages.inbounds.unified.subnet`)}>
              <Input placeholder={t('pages.inbounds.unified.openvpnSubnetPlaceholder', { defaultValue: 'Leave blank to choose automatically for a new inbound' })} />
            </Form.Item>
            <ListenAddressFields />
            <Form.Item name="remotePort" label={t(`pages.inbounds.unified.remotePort`)}>
              <InputNumber min={0} max={65535} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="authMode" label={t(`pages.inbounds.unified.authMode`)}>
              <Select
                options={[
                  { value: 'userpass', label: t(`pages.inbounds.unified.authUserpass`) },
                  { value: 'certpass', label: t(`pages.inbounds.unified.authCertpass`) },
                  { value: 'cert', label: t(`pages.inbounds.unified.authCert`) },
                ]}
              />
            </Form.Item>
            <Form.Item name="tlsCrypt" label={t(`pages.inbounds.unified.tlsCrypt`)} valuePropName="checked">
              <Switch />
            </Form.Item>
            <Form.Item name="extraDirectives" label={t(`pages.inbounds.unified.extraDirectives`)}>
              <Input.TextArea rows={3} placeholder="cipher AES-256-GCM" dir="ltr" />
            </Form.Item>
          </>
        )}

        {kind === 'openconnect' && (
          <>
            <Form.Item name="port" label={t(`pages.inbounds.unified.tcpPort`)}>
              <InputNumber min={1} max={65535} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="subnet" label={t(`pages.inbounds.unified.subnet`)}>
              <Input placeholder="10.11.0.0/24" />
            </Form.Item>
            <ListenAddressFields />
            <Form.Item name="remotePort" label={t(`pages.inbounds.unified.remotePort`)}>
              <InputNumber min={0} max={65535} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="udpPort" label={t(`pages.inbounds.unified.udpPort`)}>
              <InputNumber min={0} max={65535} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="dtls" label={t(`pages.inbounds.unified.dtls`)} valuePropName="checked">
              <Switch />
            </Form.Item>
            <Form.Item
              name="ciscoClientCompat"
              label={t(`pages.inbounds.unified.ciscoClientCompat`)}
              valuePropName="checked"
            >
              <Switch />
            </Form.Item>
            <Form.Item name="camouflageSecret" label={t(`pages.inbounds.unified.camouflageSecret`)}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
            <Form.Item name="cookieTimeout" label={t(`pages.inbounds.unified.cookieTimeout`)}>
              <InputNumber min={0} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="idleTimeout" label={t(`pages.inbounds.unified.idleTimeout`)}>
              <InputNumber min={0} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="dpd" label={t(`pages.inbounds.unified.dpd`)}>
              <InputNumber min={0} style={{ width: '100%' }} />
            </Form.Item>
            <Form.Item name="mobileDpd" label={t(`pages.inbounds.unified.mobileDpd`)}>
              <InputNumber min={0} style={{ width: '100%' }} />
            </Form.Item>
          </>
        )}

        {kind === 'ikev2' && <ListenAddressFields />}

        {kind === 'l2tp' && (
          <>
            <Form.Item name="subnet" label={t(`pages.inbounds.unified.subnet`)}>
              <Input placeholder="10.12.0.0/24" />
            </Form.Item>
            <ListenAddressFields />
            <Form.Item name="psk" label={t(`pages.inbounds.unified.psk`)}>
              <Input.Password autoComplete="new-password" />
            </Form.Item>
            <Form.Item name="dns1" label={t(`pages.inbounds.unified.dns1`)}>
              <Input />
            </Form.Item>
            <Form.Item name="dns2" label={t(`pages.inbounds.unified.dns2`)}>
              <Input />
            </Form.Item>
          </>
        )}

        <Form.Item name="enable" label={t(`pages.inbounds.unified.enable`)} valuePropName="checked">
          <Switch />
        </Form.Item>
        <div style={{ textAlign: 'end' }}>
          <Space>
            <Button onClick={onClose}>{t('cancel')}</Button>
            <Button type="primary" htmlType="submit" loading={busy || loading}>
              {t('save')}
            </Button>
          </Space>
        </div>
      </Form>
      </Modal>
    </>
  );
}
