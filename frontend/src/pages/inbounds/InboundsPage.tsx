import { lazy, useCallback, useEffect, useMemo, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, ConfigProvider, Layout, Modal, Result, Spin, message } from 'antd';

import { setMessageInstance } from '@/utils/messageBus';
import { HttpUtil, RandomUtil } from '@/utils';
import { buildClonePayload } from '@/lib/xray/inbound-clone';
import { NODE_ELIGIBLE_PROTOCOLS } from '@/lib/xray/node-protocols';
import {
  genAmneziaWGLinks,
  genInboundLinks,
  genWireguardLinks,
  preferPublicHost,
} from '@/lib/xray/inbound-link';
import { inboundFromDb } from '@/lib/xray/inbound-from-db';
import { Protocols } from '@/schemas/primitives';
import { coerceInboundJsonField, type DBInbound } from '@/models/dbinbound';
import { useTheme } from '@/hooks/useTheme';
import { useMediaQuery } from '@/hooks/useMediaQuery';
import { useWebSocket } from '@/hooks/useWebSocket';
import { useNavigate } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';

import { keys } from '@/api/queryKeys';
import { useNodesQuery } from '@/api/queries/useNodesQuery';
import { useHostsQuery } from '@/api/queries/useHostsQuery';
import {
  useUnifiedInbounds,
  type VpnInboundKind,
} from '@/api/queries/useUnifiedInbounds';
import {
  AddInboundPickerModal,
  VpnInboundFormModal,
  type InboundKindChoice,
} from './vpn/VpnInboundModals';
import {
  deleteVpnInbound,
  fetchModuleInbound,
  fetchVpnInboundExportData,
  modulePageForKind,
  resetVpnInboundTraffic,
  setVpnInboundEnable,
} from './vpn/api';
import { VpnAttachClientsModal, VpnCloneInboundModal } from './vpn/VpnRowMenuModals';
import type { VpnRowAction } from './list/VpnRowActions';
import { withHostEndpoints } from '@/lib/hosts/host-link';
import AppSidebar from '@/layouts/AppSidebar';
import { useAdmin } from '@/pg-ui/hooks/use-admin';
import { isOwner, hasPermission } from '@/pg-ui/utils/rbac';
const TextModal = lazy(() => import('@/components/feedback/TextModal'));
import type { TextModalTab } from '@/components/feedback/TextModal';
const PromptModal = lazy(() => import('@/components/feedback/PromptModal'));

import { useInbounds } from './useInbounds';
import { InboundList } from './list';
import type { BulkDeleteSelection, DBInboundRecord } from './list/types';
import { InboundsHero, InboundsRail, InboundsStats } from './InboundsChrome';
import { LazyMount } from '@/components/utility';
const InboundFormModal = lazy(() => import('./form/InboundFormModal'));
const CloneInboundModal = lazy(() => import('./CloneInboundModal'));
const InboundInfoModal = lazy(() => import('./info/InboundInfoModal'));
const AttachClientsModal = lazy(() => import('./clients/AttachClientsModal'));
const AttachExistingClientsModal = lazy(() => import('./clients/AttachExistingClientsModal'));
const DetachClientsModal = lazy(() => import('./clients/DetachClientsModal'));
const AddClientsToGroupModal = lazy(() => import('./clients/AddClientsToGroupModal'));

type RowAction =
  | 'edit'
  | 'showInfo'
  | 'export'
  | 'subs'
  | 'clipboard'
  | 'delete'
  | 'resetTraffic'
  | 'delAllClients'
  | 'attachClients'
  | 'attachExisting'
  | 'detachClients'
  | 'addToGroup'
  | 'clone';

type GeneralAction = 'import' | 'export' | 'subs' | 'resetInbounds';

interface ClientMatchTarget {
  id?: string;
  email?: string;
  password?: string;
}

export default function InboundsPage() {
  const { t } = useTranslation();
  const { isDark, isUltra, antdThemeConfig } = useTheme();
  const { isMobile } = useMediaQuery();

  const {
    fetched,
    fetchError,
    dbInbounds,
    clientCount,
    onlineClients,
    lastOnlineMap,
    inboundSpeed,
    totals,
    expireDiff,
    trafficDiff,
    pageSize,
    subSettings,
    tgBotEnable,
    ipLimitEnable,
    refresh,
    hydrateInbound,
    applyTrafficEvent,
    applyClientStatsEvent,
  } = useInbounds();

  const [modal, modalContextHolder] = Modal.useModal();
  const [messageApi, messageContextHolder] = message.useMessage();
  useEffect(() => {
    setMessageInstance(messageApi);
  }, [messageApi]);

  const { admin } = useAdmin();
  const isOwnerAdmin = isOwner(admin);
  const canEdit = isOwnerAdmin || hasPermission(admin, 'inbounds', 'update');
  const canCreate = isOwnerAdmin || hasPermission(admin, 'inbounds', 'create');
  const canDelete = isOwnerAdmin || hasPermission(admin, 'inbounds', 'delete');
  const canResetUsage = isOwnerAdmin || hasPermission(admin, 'inbounds', 'reset_usage');

  const { nodes: nodesList, fetched: nodesFetched } = useNodesQuery();
  // MTProto share links are generated from this list, so an empty one must mean
  // "no hosts" and not "not loaded yet" — the gate below waits for it.
  const {
    hosts,
    fetched: hostsFetched,
    fetchError: hostsFetchError,
    refetch: refetchHosts,
  } = useHostsQuery();
  // A background refetch that fails while rows are still cached is not fatal.
  const hostsError = hosts.length > 0 ? '' : hostsFetchError;
  const nodesById = useMemo(() => {
    const map = new Map<number, ReturnType<typeof useNodesQuery>['nodes'][number]>();
    for (const n of nodesList || []) map.set(n.id, n);
    return map;
  }, [nodesList]);

  const hasActiveNode = useMemo(
    () => (nodesList || []).some((n) => n.enable && n.status === 'online'),
    [nodesList],
  );
  const hasNodeAttachedInbound = useMemo(
    () => (dbInbounds || []).some((ib) => ib?.nodeId != null),
    [dbInbounds],
  );
  const showNodeInfo = hasNodeAttachedInbound || hasActiveNode;

  // Ports already bound per clone target (0 = local panel, matching the
  // clients page node-filter sentinel), for the clone dialog's client-side
  // conflict pre-check.
  const clonePortsInUse = useMemo(() => {
    const map = new Map<number, Set<number>>();
    for (const ib of dbInbounds || []) {
      const key = ib.nodeId ?? 0;
      const ports = map.get(key) ?? new Set<number>();
      ports.add(ib.port);
      map.set(key, ports);
    }
    return map;
  }, [dbInbounds]);

  useWebSocket({
    traffic: applyTrafficEvent,
    client_stats: applyClientStatsEvent,
  });

  const [formOpen, setFormOpen] = useState(false);
  const [formMode, setFormMode] = useState<'add' | 'edit'>('add');
  const [formDbInbound, setFormDbInbound] = useState<DBInbound | null>(null);

  const [infoOpen, setInfoOpen] = useState(false);
  const [infoDbInbound, setInfoDbInbound] = useState<DBInbound | null>(null);
  const [infoClientIndex, setInfoClientIndex] = useState(0);

  const [attachOpen, setAttachOpen] = useState(false);
  const [attachSource, setAttachSource] = useState<DBInbound | null>(null);
  const [attachExistingOpen, setAttachExistingOpen] = useState(false);
  const [attachExistingTarget, setAttachExistingTarget] = useState<DBInbound | null>(null);
  const [detachOpen, setDetachOpen] = useState(false);
  const [detachSource, setDetachSource] = useState<DBInbound | null>(null);

  const [groupOpen, setGroupOpen] = useState(false);
  const [groupSource, setGroupSource] = useState<DBInbound | null>(null);

  const [cloneOpen, setCloneOpen] = useState(false);
  const [cloneSource, setCloneSource] = useState<DBInbound | null>(null);

  const [textOpen, setTextOpen] = useState(false);
  const [textTitle, setTextTitle] = useState('');
  const [textContent, setTextContent] = useState('');
  const [textFileName, setTextFileName] = useState('');
  const [textJson, setTextJson] = useState(false);
  const [textTabs, setTextTabs] = useState<TextModalTab[] | undefined>(undefined);

  const [promptOpen, setPromptOpen] = useState(false);
  const [promptTitle, setPromptTitle] = useState('');
  const [promptOkText, setPromptOkText] = useState('OK');
  const [promptType, setPromptType] = useState<'textarea' | 'input'>('textarea');
  const [promptInitial, setPromptInitial] = useState('');
  const [promptJson, setPromptJson] = useState(false);
  const [promptLoading, setPromptLoading] = useState(false);
  const [promptHandler, setPromptHandler] = useState<
    ((value: string) => Promise<boolean | void> | boolean | void) | null
  >(null);

  const hostOverrideFor = useCallback(
    (dbInbound: DBInbound | null) => {
      if (!dbInbound || dbInbound.nodeId == null) return '';
      return nodesById.get(dbInbound.nodeId)?.address || '';
    },
    [nodesById],
  );

  const infoNodeAddress = useMemo(
    () => hostOverrideFor(infoDbInbound),
    [infoDbInbound, hostOverrideFor],
  );

  const openText = useCallback(
    (opts: {
      title: string;
      content: string;
      fileName?: string;
      json?: boolean;
      tabs?: TextModalTab[];
    }) => {
      setTextTitle(opts.title);
      setTextContent(opts.content);
      setTextFileName(opts.fileName || '');
      setTextJson(opts.json || false);
      setTextTabs(opts.tabs);
      setTextOpen(true);
    },
    [],
  );

  const openPrompt = useCallback(
    (opts: {
      title: string;
      okText?: string;
      type?: 'textarea' | 'input';
      value?: string;
      json?: boolean;
      confirm: (value: string) => Promise<boolean | void> | boolean | void;
    }) => {
      setPromptTitle(opts.title);
      setPromptOkText(opts.okText || t('confirm'));
      setPromptType(opts.type || 'textarea');
      setPromptInitial(opts.value || '');
      setPromptJson(opts.json || false);
      setPromptHandler(() => opts.confirm);
      setPromptOpen(true);
    },
    [t],
  );

  const onPromptConfirm = useCallback(
    async (value: string) => {
      if (!promptHandler) {
        setPromptOpen(false);
        return;
      }
      setPromptLoading(true);
      try {
        const ok = await promptHandler(value);
        if (ok !== false) setPromptOpen(false);
      } finally {
        setPromptLoading(false);
      }
    },
    [promptHandler],
  );

  const projectChildThroughMaster = useCallback(
    (child: DBInbound, master: DBInbound): DBInbound => {
      const projected = JSON.parse(JSON.stringify(child)) as DBInbound;
      projected.listen = master.listen;
      projected.port = master.port;
      const masterStream = coerceInboundJsonField(master.streamSettings) as Record<string, unknown>;
      const childStream = {
        ...(coerceInboundJsonField(child.streamSettings) as Record<string, unknown>),
      };
      childStream.security = masterStream.security;
      childStream.tlsSettings = masterStream.tlsSettings;
      childStream.realitySettings = masterStream.realitySettings;
      childStream.externalProxy = masterStream.externalProxy;
      projected.streamSettings = JSON.stringify(childStream);
      const Ctor = child.constructor as new (data: DBInbound) => DBInbound;
      return new Ctor(projected);
    },
    [],
  );

  const checkFallback = useCallback(
    (dbInbound: DBInbound): DBInbound => {
      const parent = dbInbound?.fallbackParent;
      if (parent?.masterId) {
        const master = dbInbounds.find((ib) => ib.id === parent.masterId);
        if (master) return projectChildThroughMaster(dbInbound, master);
      }
      if (!dbInbound?.listen?.startsWith?.('@')) return dbInbound;
      for (const candidate of dbInbounds) {
        if (candidate.id === dbInbound.id) continue;
        if (!['trojan', 'vless'].includes(candidate.protocol)) continue;
        const candStream = coerceInboundJsonField(candidate.streamSettings) as { network?: string };
        if (candStream.network !== 'tcp') continue;
        const candSettings = coerceInboundJsonField(candidate.settings) as {
          fallbacks?: { dest?: string }[];
        };
        const fallbacks = candSettings.fallbacks || [];
        if (!fallbacks.find((f) => f.dest === dbInbound.listen)) continue;
        return projectChildThroughMaster(dbInbound, candidate);
      }
      return dbInbound;
    },
    [dbInbounds, projectChildThroughMaster],
  );

  const findClientIndex = useCallback((dbInbound: DBInbound, client: ClientMatchTarget | null) => {
    if (!client) return 0;
    const settings = coerceInboundJsonField(dbInbound.settings) as {
      clients?: ClientMatchTarget[];
    };
    const clients = settings.clients || [];
    const idx = clients.findIndex((c) => {
      if (!c) return false;
      switch (dbInbound.protocol) {
        case 'trojan':
        case 'shadowsocks':
        case 'masque':
          return c.password === client.password && c.email === client.email;
        default:
          return c.id === client.id && c.email === client.email;
      }
    });
    return idx >= 0 ? idx : 0;
  }, []);

  const exportInboundLinks = useCallback(
    (dbInbound: DBInbound) => {
      const projected = checkFallback(dbInbound);
      const hostOverride = hostOverrideFor(dbInbound);
      const fallbackHostname = preferPublicHost(window.location.hostname, subSettings.publicHost);
      const genInput = {
        inbound: withHostEndpoints(
          inboundFromDb(projected),
          dbInbound.id,
          hosts,
          hostOverride,
          fallbackHostname,
        ),
        remark: projected.remark,
        hostOverride,
        fallbackHostname,
      };
      const content = genInboundLinks(genInput);
      const tabs: TextModalTab[] | undefined = projected.isWireguard
        ? [
            { key: 'config', label: t('pages.clients.config'), content },
            {
              key: 'links',
              label: t('pages.clients.tabLinks'),
              content: genWireguardLinks(genInput),
            },
          ]
        : projected.protocol === Protocols.AMNEZIAWG
          ? [
              { key: 'config', label: t('pages.clients.config'), content },
              {
                key: 'links',
                label: t('pages.clients.tabLinks'),
                content: genAmneziaWGLinks(genInput),
              },
            ]
          : undefined;
      openText({
        title: t('pages.inbounds.exportLinksTitle'),
        content,
        fileName: projected.remark || 'inbound',
        tabs,
      });
    },
    [checkFallback, hostOverrideFor, hosts, subSettings.publicHost, openText, t],
  );

  const exportInboundClipboard = useCallback(
    (dbInbound: DBInbound) => {
      openText({
        title: t('pages.inbounds.inboundJsonTitle'),
        content: JSON.stringify(dbInbound, null, 2),
        json: true,
      });
    },
    [openText, t],
  );

  const exportInboundSubs = useCallback(
    (dbInbound: DBInbound) => {
      const settings = coerceInboundJsonField(dbInbound.settings) as {
        clients?: { subId?: string }[];
      };
      const clients = settings.clients || [];
      const subLinks: string[] = [];
      const subBase = subSettings.subURI
        ? (subSettings.subURI.endsWith('/') ? subSettings.subURI : `${subSettings.subURI}/`)
        : '';
      for (const c of clients) {
        if (c.subId && subBase) {
          subLinks.push(subBase + c.subId);
        }
      }
      openText({
        title: t('pages.inbounds.exportSubsTitle'),
        content: [...new Set(subLinks)].join('\n'),
        fileName: `${dbInbound.remark || 'inbound'}-Subs`,
      });
    },
    [subSettings, openText, t],
  );

  const exportAllLinks = useCallback(async () => {
    const msg = await HttpUtil.get('/panel/api/inbounds/allLinks');
    const links = msg?.success && Array.isArray(msg.obj) ? (msg.obj as string[]) : [];
    openText({
      title: t('pages.inbounds.exportAllLinksTitle'),
      content: links.join('\r\n'),
      fileName: t('pages.inbounds.exportAllLinksFileName'),
    });
  }, [openText, t]);

  const exportAllSubs = useCallback(async () => {
    const hydrated = await Promise.all(
      dbInbounds.map((ib) => hydrateInbound(ib.id).then((r) => r ?? ib)),
    );
    const out: string[] = [];
    for (const ib of hydrated) {
      const settings = coerceInboundJsonField(ib.settings) as { clients?: { subId?: string }[] };
      const clients = settings.clients || [];
      const subBase = subSettings.subURI
        ? (subSettings.subURI.endsWith('/') ? subSettings.subURI : `${subSettings.subURI}/`)
        : '';
      for (const c of clients) {
        if (c.subId && subBase) {
          out.push(subBase + c.subId);
        }
      }
    }
    openText({
      title: t('pages.inbounds.exportAllSubsTitle'),
      content: [...new Set(out)].join('\r\n'),
      fileName: t('pages.inbounds.exportAllSubsFileName'),
    });
  }, [dbInbounds, hydrateInbound, subSettings, openText, t]);

  const importInbound = useCallback(() => {
    openPrompt({
      title: t('pages.inbounds.importInbound'),
      okText: t('pages.inbounds.import'),
      type: 'textarea',
      value: '',
      json: true,
      confirm: async (value) => {
        const msg = await HttpUtil.post('/panel/api/inbounds/import', { data: value });
        if (msg?.success) {
          await refresh();
          return true;
        }
        return false;
      },
    });
  }, [openPrompt, refresh, t]);

  const onAddInbound = useCallback(() => {
    if (!canCreate) return;
    setFormMode('add');
    setFormDbInbound(null);
    setFormOpen(true);
  }, [canCreate]);

  // --- Unified inbound creation (Ovira model): one Add action, kind first.
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  // The merged list is read-only and the backend gates VPN kinds by each
  // module's read permission, so fetch it for every viewer of this page —
  // not just admins who may also create/edit Xray inbounds.
  const { vpnInbounds } = useUnifiedInbounds();
  const [pickerOpen, setPickerOpen] = useState(false);
  const [vpnForm, setVpnForm] = useState<{ kind: VpnInboundKind; editingId: number | null } | null>(
    null,
  );

  const refreshVpnInbounds = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: keys.inbounds.unified() });
  }, [queryClient]);

  const onPickInboundKind = useCallback(
    (kind: InboundKindChoice) => {
      setPickerOpen(false);
      if (kind === 'xray') {
        onAddInbound();
        return;
      }
      setVpnForm({ kind, editingId: null });
    },
    [onAddInbound],
  );

  const [vpnCloneSource, setVpnCloneSource] = useState<DBInboundRecord | null>(null);
  const [vpnAttachTarget, setVpnAttachTarget] = useState<DBInboundRecord | null>(null);

  // Ports bound on this host across both row families, for the VPN
  // clone dialog's client-side conflict pre-check (the backend
  // re-validates against the registry).
  const vpnClonePortsInUse = useMemo(() => {
    const set = new Set<number>();
    for (const ib of dbInbounds || []) if (ib.port > 0) set.add(ib.port);
    for (const row of vpnInbounds || []) if (row.port > 0) set.add(row.port);
    return set;
  }, [dbInbounds, vpnInbounds]);

  const onVpnRowAction = useCallback(
    ({ key, dbInbound }: { key: VpnRowAction; dbInbound: DBInboundRecord }) => {
      const kind = dbInbound.vpnKind;
      if (!kind) return;
      if (key === 'manage') {
        navigate(modulePageForKind(kind));
        return;
      }
      if (!isOwnerAdmin) return;
      if (key === 'edit') {
        setVpnForm({ kind, editingId: dbInbound.id });
        return;
      }
      if (key === 'export' || key === 'subs') {
        void (async () => {
          try {
            const entries = await fetchVpnInboundExportData(kind, dbInbound.id);
            if (key === 'export') {
              openText({
                title: t('pages.inbounds.exportLinksTitle'),
                content: entries.map((e) => e.configUrl).join('\n'),
                fileName: dbInbound.remark || 'inbound',
              });
            } else {
              openText({
                title: t('pages.inbounds.exportSubsTitle'),
                content: [...new Set(entries.map((e) => e.subUrl))].join('\n'),
                fileName: `${dbInbound.remark || 'inbound'}-Subs`,
              });
            }
          } catch (e) {
            messageApi.error(
              e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'),
            );
          }
        })();
        return;
      }
      if (key === 'clipboard') {
        void (async () => {
          try {
            const row = await fetchModuleInbound(kind, dbInbound.id);
            if (!row) throw new Error(t('pages.inbounds.unified.msgFailed'));
            let settings: unknown = row.settings || '';
            if (typeof settings === 'string' && settings) {
              try {
                settings = JSON.parse(settings);
              } catch {
                /* keep the raw string */
              }
            }
            openText({
              title: t('pages.inbounds.inboundJsonTitle'),
              content: JSON.stringify(
                {
                  kind,
                  name: row.name,
                  remark: row.remark || '',
                  port: row.port || 0,
                  proto: row.proto || '',
                  subnet: row.subnet || '',
                  remoteHost: row.remoteHost || '',
                  remotePort: row.remotePort || 0,
                  settings,
                  scope: kind === 'openvpn' ? 'inbound' : (row.scope ?? ''),
                  isDefault: !!row.isDefault,
                },
                null,
                2,
              ),
              json: true,
            });
          } catch (e) {
            messageApi.error(
              e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'),
            );
          }
        })();
        return;
      }
      if (key === 'resetTraffic') {
        modal.confirm({
          title: t('pages.inbounds.resetConfirmTitle', { remark: dbInbound.remark }),
          content: t('pages.inbounds.resetConfirmContent'),
          okText: t('reset'),
          cancelText: t('cancel'),
          onOk: async () => {
            try {
              await resetVpnInboundTraffic(kind, dbInbound.id);
              refreshVpnInbounds();
              void refresh();
            } catch (e) {
              messageApi.error(
                e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'),
              );
            }
          },
        });
        return;
      }
      if (key === 'clone') {
        setVpnCloneSource(dbInbound);
        return;
      }
      if (key === 'attachExisting') {
        setVpnAttachTarget(dbInbound);
        return;
      }
      if (key === 'delete') {
        modal.confirm({
          title: t('pages.inbounds.unified.deleteConfirm'),
          okText: t('delete'),
          cancelText: t('cancel'),
          okButtonProps: { danger: true },
          onOk: async () => {
            try {
              await deleteVpnInbound(kind, dbInbound.id);
              messageApi.success(t('pages.inbounds.unified.msgDeleted'));
              refreshVpnInbounds();
            } catch (e) {
              messageApi.error(
                e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'),
              );
            }
          },
        });
      }
    },
    [isOwnerAdmin, modal, navigate, refreshVpnInbounds, refresh, openText, messageApi, t],
  );

  const onVpnSwitchEnable = useCallback(
    async (dbInbound: DBInboundRecord, next: boolean) => {
      const kind = dbInbound.vpnKind;
      if (!kind || !isOwnerAdmin) return;
      try {
        await setVpnInboundEnable(kind, dbInbound.id, next);
        refreshVpnInbounds();
      } catch (e) {
        messageApi.error(e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'));
        refreshVpnInbounds();
      }
    },
    [isOwnerAdmin, refreshVpnInbounds, messageApi, t],
  );

  const openEdit = useCallback((dbInbound: DBInbound) => {
    if (!canEdit) return;
    setFormMode('edit');
    setFormDbInbound(dbInbound);
    setFormOpen(true);
  }, [canEdit]);

  const confirmDelete = useCallback(
    (dbInbound: DBInbound) => {
      if (!canDelete) return;
      modal.confirm({
        title: t('pages.inbounds.deleteConfirmTitle', { remark: dbInbound.remark }),
        content: t('pages.inbounds.deleteConfirmContent'),
        okText: t('delete'),
        okType: 'danger',
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await HttpUtil.post(`/panel/api/inbounds/del/${dbInbound.id}`);
          if (msg?.success) {
            messageApi.success(t('pages.inbounds.unified.msgDeleted'));
            await refresh();
          } else {
            messageApi.error(msg?.msg || t('pages.inbounds.unified.msgFailed'));
          }
        },
      });
    },
    [canDelete, modal, refresh, t],
  );

  const confirmBulkDelete = useCallback(
    (selection: BulkDeleteSelection) =>
      new Promise<boolean>((resolve) => {
        const total = selection.xrayIds.length + selection.vpnRows.length;
        if (total === 0 || (!canDelete && !isOwnerAdmin)) {
          resolve(false);
          return;
        }
        modal.confirm({
          title: t('pages.inbounds.bulkDeleteConfirmTitle', { count: total }),
          content: t('pages.inbounds.bulkDeleteConfirmContent'),
          okText: t('delete'),
          okType: 'danger',
          cancelText: t('cancel'),
          onOk: async () => {
            let ok = 0;
            const failures: string[] = [];
            // Xray rows go through the bulk endpoint, as before.
            if (selection.xrayIds.length > 0) {
              const msg = await HttpUtil.post(
                '/panel/api/inbounds/bulkDel',
                { ids: selection.xrayIds },
                { headers: { 'Content-Type': 'application/json' } },
              );
              const obj = (msg?.obj ?? {}) as {
                deleted?: number;
                skipped?: { id: number; reason: string }[];
              };
              ok += obj.deleted ?? 0;
              for (const s of obj.skipped ?? []) failures.push(s.reason);
              if (!msg?.success && (obj.deleted ?? 0) === 0) {
                failures.push(msg?.msg ?? t('pages.inbounds.unified.msgFailed'));
              }
            }
            // VPN rows have no bulk endpoint: delete each through its
            // own module endpoint. Defaults are deletable like any
            // other inbound (the registry promotes a successor, or
            // leaves the kind empty when none remains).
            for (const row of selection.vpnRows) {
              try {
                await deleteVpnInbound(row.kind, row.id);
                ok++;
              } catch (e) {
                failures.push(
                  e instanceof Error ? e.message : t('pages.inbounds.unified.msgFailed'),
                );
              }
            }
            if (failures.length === 0) {
              messageApi.success(t('pages.inbounds.toasts.bulkDeleted', { count: ok }));
            } else {
              const base = t('pages.inbounds.toasts.bulkDeletedMixed', {
                ok,
                failed: failures.length,
              });
              messageApi.warning(failures[0] ? `${base} — ${failures[0]}` : base);
            }
            await refresh();
            refreshVpnInbounds();
            resolve(true);
          },
          onCancel: () => resolve(false),
        });
      }),
    [canDelete, isOwnerAdmin, modal, refresh, refreshVpnInbounds, t, messageApi],
  );

  const confirmResetTraffic = useCallback(
    (dbInbound: DBInbound) => {
      if (!canResetUsage) return;
      modal.confirm({
        title: t('pages.inbounds.resetConfirmTitle', { remark: dbInbound.remark }),
        content: t('pages.inbounds.resetConfirmContent'),
        okText: t('reset'),
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await HttpUtil.post(`/panel/api/inbounds/${dbInbound.id}/resetTraffic`);
          if (msg?.success) await refresh();
        },
      });
    },
    [canResetUsage, modal, refresh, t],
  );

  const confirmDelAllClients = useCallback(
    (dbInbound: DBInbound) => {
      if (!canDelete) return;
      const count = clientCount[dbInbound.id]?.clients || 0;
      modal.confirm({
        title: t('pages.inbounds.delAllClientsConfirmTitle', { remark: dbInbound.remark, count }),
        content: t('pages.inbounds.delAllClientsConfirmContent'),
        okText: t('delete'),
        okType: 'danger',
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await HttpUtil.post(`/panel/api/inbounds/${dbInbound.id}/delAllClients`);
          if (msg?.success) await refresh();
        },
      });
    },
    [canDelete, modal, refresh, t, clientCount],
  );

  const confirmClone = useCallback(
    (dbInbound: DBInbound) => {
      if (!canCreate) return;
      // Node-eligible protocol with at least one deployable node → open the
      // target picker; anything else keeps the original one-click local clone.
      if (
        NODE_ELIGIBLE_PROTOCOLS[dbInbound.protocol] &&
        (nodesList || []).some((n) => n.enable && n.status === 'online')
      ) {
        setCloneSource(dbInbound);
        setCloneOpen(true);
        return;
      }
      modal.confirm({
        title: t('pages.inbounds.cloneConfirmTitle', { remark: dbInbound.remark }),
        content: t('pages.inbounds.cloneConfirmContent'),
        okText: t('pages.inbounds.clone'),
        cancelText: t('cancel'),
        onOk: async () => {
          const msg = await HttpUtil.post(
            '/panel/api/inbounds/add',
            buildClonePayload(dbInbound, RandomUtil.randomInteger(10000, 60000), null),
          );
          if (msg?.success) await refresh();
        },
      });
    },
    [canCreate, modal, nodesList, refresh, t],
  );

  const onGeneralAction = useCallback(
    (key: GeneralAction) => {
      switch (key) {
        case 'import':
          if (canCreate) importInbound();
          break;
        case 'export':
          if (canEdit) exportAllLinks();
          break;
        case 'subs':
          if (canEdit) exportAllSubs();
          break;
        case 'resetInbounds':
          if (!canResetUsage) return;
          modal.confirm({
            title: t('pages.inbounds.resetAllTrafficTitle'),
            okText: t('reset'),
            cancelText: t('cancel'),
            onOk: async () => {
              const msg = await HttpUtil.post('/panel/api/inbounds/resetAllTraffics');
              if (msg?.success) await refresh();
            },
          });
          break;
        default:
          messageApi.info(`General action "${key}" — coming in a later 5f subphase`);
      }
    },
    [canCreate, canResetUsage, modal, importInbound, exportAllLinks, exportAllSubs, refresh, messageApi, t],
  );

  const totalClients = useMemo(
    () => Object.values(clientCount).reduce((sum, entry) => sum + (entry?.clients || 0), 0),
    [clientCount],
  );

  const vpnClientTotal = useMemo(
    () => (vpnInbounds || []).reduce((sum, row) => sum + (row.clientCount ?? 0), 0),
    [vpnInbounds],
  );

  // Hero/stats/rail must count the same merged list the table renders:
  // Xray rows from the live pipeline plus the VPN registry rows.
  const mergedStatsInbounds = useMemo(
    () => [
      ...dbInbounds,
      ...vpnInbounds.map((row) => ({
        id: row.id,
        enable: row.enable,
        up: row.up ?? 0,
        down: row.down ?? 0,
        total: 0,
      })),
    ],
    [dbInbounds, vpnInbounds],
  );

  const mergedRailInbounds = useMemo(
    () => [
      ...dbInbounds,
      ...vpnInbounds.map((row) => ({
        id: row.id,
        protocol: row.kind,
        port: row.remotePort || row.port,
        remark: row.remark || row.name,
        enable: row.enable,
      })),
    ],
    [dbInbounds, vpnInbounds],
  );

  const onRowAction = useCallback(
    async ({ key, dbInbound }: { key: RowAction; dbInbound: DBInbound }) => {
      if (
        (key === 'edit' ||
          key === 'subs' ||
          key === 'clipboard' ||
          key === 'showInfo' ||
          key === 'export') &&
        !canEdit
      )
        return;
      if (key === 'clone' && !canCreate) return;
      if (key === 'delete' && !canDelete) return;
      if (key === 'delAllClients' && !canDelete) return;
      if (key === 'resetTraffic' && !canResetUsage) return;
      if (
        (key === 'attachClients' ||
          key === 'attachExisting' ||
          key === 'detachClients' ||
          key === 'addToGroup') &&
        !canEdit
      )
        return;

      // Actions that touch per-client secrets (uuid, password, flow, ...) need
      // the full payload that the slim list view does not ship. Hydrate first
      // and then operate on the rehydrated record.
      const hydratingKeys: RowAction[] = [
        'edit',
        'showInfo',
        'export',
        'subs',
        'clipboard',
        'clone',
        'attachClients',
        'addToGroup',
      ];
      let target = dbInbound;
      if (hydratingKeys.includes(key)) {
        const hydrated = await hydrateInbound(dbInbound.id);
        if (hydrated) target = hydrated;
      }
      switch (key) {
        case 'edit':
          openEdit(target);
          break;
        case 'showInfo':
          setInfoDbInbound(checkFallback(target));
          setInfoClientIndex(findClientIndex(target, null));
          setInfoOpen(true);
          break;
        case 'export':
          exportInboundLinks(target);
          break;
        case 'subs':
          exportInboundSubs(target);
          break;
        case 'clipboard':
          exportInboundClipboard(target);
          break;
        case 'delete':
          confirmDelete(target);
          break;
        case 'resetTraffic':
          confirmResetTraffic(target);
          break;
        case 'delAllClients':
          confirmDelAllClients(target);
          break;
        case 'attachClients':
          setAttachSource(target);
          setAttachOpen(true);
          break;
        case 'attachExisting':
          setAttachExistingTarget(target);
          setAttachExistingOpen(true);
          break;
        case 'detachClients':
          setDetachSource(target);
          setDetachOpen(true);
          break;
        case 'addToGroup':
          setGroupSource(target);
          setGroupOpen(true);
          break;
        case 'clone':
          confirmClone(target);
          break;
        default:
          messageApi.info(`Action "${key}" — coming in a later 5f subphase`);
      }
    },
    [
      hydrateInbound,
      openEdit,
      checkFallback,
      findClientIndex,
      exportInboundLinks,
      exportInboundSubs,
      exportInboundClipboard,
      confirmDelete,
      confirmResetTraffic,
      confirmDelAllClients,
      confirmClone,
      messageApi,
      canEdit,
      canCreate,
      canDelete,
      canResetUsage,
    ],
  );

  return (
    <ConfigProvider theme={antdThemeConfig}>
      {messageContextHolder}
      {modalContextHolder}
      <Layout className={`inbounds-page${isDark ? ' is-dark' : ''}${isUltra ? ' is-ultra' : ''}`}>
        <AppSidebar />

        <Layout className="content-shell">
          <Layout.Content id="content-layout" className="content-area">
            <Spin
              spinning={!fetched || !hostsFetched}
              delay={200}
              description={t('loading')}
              size="large"
            >
              {!fetched || !hostsFetched ? (
                <div className="loading-spacer" />
              ) : fetchError || hostsError ? (
                <Result
                  status="error"
                  title={t('somethingWentWrong')}
                  subTitle={fetchError || hostsError}
                  extra={
                    <Button
                      type="primary"
                      onClick={() => {
                        void refresh();
                        void refetchHosts();
                      }}
                    >
                      {t('refresh')}
                    </Button>
                  }
                />
              ) : (
                <div className="nc-page inbounds-cyber-page">
                  <InboundsHero count={dbInbounds.length + vpnInbounds.length} />

                  <InboundsStats
                    dbInbounds={mergedStatsInbounds as never}
                    totals={totals}
                    clients={totalClients + vpnClientTotal}
                    online={onlineClients.length}
                  />

                  <div className="inbounds-main-block">
                    <InboundList
                      dbInbounds={dbInbounds}
                      clientCount={clientCount}
                      onlineClients={onlineClients}
                      lastOnlineMap={lastOnlineMap}
                      inboundSpeed={inboundSpeed}
                      expireDiff={expireDiff}
                      trafficDiff={trafficDiff}
                      pageSize={pageSize}
                      isMobile={isMobile}
                      subEnable={subSettings.enable}
                      nodesById={nodesById}
                      hasActiveNode={showNodeInfo}
                      hosts={hosts}
                      onAddInbound={() => canCreate && setPickerOpen(true)}
                      onGeneralAction={onGeneralAction}
                      onRowAction={({ key, dbInbound }) =>
                        onRowAction({ key, dbInbound: dbInbound as unknown as DBInbound })
                      }
                      onBulkDelete={confirmBulkDelete}
                      canEdit={canEdit}
                      canCreate={canCreate}
                      canDelete={canDelete}
                      canResetUsage={canResetUsage}
                      vpnInbounds={vpnInbounds}
                      canManageVpn={isOwnerAdmin}
                      onVpnRowAction={onVpnRowAction}
                      onVpnSwitchEnable={onVpnSwitchEnable}
                    />
                  </div>

                  <InboundsRail
                    dbInbounds={mergedRailInbounds as never}
                    totals={totals}
                    online={onlineClients.length}
                  />
                </div>
              )}
            </Spin>
          </Layout.Content>
        </Layout>

        <AddInboundPickerModal
          open={pickerOpen}
          l2tpExists={vpnInbounds.some((row) => row.kind === 'l2tp')}
          onClose={() => setPickerOpen(false)}
          onPick={onPickInboundKind}
        />
        <LazyMount when={vpnForm != null}>
          {vpnForm && (
            <VpnInboundFormModal
              open
              kind={vpnForm.kind}
              editingId={vpnForm.editingId}
              onClose={() => setVpnForm(null)}
              onSaved={refreshVpnInbounds}
            />
          )}
        </LazyMount>
        <LazyMount when={vpnCloneSource != null}>
          {vpnCloneSource?.vpnKind && (
            <VpnCloneInboundModal
              open
              kind={vpnCloneSource.vpnKind}
              source={vpnCloneSource}
              portsInUse={vpnClonePortsInUse}
              onClose={() => setVpnCloneSource(null)}
              onCloned={refreshVpnInbounds}
            />
          )}
        </LazyMount>
        <LazyMount when={vpnAttachTarget != null}>
          {vpnAttachTarget?.vpnKind && (
            <VpnAttachClientsModal
              open
              kind={vpnAttachTarget.vpnKind}
              target={vpnAttachTarget}
              onClose={() => setVpnAttachTarget(null)}
              onAttached={refreshVpnInbounds}
            />
          )}
        </LazyMount>

        <LazyMount when={formOpen}>
          <InboundFormModal
            open={formOpen}
            onClose={() => setFormOpen(false)}
            onSaved={refresh}
            mode={formMode}
            dbInbound={formDbInbound}
            dbInbounds={dbInbounds}
            availableNodes={nodesList}
            availableNodesFetched={nodesFetched}
          />
        </LazyMount>
        <LazyMount when={infoOpen}>
          <InboundInfoModal
            open={infoOpen}
            onClose={() => setInfoOpen(false)}
            dbInbound={infoDbInbound}
            clientIndex={infoClientIndex}
            expireDiff={expireDiff}
            trafficDiff={trafficDiff}
            ipLimitEnable={ipLimitEnable}
            tgBotEnable={tgBotEnable}
            subSettings={subSettings}
            hosts={hosts}
            lastOnlineMap={lastOnlineMap}
            nodeAddress={infoNodeAddress}
          />
        </LazyMount>
        <LazyMount when={attachOpen}>
          <AttachClientsModal
            open={attachOpen}
            onClose={() => setAttachOpen(false)}
            onAttached={refresh}
            source={attachSource}
            dbInbounds={dbInbounds}
          />
        </LazyMount>
        <LazyMount when={attachExistingOpen}>
          <AttachExistingClientsModal
            open={attachExistingOpen}
            onClose={() => setAttachExistingOpen(false)}
            onAttached={refresh}
            target={attachExistingTarget}
          />
        </LazyMount>
        <LazyMount when={detachOpen}>
          <DetachClientsModal
            open={detachOpen}
            onClose={() => setDetachOpen(false)}
            onDetached={refresh}
            source={detachSource}
          />
        </LazyMount>
        <LazyMount when={groupOpen}>
          <AddClientsToGroupModal
            open={groupOpen}
            onClose={() => setGroupOpen(false)}
            onAdded={refresh}
            source={groupSource}
          />
        </LazyMount>
        <LazyMount when={cloneOpen}>
          <CloneInboundModal
            open={cloneOpen}
            onClose={() => setCloneOpen(false)}
            onCloned={refresh}
            dbInbound={cloneSource}
            nodes={nodesList || []}
            portsInUse={clonePortsInUse}
          />
        </LazyMount>

        <LazyMount when={textOpen}>
          <TextModal
            open={textOpen}
            onClose={() => setTextOpen(false)}
            title={textTitle}
            content={textContent}
            fileName={textFileName}
            json={textJson}
            tabs={textTabs}
          />
        </LazyMount>
        <LazyMount when={promptOpen}>
          <PromptModal
            open={promptOpen}
            onClose={() => setPromptOpen(false)}
            title={promptTitle}
            okText={promptOkText}
            type={promptType}
            initialValue={promptInitial}
            loading={promptLoading}
            json={promptJson}
            onConfirm={onPromptConfirm}
          />
        </LazyMount>
      </Layout>
    </ConfigProvider>
  );
}
