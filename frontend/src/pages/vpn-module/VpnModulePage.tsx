import { useState, useEffect, useCallback, type ReactNode } from 'react';
import {
  Layout,
  ConfigProvider,
  Card,
  Table,
  Button,
  Space,
  Row,
  Col,
  Typography,
  message,
  Popconfirm,
  Tag,
  Modal,
  Form,
  Input,
  InputNumber,
  Switch,
  Progress,
  DatePicker,
  Statistic,
  Select,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import dayjs, { type Dayjs } from 'dayjs';
import {
  ReloadOutlined,
  PlusOutlined,
  DeleteOutlined,
  DownloadOutlined,
  SyncOutlined,
  SettingOutlined,
  EditOutlined,
  UndoOutlined,
  StopOutlined,
  FileTextOutlined,
  CloudDownloadOutlined,
} from '@ant-design/icons';
import { useTranslation } from 'react-i18next';

import { HttpUtil } from '@/utils';
import { UnifiedClientButton } from './UnifiedClientModal';
import { useTheme } from '@/hooks/useTheme';
import AppSidebar from '@/layouts/AppSidebar';
import { useAdmin } from '@/pg-ui/hooks/use-admin';
import { isOwner, hasPermission } from '@/pg-ui/utils/rbac';

const { Title, Text, Paragraph } = Typography;

// ClientInfo mirrors the JSON shape every daemon-backed VPN module returns
// (OpenVPN / OpenConnect / L2TP share it via the Go VPNClientInfo struct).
export interface VpnClientInfo {
  name: string;
  password?: string;
  enable: boolean;
  total_gb: number;
  expiry_time: number;
  limit_ip: number;
  up: number;
  down: number;
  total_used: number;
  traffic_used_str: string;
  traffic_limit_str: string;
  traffic_percent: number;
  created_at: string;
  is_connected: boolean;
  connected_ips?: string[];
  current_connections: number;
  is_expired: boolean;
  is_traffic_exceeded: boolean;
  owner_admin_id?: number;
  sub_id?: string;
  /** Multi-inbound entitlement (OpenConnect status rows). */
  inboundIds?: number[];
  speedLimit?: number;
}

/** One row of the module's multi-inbound registry (GET {apiBase}/inbounds). */
export interface VpnInboundInfo {
  id: number;
  kind?: string;
  name: string;
  remark?: string;
  port?: number;
  proto?: string;
  subnet?: string;
  remoteHost?: string;
  remotePort?: number;
  settings?: string;
  enable: boolean;
  isDefault?: boolean;
}

export interface VpnModuleStatus {
  installed: boolean;
  running: boolean;
  port?: number;
  udp_port?: number;
  subnet: string;
  direct_ip: string;
  remote_host?: string;
  remote_port?: number;
  cert_pin?: string;
  psk?: string;
  total_clients: number;
  online_clients: number;
  total_up?: number;
  total_down?: number;
  total_used?: number;
  total_used_str?: string;
  clients: VpnClientInfo[];
}

export interface VpnModuleConfig {
  /** RBAC resource + i18n namespace: 'openconnect' | 'l2tp'. */
  module: 'openconnect' | 'l2tp';
  apiBase: string;
  icon: ReactNode;
  /** Extra settings fields rendered in the settings modal. */
  settingsKind: 'openconnect' | 'l2tp';
  /** When set, each client row gets a profile-download action. */
  profileDownload?: (name: string) => Promise<void>;
}

interface ClientFormValues {
  name?: string;
  password?: string;
  totalGB?: number;
  expiryDate?: Dayjs | null;
  limitIp?: number;
  enable?: boolean;
  inboundIds?: number[];
  speedLimit?: number;
}

interface InboundFormValues {
  name?: string;
  kind?: string;
  remark?: string;
  port?: number;
  subnet?: string;
  remoteHost?: string;
  remotePort?: number;
  enable?: boolean;
  // OpenConnect per-inbound settings (assembled into the settings JSON).
  udpPort?: number;
  dtls?: boolean;
  ciscoClientCompat?: boolean;
  camouflageSecret?: string;
  cookieTimeout?: number;
  idleTimeout?: number;
  dpd?: number;
  mobileDpd?: number;
  // L2TP per-inbound settings.
  psk?: string;
  dns1?: string;
  dns2?: string;
}

export default function VpnModulePage({ config }: { config: VpnModuleConfig }) {
  const { t } = useTranslation();
  const { antdThemeConfig } = useTheme();
  const { admin } = useAdmin();
  const [messageApi, contextHolder] = message.useMessage();

  const ns = `pages.${config.module}`;
  const ownerAdmin = isOwner(admin);
  const canCreate = ownerAdmin || hasPermission(admin, config.module, 'create');
  const canUpdate = ownerAdmin || hasPermission(admin, config.module, 'update');
  const canDelete = ownerAdmin || hasPermission(admin, config.module, 'delete');
  const canReset = ownerAdmin || hasPermission(admin, config.module, 'reset_usage');
  const canKill = ownerAdmin || hasPermission(admin, config.module, 'kill');
  const canConfig = ownerAdmin || hasPermission(admin, config.module, 'config');

  const [status, setStatus] = useState<VpnModuleStatus | null>(null);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);

  const [addOpen, setAddOpen] = useState(false);
  const [editOpen, setEditOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [logOpen, setLogOpen] = useState(false);
  const [logContent, setLogContent] = useState('');
  const [editing, setEditing] = useState<VpnClientInfo | null>(null);

  const [addForm] = Form.useForm<ClientFormValues>();
  const [editForm] = Form.useForm<ClientFormValues>();
  const [settingsForm] = Form.useForm<Record<string, unknown>>();

  // Multi-inbound state: the registry rows, the inbound the status view is
  // scoped to (null = default/legacy view) and the inbound editor modal.
  const [inbounds, setInbounds] = useState<VpnInboundInfo[]>([]);
  const [activeInboundId, setActiveInboundId] = useState<number | null>(null);
  const [inboundModalOpen, setInboundModalOpen] = useState(false);
  const [editingInbound, setEditingInbound] = useState<VpnInboundInfo | null>(null);
  const [inboundForm] = Form.useForm<InboundFormValues>();
  const inboundKindWatch = Form.useWatch('kind', inboundForm);

  const fetchInbounds = useCallback(async () => {
    try {
      const res = await HttpUtil.get<VpnInboundInfo[]>(`${config.apiBase}/inbounds`, undefined, {
        silent: true,
      });
      if (res && Array.isArray(res.obj)) {
        setInbounds(res.obj);
      }
    } catch {
      // Inbound management is additive; a failure just hides the section.
    }
  }, [config.apiBase]);

  useEffect(() => {
    void fetchInbounds();
  }, [fetchInbounds]);

  const fetchStatus = useCallback(async () => {
    setLoading(true);
    try {
      const url = activeInboundId
        ? `${config.apiBase}/status?inbound=${activeInboundId}`
        : `${config.apiBase}/status`;
      const res = await HttpUtil.get<VpnModuleStatus>(url, undefined, {
        silent: true,
      });
      if (res && res.obj) {
        setStatus(res.obj);
      } else {
        messageApi.error(t(`${ns}.loadError`));
      }
    } catch {
      messageApi.error(t(`${ns}.loadError`));
    } finally {
      setLoading(false);
    }
  }, [config.apiBase, ns, t, messageApi, activeInboundId]);

  useEffect(() => {
    void fetchStatus();
  }, [fetchStatus]);

  const runAction = useCallback(
    async (fn: () => Promise<{ success?: boolean; msg?: string } | null>, okKey: string) => {
      setBusy(true);
      try {
        const res = await fn();
        if (res && res.success) {
          messageApi.success(t(`${ns}.${okKey}`));
          await fetchStatus();
          return true;
        }
        messageApi.error(res?.msg || t(`${ns}.actionError`));
        return false;
      } catch {
        messageApi.error(t(`${ns}.actionError`));
        return false;
      } finally {
        setBusy(false);
      }
    },
    [fetchStatus, ns, t, messageApi],
  );

  const handleAdd = async (values: ClientFormValues) => {
    const ok = await runAction(
      () =>
        HttpUtil.post(`${config.apiBase}/client/add`, {
          name: (values.name || '').trim(),
          password: (values.password || '').trim(),
          totalGB: values.totalGB || 0,
          expiryTime: values.expiryDate ? values.expiryDate.valueOf() : 0,
          limitIp: values.limitIp || 0,
          inboundIds: values.inboundIds?.length ? JSON.stringify(values.inboundIds) : '',
          ...(config.settingsKind === 'openconnect'
            ? { speedLimit: values.speedLimit || 0 }
            : {}),
        }),
      'msgCreated',
    );
    if (ok) {
      setAddOpen(false);
      addForm.resetFields();
    }
  };

  const openEdit = (client: VpnClientInfo) => {
    setEditing(client);
    editForm.setFieldsValue({
      password: '',
      enable: client.enable,
      totalGB: client.total_gb,
      expiryDate: client.expiry_time > 0 ? dayjs(client.expiry_time) : null,
      limitIp: client.limit_ip,
      inboundIds: client.inboundIds || [],
      speedLimit: client.speedLimit || 0,
    });
    setEditOpen(true);
  };

  const handleEdit = async (values: ClientFormValues) => {
    if (!editing) return;
    const ok = await runAction(
      () =>
        HttpUtil.post(`${config.apiBase}/client/update`, {
          name: editing.name,
          password: (values.password || '').trim(),
          enable: values.enable ?? editing.enable,
          totalGB: values.totalGB || 0,
          expiryTime: values.expiryDate ? values.expiryDate.valueOf() : 0,
          limitIp: values.limitIp || 0,
          // Empty selection keeps the stored entitlement (server-side rule).
          inboundIds: values.inboundIds?.length ? JSON.stringify(values.inboundIds) : '',
          ...(config.settingsKind === 'openconnect'
            ? { speedLimit: values.speedLimit || 0 }
            : {}),
        }),
      'msgUpdated',
    );
    if (ok) setEditOpen(false);
  };

  // --- inbound management -------------------------------------------------

  const openInboundModal = (ib?: VpnInboundInfo) => {
    setEditingInbound(ib || null);
    let parsed: Record<string, unknown> = {};
    if (ib?.settings) {
      try {
        parsed = JSON.parse(ib.settings) as Record<string, unknown>;
      } catch {
        parsed = {};
      }
    }
    inboundForm.setFieldsValue({
      name: ib?.name || '',
      kind: ib?.kind || (config.module === 'l2tp' ? 'ikev2' : config.module),
      remark: ib?.remark || '',
      port: ib?.port || 0,
      subnet: ib?.subnet || '',
      remoteHost: ib?.remoteHost || '',
      remotePort: ib?.remotePort || 0,
      enable: ib?.enable ?? true,
      udpPort: (parsed.udpPort as number) || ib?.port || 0,
      dtls: (parsed.dtls as boolean) ?? true,
      ciscoClientCompat: (parsed.ciscoClientCompat as boolean) ?? true,
      camouflageSecret: (parsed.camouflageSecret as string) || '',
      cookieTimeout: (parsed.cookieTimeout as number) ?? 300,
      idleTimeout: (parsed.idleTimeout as number) ?? 0,
      dpd: (parsed.dpd as number) ?? 0,
      mobileDpd: (parsed.mobileDpd as number) ?? 0,
      psk: (parsed.psk as string) || '',
      dns1: (parsed.dns1 as string) || '',
      dns2: (parsed.dns2 as string) || '',
    });
    setInboundModalOpen(true);
  };

  const handleInboundSubmit = async (values: InboundFormValues) => {
    const kind =
      config.module === 'l2tp' ? values.kind || 'ikev2' : config.module;
    let settings: Record<string, unknown> = {};
    if (config.module === 'openconnect') {
      settings = {
        udpPort: values.udpPort || values.port || 0,
        dtls: values.dtls ?? true,
        ciscoClientCompat: values.ciscoClientCompat ?? true,
        camouflageSecret: values.camouflageSecret || '',
        cookieTimeout: values.cookieTimeout ?? 300,
        idleTimeout: values.idleTimeout || 0,
        dpd: values.dpd || 0,
        mobileDpd: values.mobileDpd || 0,
      };
    } else if (kind === 'l2tp') {
      settings = { psk: values.psk || '', dns1: values.dns1 || '', dns2: values.dns2 || '' };
    }
    const body = {
      id: editingInbound?.id || 0,
      kind,
      name: (values.name || '').trim().toLowerCase(),
      remark: values.remark || '',
      port: values.port || 0,
      proto: '',
      subnet: values.subnet || '',
      remoteHost: values.remoteHost || '',
      remotePort: values.remotePort || 0,
      settings: JSON.stringify(settings),
      enable: values.enable ?? true,
    };
    const ok = await runAction(
      () =>
        HttpUtil.post(
          `${config.apiBase}/inbounds/${editingInbound ? 'update' : 'add'}`,
          body,
        ),
      editingInbound ? 'msgInboundUpdated' : 'msgInboundCreated',
    );
    if (ok) {
      setInboundModalOpen(false);
      await fetchInbounds();
    }
  };

  const handleInboundDelete = async (ib: VpnInboundInfo) => {
    const ok = await runAction(
      () => HttpUtil.post(`${config.apiBase}/inbounds/del`, { id: ib.id }),
      'msgInboundDeleted',
    );
    if (ok) {
      if (activeInboundId === ib.id) setActiveInboundId(null);
      await fetchInbounds();
    }
  };

  const toggleEnable = async (client: VpnClientInfo, enable: boolean) => {
    await runAction(
      () =>
        HttpUtil.post(`${config.apiBase}/client/update`, {
          name: client.name,
          password: '',
          enable,
          totalGB: client.total_gb,
          expiryTime: client.expiry_time,
          limitIp: client.limit_ip,
        }),
      'msgUpdated',
    );
  };

  const openSettings = () => {
    if (!status) return;
    if (config.settingsKind === 'openconnect') {
      settingsForm.setFieldsValue({
        remote_host: status.remote_host || '',
        tcp_port: status.port || 443,
        udp_port: status.udp_port || status.port || 443,
        remote_port: status.remote_port || status.port || 443,
        subnet: status.subnet || '',
        camouflage_secret: '',
      });
    } else {
      settingsForm.setFieldsValue({
        remote_host: status.remote_host || '',
        psk: status.psk || '',
        subnet: status.subnet || '',
        dns1: '1.1.1.1',
        dns2: '8.8.8.8',
      });
    }
    setSettingsOpen(true);
  };

  const handleSaveSettings = async (values: Record<string, unknown>) => {
    const ok = await runAction(
      () => HttpUtil.post(`${config.apiBase}/settings`, values),
      'msgSaved',
    );
    if (ok) setSettingsOpen(false);
  };

  const openLog = async () => {
    setLogOpen(true);
    setLogContent('');
    try {
      const res = await HttpUtil.get<{ log: string }>(`${config.apiBase}/log`, undefined, {
        silent: true,
      });
      setLogContent(res?.obj?.log || '');
    } catch {
      setLogContent('');
    }
  };

  const columns: ColumnsType<VpnClientInfo> = [
    {
      title: t(`${ns}.name`),
      dataIndex: 'name',
      key: 'name',
      render: (name: string, row) => (
        <Space>
          <Text strong>{name}</Text>
          {row.is_connected ? (
            <Tag color="green">{t(`${ns}.online`)}</Tag>
          ) : (
            <Tag>{t(`${ns}.offline`)}</Tag>
          )}
          {row.is_expired && <Tag color="red">{t(`${ns}.expired`)}</Tag>}
        </Space>
      ),
    },
    {
      title: t(`${ns}.used`),
      key: 'used',
      render: (_, row) => (
        <div style={{ minWidth: 160 }}>
          <Text>
            {row.traffic_used_str} / {row.traffic_limit_str}
          </Text>
          {row.total_gb > 0 && (
            <Progress percent={Math.min(100, Math.round(row.traffic_percent))} size="small" />
          )}
        </div>
      ),
    },
    {
      title: t(`${ns}.expiryDate`),
      dataIndex: 'expiry_time',
      key: 'expiry_time',
      render: (v: number) => (v > 0 ? dayjs(v).format('YYYY-MM-DD') : t(`${ns}.noExpiry`)),
    },
    {
      title: t(`${ns}.enable`),
      dataIndex: 'enable',
      key: 'enable',
      render: (enable: boolean, row) => (
        <Switch
          checked={enable}
          disabled={!canUpdate || busy}
          onChange={(checked) => void toggleEnable(row, checked)}
        />
      ),
    },
    {
      title: t(`${ns}.actions`),
      key: 'actions',
      render: (_, row) => (
        <Space wrap>
          {canUpdate && (
            <Button size="small" icon={<EditOutlined />} onClick={() => openEdit(row)}>
              {t('edit')}
            </Button>
          )}
          {config.profileDownload && canConfig && (
            <Button
              size="small"
              icon={<DownloadOutlined />}
              onClick={() => void config.profileDownload?.(row.name)}
            >
              {t(`${ns}.downloadProfile`)}
            </Button>
          )}
          {canReset && (
            <Popconfirm
              title={t(`${ns}.resetConfirm`)}
              onConfirm={() =>
                runAction(() => HttpUtil.post(`${config.apiBase}/client/reset`, { name: row.name }), 'msgReset')
              }
            >
              <Button size="small" icon={<UndoOutlined />}>
                {t(`${ns}.resetTraffic`)}
              </Button>
            </Popconfirm>
          )}
          {canKill && (
            <Popconfirm
              title={t(`${ns}.killConfirm`)}
              onConfirm={() =>
                runAction(() => HttpUtil.post(`${config.apiBase}/client/kill`, { name: row.name }), 'msgKilled')
              }
            >
              <Button size="small" icon={<StopOutlined />} disabled={!row.is_connected}>
                {t(`${ns}.killClient`)}
              </Button>
            </Popconfirm>
          )}
          {canDelete && (
            <Popconfirm
              title={t(`${ns}.deleteConfirm`)}
              onConfirm={() =>
                runAction(() => HttpUtil.post(`${config.apiBase}/client/del`, { name: row.name }), 'msgDeleted')
              }
            >
              <Button size="small" danger icon={<DeleteOutlined />}>
                {t(`${ns}.deleteClient`)}
              </Button>
            </Popconfirm>
          )}
        </Space>
      ),
    },
  ];

  const clientFormItems = (isEdit: boolean) => (
    <>
      {!isEdit && (
        <Form.Item name="name" label={t(`${ns}.name`)} rules={[{ required: true }]}>
          <Input autoComplete="off" />
        </Form.Item>
      )}
      <Form.Item
        name="password"
        label={t(`${ns}.password`)}
        extra={isEdit ? t(`${ns}.passwordKeep`) : undefined}
      >
        <Input.Password autoComplete="new-password" />
      </Form.Item>
      <Form.Item name="totalGB" label={t(`${ns}.totalGB`)} initialValue={0}>
        <InputNumber min={0} style={{ width: '100%' }} />
      </Form.Item>
      <Form.Item name="expiryDate" label={t(`${ns}.expiryDate`)}>
        <DatePicker style={{ width: '100%' }} />
      </Form.Item>
      <Form.Item name="limitIp" label={t(`${ns}.limitIp`)} initialValue={0}>
        <InputNumber min={0} style={{ width: '100%' }} />
      </Form.Item>
      {inbounds.length > 0 && (
        <Form.Item name="inboundIds" label={t(`${ns}.inbounds`)}>
          <Select
            mode="multiple"
            allowClear
            placeholder={t(`${ns}.inboundDefault`)}
            options={inbounds.map((ib) => ({
              value: ib.id,
              label: `${ib.remark || ib.name}${ib.kind ? ` (${ib.kind})` : ''}${ib.isDefault ? ` — ${t(`${ns}.inboundDefault`)}` : ''}`,
            }))}
          />
        </Form.Item>
      )}
      {config.settingsKind === 'openconnect' && (
        <Form.Item name="speedLimit" label={t(`${ns}.speedLimit`)} initialValue={0}>
          <InputNumber min={0} style={{ width: '100%' }} />
        </Form.Item>
      )}
      {isEdit && (
        <Form.Item name="enable" label={t(`${ns}.enable`)} valuePropName="checked">
          <Switch />
        </Form.Item>
      )}
    </>
  );

  return (
    <ConfigProvider theme={antdThemeConfig}>
      {contextHolder}
      <Layout>
        <AppSidebar />
        <Layout className="content-shell">
          <Layout.Content id="content-layout" className="content-area">
            <Space direction="vertical" size="large" style={{ width: '100%' }}>
              <div>
                <Title level={2}>
                  {config.icon} {t(`${ns}.title`)}
                </Title>
                <Paragraph type="secondary">{t(`${ns}.desc`)}</Paragraph>
              </div>

              <Card loading={loading}>
                <Row gutter={[16, 16]} align="middle">
                  <Col>
                    {status ? (
                      <Space>
                        <Tag color={status.installed ? 'green' : 'red'}>
                          {status.installed ? t(`${ns}.installed`) : t(`${ns}.notInstalled`)}
                        </Tag>
                        <Tag color={status.running ? 'green' : 'default'}>
                          {status.running ? t(`${ns}.running`) : t(`${ns}.stopped`)}
                        </Tag>
                      </Space>
                    ) : null}
                  </Col>
                  <Col flex="auto" />
                  <Col>
                    <Space wrap>
                      <Button icon={<ReloadOutlined />} onClick={() => void fetchStatus()}>
                        {t('refresh')}
                      </Button>
                      {ownerAdmin && status && !status.installed && (
                        <Button
                          type="primary"
                          icon={<CloudDownloadOutlined />}
                          loading={busy}
                          onClick={() =>
                            void runAction(
                              () => HttpUtil.post(`${config.apiBase}/install`, {}),
                              'msgInstalled',
                            )
                          }
                        >
                          {t(`${ns}.install`)}
                        </Button>
                      )}
                      {ownerAdmin && status?.installed && (
                        <>
                          <Button icon={<SettingOutlined />} onClick={openSettings}>
                            {t(`${ns}.settings`)}
                          </Button>
                          <Button
                            icon={<SyncOutlined />}
                            loading={busy}
                            onClick={() =>
                              void runAction(
                                () => HttpUtil.post(`${config.apiBase}/restart`, {}),
                                'msgRestarted',
                              )
                            }
                          >
                            {t(`${ns}.restart`)}
                          </Button>
                          <Button icon={<FileTextOutlined />} onClick={() => void openLog()}>
                            {t(`${ns}.log`)}
                          </Button>
                        </>
                      )}
                    </Space>
                  </Col>
                </Row>

                {status && (
                  <Row gutter={[16, 16]} style={{ marginTop: 16 }}>
                    <Col xs={12} md={6}>
                      <Statistic
                        title={t(`${ns}.serverAddress`)}
                        value={status.remote_host || status.direct_ip || '-'}
                      />
                    </Col>
                    {config.settingsKind === 'openconnect' && (
                      <Col xs={12} md={6}>
                        <Statistic
                          title={t(`${ns}.port`)}
                          value={status.remote_port || status.port || 0}
                        />
                      </Col>
                    )}
                    <Col xs={12} md={6}>
                      <Statistic title={t(`${ns}.totalClients`)} value={status.total_clients} />
                    </Col>
                    <Col xs={12} md={6}>
                      <Statistic title={t(`${ns}.onlineClients`)} value={status.online_clients} />
                    </Col>
                    <Col xs={12} md={6}>
                      <Statistic
                        title={t(`${ns}.totalUsed`)}
                        value={status.total_used_str || '0 B'}
                      />
                    </Col>
                    {config.settingsKind === 'openconnect' && status.cert_pin && (
                      <Col xs={24} md={12}>
                        <Statistic
                          title={t(`${ns}.certPin`)}
                          value={status.cert_pin}
                          valueStyle={{ fontSize: 13, fontFamily: 'monospace' }}
                        />
                      </Col>
                    )}
                  </Row>
                )}
              </Card>

              {inbounds.length > 0 && (
                <Card
                  title={t(`${ns}.inbounds`)}
                  extra={
                    <Space wrap>
                      <Select
                        style={{ minWidth: 200 }}
                        value={activeInboundId ?? inbounds.find((i) => i.isDefault)?.id}
                        onChange={(id) => {
                          const def = inbounds.find((i) => i.isDefault);
                          setActiveInboundId(def && id === def.id ? null : id);
                        }}
                        options={inbounds.map((ib) => ({
                          value: ib.id,
                          label: `${t(`${ns}.activeInbound`)}: ${ib.remark || ib.name}`,
                        }))}
                      />
                      {ownerAdmin && (
                        <Button
                          type="primary"
                          icon={<PlusOutlined />}
                          onClick={() => openInboundModal()}
                        >
                          {t(`${ns}.addInbound`)}
                        </Button>
                      )}
                    </Space>
                  }
                >
                  <Table<VpnInboundInfo>
                    rowKey="id"
                    size="small"
                    pagination={false}
                    dataSource={inbounds}
                    columns={[
                      {
                        title: t(`${ns}.inboundName`),
                        dataIndex: 'name',
                        render: (name: string, row) => (
                          <Space>
                            <Text strong>{row.remark || name}</Text>
                            <Text type="secondary">{name}</Text>
                            {row.kind && <Tag>{row.kind}</Tag>}
                            {row.isDefault && (
                              <Tag color="blue">{t(`${ns}.inboundDefault`)}</Tag>
                            )}
                            {!row.enable && <Tag color="red">{t(`${ns}.offline`)}</Tag>}
                          </Space>
                        ),
                      },
                      {
                        title: t(`${ns}.port`),
                        key: 'port',
                        render: (_, row) => row.remotePort || row.port || '-',
                      },
                      {
                        title: t(`${ns}.subnet`),
                        dataIndex: 'subnet',
                        render: (v: string) => v || '-',
                      },
                      {
                        title: t(`${ns}.serverAddress`),
                        key: 'remote',
                        render: (_, row) => row.remoteHost || '-',
                      },
                      ...(ownerAdmin
                        ? [
                            {
                              title: t(`${ns}.actions`),
                              key: 'actions',
                              render: (_: unknown, row: VpnInboundInfo) => (
                                <Space>
                                  <Button
                                    size="small"
                                    icon={<EditOutlined />}
                                    onClick={() => openInboundModal(row)}
                                  >
                                    {t('edit')}
                                  </Button>
                                  <Popconfirm
                                    title={t(`${ns}.deleteInboundConfirm`)}
                                    disabled={row.isDefault}
                                    onConfirm={() => void handleInboundDelete(row)}
                                  >
                                    <Button
                                      size="small"
                                      danger
                                      icon={<DeleteOutlined />}
                                      disabled={row.isDefault}
                                    >
                                      {t(`${ns}.deleteInbound`)}
                                    </Button>
                                  </Popconfirm>
                                </Space>
                              ),
                            },
                          ]
                        : []),
                    ]}
                  />
                </Card>
              )}

              <Card
                title={t(`${ns}.clients`)}
                extra={
                  canCreate || ownerAdmin ? (
                    <Space>
                      {ownerAdmin && (
                        <UnifiedClientButton onCreated={() => void fetchStatus()} />
                      )}
                      {canCreate && (
                        <Button type="primary" icon={<PlusOutlined />} onClick={() => setAddOpen(true)}>
                          {t(`${ns}.addClient`)}
                        </Button>
                      )}
                    </Space>
                  ) : null
                }
              >
                <Table<VpnClientInfo>
                  rowKey="name"
                  loading={loading}
                  columns={columns}
                  dataSource={status?.clients || []}
                  pagination={{ pageSize: 20 }}
                />
              </Card>
            </Space>
          </Layout.Content>
        </Layout>
      </Layout>

      <Modal
        title={t(`${ns}.addClient`)}
        open={addOpen}
        onCancel={() => setAddOpen(false)}
        onOk={() => addForm.submit()}
        confirmLoading={busy}
      >
        <Form form={addForm} layout="vertical" onFinish={(v) => void handleAdd(v)}>
          {clientFormItems(false)}
        </Form>
      </Modal>

      <Modal
        title={t(`${ns}.editClient`)}
        open={editOpen}
        onCancel={() => setEditOpen(false)}
        onOk={() => editForm.submit()}
        confirmLoading={busy}
      >
        <Form form={editForm} layout="vertical" onFinish={(v) => void handleEdit(v)}>
          {clientFormItems(true)}
        </Form>
      </Modal>

      <Modal
        title={t(`${ns}.settings`)}
        open={settingsOpen}
        onCancel={() => setSettingsOpen(false)}
        onOk={() => settingsForm.submit()}
        confirmLoading={busy}
      >
        <Form
          form={settingsForm}
          layout="vertical"
          onFinish={(v) => void handleSaveSettings(v)}
        >
          <Form.Item name="remote_host" label={t(`${ns}.remoteHost`)}>
            <Input placeholder="vpn.example.com" />
          </Form.Item>
          {config.settingsKind === 'openconnect' ? (
            <>
              <Form.Item name="tcp_port" label={t(`${ns}.tcpPort`)}>
                <InputNumber min={1} max={65535} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="udp_port" label={t(`${ns}.udpPort`)}>
                <InputNumber min={1} max={65535} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="remote_port" label={t(`${ns}.remotePort`)}>
                <InputNumber min={1} max={65535} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="subnet" label={t(`${ns}.subnet`)}>
                <Input placeholder="10.11.0.0/24" />
              </Form.Item>
              <Form.Item name="camouflage_secret" label={t(`${ns}.camouflageSecret`)}>
                <Input.Password autoComplete="new-password" />
              </Form.Item>
            </>
          ) : (
            <>
              <Form.Item name="psk" label={t(`${ns}.psk`)}>
                <Input.Password autoComplete="new-password" />
              </Form.Item>
              <Form.Item name="subnet" label={t(`${ns}.subnet`)}>
                <Input placeholder="10.10.0.0/24" />
              </Form.Item>
              <Form.Item name="dns1" label={t(`${ns}.dns1`)}>
                <Input />
              </Form.Item>
              <Form.Item name="dns2" label={t(`${ns}.dns2`)}>
                <Input />
              </Form.Item>
            </>
          )}
        </Form>
      </Modal>

      <Modal
        title={editingInbound ? t(`${ns}.editInbound`) : t(`${ns}.addInbound`)}
        open={inboundModalOpen}
        onCancel={() => setInboundModalOpen(false)}
        onOk={() => inboundForm.submit()}
        confirmLoading={busy}
      >
        <Form
          form={inboundForm}
          layout="vertical"
          onFinish={(v) => void handleInboundSubmit(v)}
        >
          <Form.Item
            name="name"
            label={t(`${ns}.inboundName`)}
            rules={[
              { required: true },
              {
                pattern: /^[a-z0-9][a-z0-9_-]{0,23}$/i,
                message: 'a-z, 0-9, - or _ (max 24)',
              },
            ]}
          >
            <Input autoComplete="off" disabled={!!editingInbound} placeholder="eu-west" />
          </Form.Item>
          {config.module === 'l2tp' && !editingInbound && (
            <Form.Item name="kind" label={t(`${ns}.activeInbound`)}>
              <Select
                options={[
                  { value: 'ikev2', label: t(`${ns}.kindIkev2`) },
                  { value: 'l2tp', label: t(`${ns}.kindL2tp`) },
                ]}
              />
            </Form.Item>
          )}
          <Form.Item name="remark" label={t('remark')}>
            <Input autoComplete="off" />
          </Form.Item>
          {config.module === 'openconnect' && (
            <Form.Item name="port" label={t(`${ns}.tcpPort`)}>
              <InputNumber min={1} max={65535} style={{ width: '100%' }} />
            </Form.Item>
          )}
          {inboundKindWatch !== 'ikev2' && (
            <Form.Item name="subnet" label={t(`${ns}.subnet`)}>
              <Input placeholder="10.11.0.0/24" />
            </Form.Item>
          )}
          <Form.Item name="remoteHost" label={t(`${ns}.remoteHost`)}>
            <Input placeholder="vpn.example.com" />
          </Form.Item>
          {config.module === 'openconnect' && (
            <Form.Item name="remotePort" label={t(`${ns}.remotePort`)}>
              <InputNumber min={0} max={65535} style={{ width: '100%' }} />
            </Form.Item>
          )}
          {config.module === 'openconnect' && (
            <>
              <Form.Item name="udpPort" label={t(`${ns}.udpPort`)}>
                <InputNumber min={0} max={65535} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="dtls" label={t(`${ns}.dtls`)} valuePropName="checked">
                <Switch />
              </Form.Item>
              <Form.Item
                name="ciscoClientCompat"
                label={t(`${ns}.ciscoClientCompat`)}
                valuePropName="checked"
              >
                <Switch />
              </Form.Item>
              <Form.Item name="camouflageSecret" label={t(`${ns}.camouflageSecret`)}>
                <Input.Password autoComplete="new-password" />
              </Form.Item>
              <Form.Item name="cookieTimeout" label={t(`${ns}.cookieTimeout`)}>
                <InputNumber min={0} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="idleTimeout" label={t(`${ns}.idleTimeout`)}>
                <InputNumber min={0} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="dpd" label={t(`${ns}.dpd`)}>
                <InputNumber min={0} style={{ width: '100%' }} />
              </Form.Item>
              <Form.Item name="mobileDpd" label={t(`${ns}.mobileDpd`)}>
                <InputNumber min={0} style={{ width: '100%' }} />
              </Form.Item>
            </>
          )}
          {config.module === 'l2tp' && inboundKindWatch === 'l2tp' && (
            <>
              <Form.Item name="psk" label={t(`${ns}.psk`)}>
                <Input.Password autoComplete="new-password" />
              </Form.Item>
              <Form.Item name="dns1" label={t(`${ns}.dns1`)}>
                <Input />
              </Form.Item>
              <Form.Item name="dns2" label={t(`${ns}.dns2`)}>
                <Input />
              </Form.Item>
            </>
          )}
          <Form.Item name="enable" label={t(`${ns}.enable`)} valuePropName="checked">
            <Switch />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={t(`${ns}.log`)}
        open={logOpen}
        onCancel={() => setLogOpen(false)}
        footer={null}
        width={800}
      >
        <pre style={{ maxHeight: 480, overflow: 'auto', whiteSpace: 'pre-wrap' }}>{logContent}</pre>
      </Modal>
    </ConfigProvider>
  );
}
