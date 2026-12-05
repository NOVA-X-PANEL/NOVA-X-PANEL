import { useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import {
  Alert,
  Form,
  Input,
  InputNumber,
  Modal,
  Spin,
  Table,
  Tag,
  Typography,
  message,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';

import type { VpnInboundKind } from '@/api/queries/useUnifiedInbounds';
import { pickClonePort } from '@/lib/xray/inbound-clone';
import type { DBInboundRecord } from '../list/types';
import {
  attachVpnInboundClients,
  cloneVpnInbound,
  fetchVpnAttachCandidates,
  type VpnAttachCandidate,
} from './api';

// --- Clone ------------------------------------------------------------------

interface VpnCloneInboundModalProps {
  open: boolean;
  kind: VpnInboundKind;
  source: DBInboundRecord | null;
  /** Ports already bound on this host (Xray + VPN rows), for the pre-check. */
  portsInUse: Set<number>;
  onClose: () => void;
  onCloned: () => void;
}

interface CloneFormValues {
  name: string;
  remark?: string;
  port: number;
}

/**
 * Clone dialog for a VPN registry inbound: mirrors the Xray clone flow
 * (editable name, a fresh port) with the module create flow's own name
 * rules. The backend copies the source's settings and extends the
 * source's entitled users to the clone.
 */
export function VpnCloneInboundModal({
  open,
  kind,
  source,
  portsInUse,
  onClose,
  onCloned,
}: VpnCloneInboundModalProps) {
  const { t } = useTranslation();
  // message.useMessage(), not App.useApp(): the app never mounts
  // antd's <App> provider, so useApp()'s message API is an empty
  // object and calling it throws (see VpnInboundModals).
  const [messageApi, messageContextHolder] = message.useMessage();
  const [form] = Form.useForm<CloneFormValues>();
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!open || !source) return;
    form.setFieldsValue({
      name: `${source.vpnName || source.remark || 'inbound'}-copy`.slice(0, 24),
      remark: source.remark || '',
      port: pickClonePort(portsInUse),
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, source]);

  const handleSubmit = async (values: CloneFormValues) => {
    if (!source) return;
    setBusy(true);
    try {
      await cloneVpnInbound(kind, source.id, values.name.trim().toLowerCase(), values.port);
      messageApi.success(t('pages.inbounds.toasts.inboundCreateSuccess'));
      onCloned();
      onClose();
    } catch (e) {
      messageApi.error(e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      {messageContextHolder}
      <Modal
      title={t('pages.inbounds.cloneConfirmTitle', { remark: source?.remark ?? '' })}
      open={open}
      onCancel={onClose}
      okText={t('pages.inbounds.clone')}
      cancelText={t('cancel')}
      okButtonProps={{ loading: busy }}
      onOk={() => form.submit()}
      destroyOnClose
    >
      <Typography.Paragraph type="secondary">
        {t('pages.inbounds.unified.cloneDesc')}
      </Typography.Paragraph>
      <Form form={form} layout="vertical" onFinish={(v) => void handleSubmit(v)}>
        <Form.Item
          name="name"
          label={t('pages.inbounds.unified.name')}
          rules={[
            { required: true },
            {
              pattern: /^[a-z0-9][a-z0-9_-]{0,23}$/i,
              message: t('pages.inbounds.unified.namePattern'),
            },
          ]}
        >
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item name="remark" label={t('remark')}>
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item
          name="port"
          label={t('pages.inbounds.unified.port')}
          rules={[
            { required: true },
            {
              validator: (_, value) => {
                if (typeof value === 'number' && portsInUse.has(value)) {
                  return Promise.reject(new Error(t('pages.inbounds.unified.portInUse')));
                }
                return Promise.resolve();
              },
            },
          ]}
        >
          <InputNumber min={1} max={65535} style={{ width: '100%' }} />
        </Form.Item>
      </Form>
      </Modal>
    </>
  );
}

// --- Attach existing clients --------------------------------------------------

interface VpnAttachClientsModalProps {
  open: boolean;
  kind: VpnInboundKind;
  target: DBInboundRecord | null;
  onClose: () => void;
  onAttached: () => void;
}

/**
 * Attach picker for a VPN registry inbound: the kind's existing users
 * that are not entitled to this inbound yet, mirroring the Xray
 * Attach Existing Clients modal. Confirming adds this inbound to the
 * selected users' entitlements (their other inbounds are untouched).
 */
export function VpnAttachClientsModal({
  open,
  kind,
  target,
  onClose,
  onAttached,
}: VpnAttachClientsModalProps) {
  const { t } = useTranslation();
  // message.useMessage(), not App.useApp() — see VpnCloneInboundModal.
  const [messageApi, messageContextHolder] = message.useMessage();
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [rows, setRows] = useState<VpnAttachCandidate[]>([]);
  const [selected, setSelected] = useState<string[]>([]);
  const [search, setSearch] = useState('');

  useEffect(() => {
    if (!open || !target) return;
    let cancelled = false;
    setLoading(true);
    setSearch('');
    fetchVpnAttachCandidates(kind, target.id)
      .then((candidates) => {
        if (cancelled) return;
        setRows(candidates);
        setSelected(candidates.map((c) => c.name));
      })
      .catch((e) => {
        if (!cancelled) {
          messageApi.error(e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'));
        }
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, kind, target]);

  const filteredRows = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return rows;
    return rows.filter(
      (r) => r.name.toLowerCase().includes(q) || r.subId.toLowerCase().includes(q),
    );
  }, [rows, search]);

  const columns: ColumnsType<VpnAttachCandidate> = useMemo(
    () => [
      {
        title: t('username'),
        dataIndex: 'name',
        key: 'name',
        ellipsis: true,
        render: (name: string, row) => (
          <span>
            {name}
            {row.subId && (
              <Typography.Text type="secondary" style={{ marginInlineStart: 8, fontSize: 12 }}>
                {row.subId}
              </Typography.Text>
            )}
          </span>
        ),
      },
      {
        title: t('enable'),
        key: 'status',
        width: 120,
        render: (_v, row) =>
          row.enable ? (
            <Tag color="success">{t('enable')}</Tag>
          ) : (
            <Tag>{t('pages.inbounds.attachClientsStatusDisabled')}</Tag>
          ),
      },
    ],
    [t],
  );

  async function submit() {
    if (!target || selected.length === 0) return;
    setSaving(true);
    try {
      const result = await attachVpnInboundClients(kind, target.id, selected);
      const attached = result.attached?.length ?? 0;
      const skipped = result.skipped?.length ?? 0;
      const errors = result.errors?.length ?? 0;
      if (errors > 0) {
        messageApi.warning(
          t('pages.inbounds.attachClientsResultMixed', { attached, skipped, errors }),
        );
      } else {
        messageApi.success(t('pages.inbounds.attachClientsResult', { attached, skipped }));
      }
      onAttached();
      onClose();
    } catch (e) {
      messageApi.error(e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'));
    } finally {
      setSaving(false);
    }
  }

  const noCandidates = !loading && rows.length === 0;

  return (
    <>
      {messageContextHolder}
      <Modal
      open={open}
      onCancel={onClose}
      onOk={() => void submit()}
      okButtonProps={{ disabled: selected.length === 0, loading: saving }}
      okText={t('pages.inbounds.attachClients')}
      cancelText={t('cancel')}
      title={t('pages.inbounds.attachExistingTitle', { remark: target?.remark ?? '' })}
      width={620}
      destroyOnClose
    >
      <Typography.Paragraph type="secondary">
        {t('pages.inbounds.unified.attachDesc', { count: rows.length })}
      </Typography.Paragraph>
      {noCandidates ? (
        <Alert type="info" showIcon title={t('pages.inbounds.unified.attachNoCandidates')} />
      ) : (
        <Spin spinning={loading}>
          <Input.Search
            allowClear
            aria-label={t('search')}
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('pages.inbounds.attachClientsSearchPlaceholder')}
            style={{ width: 260, marginBottom: 8 }}
          />
          <Typography.Text type="secondary" style={{ float: 'right' }}>
            {t('pages.inbounds.attachClientsSelectedCount', {
              selected: selected.length,
              total: rows.length,
            })}
          </Typography.Text>
          <Table<VpnAttachCandidate>
            size="small"
            rowKey="name"
            columns={columns}
            dataSource={filteredRows}
            pagination={false}
            scroll={{ y: 280 }}
            rowSelection={{
              selectedRowKeys: selected,
              onChange: (keys) => setSelected(keys as string[]),
              preserveSelectedRowKeys: true,
            }}
          />
        </Spin>
      )}
      </Modal>
    </>
  );
}
