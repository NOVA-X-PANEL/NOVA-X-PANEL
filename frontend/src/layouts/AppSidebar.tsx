import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ComponentType, CSSProperties } from 'react';
import { useLocation, useNavigate } from 'react-router';
import { useTranslation } from 'react-i18next';
import { Drawer, Layout, Menu } from 'antd';
import type { MenuProps } from 'antd';
import {
  ApiOutlined,
  ApartmentOutlined,
  CloseOutlined,
  CloudServerOutlined,
  ClusterOutlined,
  UserSwitchOutlined,
  SafetyCertificateOutlined,
  CodeOutlined,
  DashboardOutlined,
  DatabaseOutlined,
  DiscordOutlined,
  ExportOutlined,
  GithubOutlined,
  GlobalOutlined,
  HeartOutlined,
  ImportOutlined,
  LogoutOutlined,
  MailOutlined,
  MenuOutlined,
  MessageOutlined,
  MoonFilled,
  MoonOutlined,
  PushpinFilled,
  PushpinOutlined,
  ReadOutlined,
  SafetyOutlined,
  SettingOutlined,
  ShoppingCartOutlined,
  SunOutlined,
  SwapOutlined,
  TagsOutlined,
  TeamOutlined,
  ThunderboltOutlined,
  ToolOutlined,
  KeyOutlined,
} from '@ant-design/icons';

import { HttpUtil, TimeFormatter } from '@/utils';
import { formatPanelVersion } from '@/lib/panel-version';
import { pauseAnimationsUntilLeave, useTheme } from '@/hooks/useTheme';
import { useAllSettings } from '@/api/queries/useAllSettings';
import { clearAdminCache, useAdmin } from '@/pg-ui/hooks/use-admin';
import { canAccessRoute } from '@/pg-ui/utils/rbac';
import NeonLandscape from '@/components/NeonLandscape';
import { useStatusQuery } from '@/api/queries/useStatusQuery';
import { preloadRoute } from '@/utils/routePreload';
import './AppSidebar.css';

const DONATE_URL = 'https://reymit.ir/nova-x';
const DOCS_URL = 'https://github.com/NOVA-X-PANEL/NOVA-X-PANEL#readme';
const REPO_URL = 'https://github.com/NOVA-X-PANEL/NOVA-X-PANEL';
const LOGOUT_KEY = '__logout__';
const RAIL_WIDTH = 72;
const SIDER_WIDTH = 220;
const SIDEBAR_PINNED_KEY = 'sidebar-pinned';

let hoveredAcrossRemounts = false;

type IconName =
  | 'dashboard'
  | 'inbound'
  | 'team'
  | 'groups'
  | 'setting'
  | 'tool'
  | 'cluster'
  | 'hashem'
  | 'openvpn'
  | 'openconnect'
  | 'l2tp'
  | 'telegramShop'
  | 'admins'
  | 'roles'
  | 'hosts'
  | 'logout'
  | 'apidocs'
  | 'apikey'
  | 'outbound'
  | 'routing';

const iconByName: Record<IconName, ComponentType> = {
  dashboard: DashboardOutlined,
  inbound: ImportOutlined,
  team: TeamOutlined,
  groups: TagsOutlined,
  setting: SettingOutlined,
  tool: ToolOutlined,
  cluster: ClusterOutlined,
  hashem: ThunderboltOutlined,
  openvpn: SafetyOutlined,
  openconnect: SafetyCertificateOutlined,
  l2tp: GlobalOutlined,
  telegramShop: ShoppingCartOutlined,
  admins: UserSwitchOutlined,
  roles: SafetyCertificateOutlined,
  hosts: GlobalOutlined,
  logout: LogoutOutlined,
  apidocs: ApiOutlined,
  apikey: KeyOutlined,
  outbound: ExportOutlined,
  routing: SwapOutlined,
};

function DonateButton({ ariaLabel }: { ariaLabel: string }) {
  return (
    <a
      href={DONATE_URL}
      target="_blank"
      rel="noopener noreferrer"
      className="sidebar-donate"
      aria-label={ariaLabel}
      title={ariaLabel}
    >
      <HeartOutlined />
    </a>
  );
}

function DocsButton({ ariaLabel }: { ariaLabel: string }) {
  return (
    <a
      href={DOCS_URL}
      target="_blank"
      rel="noopener noreferrer"
      className="sidebar-docs"
      aria-label={ariaLabel}
      title={ariaLabel}
    >
      <ReadOutlined />
    </a>
  );
}

function VersionBadge({ version, collapsed }: { version: string; collapsed?: boolean }) {
  if (!version) return null;
  const label = formatPanelVersion(version);
  return (
    <a
      href={REPO_URL}
      target="_blank"
      rel="noopener noreferrer"
      className="sider-version"
      aria-label={`GitHub ${label}`}
      title={label}
    >
      <GithubOutlined />
      {!collapsed && <span className="sider-version-text">{label}</span>}
    </a>
  );
}

function ThemeCycleButton({
  id,
  isDark,
  isUltra,
  onCycle,
  ariaLabel,
}: {
  id: string;
  isDark: boolean;
  isUltra: boolean;
  onCycle: () => void;
  ariaLabel: string;
}) {
  const icon = !isDark ? <SunOutlined /> : !isUltra ? <MoonOutlined /> : <MoonFilled />;
  return (
    <button
      id={id}
      type="button"
      className="sidebar-theme-cycle"
      aria-label={ariaLabel}
      title={ariaLabel}
      onClick={onCycle}
    >
      {icon}
    </button>
  );
}

// Default to expanded so the shell matches the Neon Console reference out of the
// box; a stored choice still wins, so a user who collapsed it keeps that.
function readSidebarPinned() {
  try {
    const stored = localStorage.getItem(SIDEBAR_PINNED_KEY);
    return stored === null ? true : stored === 'true';
  } catch {
    return true;
  }
}

function saveSidebarPinned(pinned: boolean) {
  try {
    localStorage.setItem(SIDEBAR_PINNED_KEY, String(pinned));
  } catch {}
}

export default function AppSidebar() {
  const { t } = useTranslation();
  const { status } = useStatusQuery();
  const { isDark, isUltra, toggleTheme, toggleUltra } = useTheme();
  const navigate = useNavigate();
  const { pathname, hash } = useLocation();
  const { allSetting } = useAllSettings();
  const { admin } = useAdmin();
  const showSubFormats = !!(allSetting.subJsonEnable || allSetting.subClashEnable);
  const showSubBalancers = !!allSetting.subJsonEnable;

  const [hovered, setHovered] = useState(() => hoveredAcrossRemounts);
  const [pinned, setPinned] = useState(readSidebarPinned);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const railCollapsed = !hovered && !pinned;
  const railStyle = useMemo(
    () => ({ '--sider-rail': `${pinned ? SIDER_WIDTH : RAIL_WIDTH}px` }) as CSSProperties,
    [pinned],
  );
  const rootRef = useRef<HTMLDivElement>(null);

  const updateHovered = useCallback((value: boolean) => {
    hoveredAcrossRemounts = value;
    setHovered(value);
  }, []);

  const togglePinned = useCallback(() => {
    const next = !pinned;
    saveSidebarPinned(next);
    setPinned(next);
  }, [pinned]);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      const el = rootRef.current;
      if (el) updateHovered(el.matches(':hover'));
    }, 150);
    return () => window.clearTimeout(timer);
  }, [updateHovered]);

  const currentTheme: 'light' | 'dark' = isDark ? 'dark' : 'light';
  const panelVersion = window.X_UI_CUR_VER || '';

  const tabs = useMemo<{ key: string; icon: IconName; title: string }[]>(
    () => [
      { key: '/', icon: 'dashboard', title: t('menu.dashboard') },
      { key: '/inbounds', icon: 'inbound', title: t('menu.inbounds') },
      { key: '/clients', icon: 'team', title: t('menu.clients') },
      { key: '/groups', icon: 'groups', title: t('menu.groups') },
      { key: '/nodes', icon: 'cluster', title: t('menu.nodes') },
      { key: '/nova-tunnel', icon: 'hashem', title: t('menu.hashem') },
      { key: '/openvpn', icon: 'openvpn', title: t('menu.openvpn') },
      // OpenConnect / L2TP have no sidebar entries: their inbounds are
      // managed from the unified Inbounds page (Ovira model). The routes
      // themselves stay for deep links and per-module client management.
      { key: '/telegram-shop', icon: 'telegramShop', title: t('menu.telegramShop') },
      { key: '/admins', icon: 'admins', title: t('menu.admins') },
      { key: '/admin-roles', icon: 'roles', title: t('menu.adminRoles') },
      // Shown only when the account may hold an API token; canAccessRoute gates it.
      { key: '/my-api', icon: 'apikey', title: t('menu.myApi') },
      { key: '/hosts', icon: 'hosts', title: t('menu.hosts') },
      { key: '/outbound', icon: 'outbound', title: t('menu.outbounds') },
      { key: '/routing', icon: 'routing', title: t('menu.routing') },
      { key: '/settings', icon: 'setting', title: t('menu.settings') },
      { key: '/xray', icon: 'tool', title: t('menu.xray') },
      { key: '/api-docs', icon: 'apidocs', title: t('menu.apiDocs') },
      { key: LOGOUT_KEY, icon: 'logout', title: t('logout') },
    ],
    [t],
  );

  // Hide the entries this role cannot open so the sidebar matches what the
  // RouteGuard will actually allow. If the admin is not resolved yet, do not
  // leak all unauthorized options.
  const visibleTabs = useMemo(() => {
    if (!admin) return [];
    return tabs.filter((tab) => tab.icon === 'logout' || canAccessRoute(admin, tab.key));
  }, [tabs, admin]);

  const navItems = useMemo(() => visibleTabs.filter((tab) => tab.icon !== 'logout'), [visibleTabs]);
  const utilItems = useMemo(
    () => visibleTabs.filter((tab) => tab.icon === 'logout'),
    [visibleTabs],
  );

  const settingsChildren = useMemo<NonNullable<MenuProps['items']>>(() => {
    const children: NonNullable<MenuProps['items']> = [
      {
        key: '/settings#general',
        icon: <SettingOutlined />,
        label: t('pages.settings.panelSettings'),
        onMouseEnter: () => preloadRoute('/settings'),
      },
      {
        key: '/settings#security',
        icon: <SafetyOutlined />,
        label: t('pages.settings.securitySettings'),
        onMouseEnter: () => preloadRoute('/settings'),
      },
      {
        key: '/settings#telegram',
        icon: <MessageOutlined />,
        label: (
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              width: '100%',
            }}
          >
            <span>{t('pages.settings.TGBotSettings')}</span>
            <span
              style={{
                color: '#fbbf24',
                backgroundColor: 'rgba(245, 158, 11, 0.16)',
                border: '1px solid rgba(245, 158, 11, 0.45)',
                padding: '0 5px',
                borderRadius: 4,
                fontSize: 10,
                fontWeight: 700,
                lineHeight: '16px',
                marginLeft: 6,
                marginRight: 6,
                flexShrink: 0,
                whiteSpace: 'nowrap',
              }}
            >
              beta
            </span>
          </span>
        ),
        onMouseEnter: () => preloadRoute('/settings'),
      },
      {
        key: '/settings#email',
        icon: <MailOutlined />,
        label: t('pages.settings.emailSettings'),
        onMouseEnter: () => preloadRoute('/settings'),
      },
      {
        key: '/settings#discord',
        icon: <DiscordOutlined />,
        label: t('pages.settings.discordSettings'),
        onMouseEnter: () => preloadRoute('/settings'),
      },
      {
        key: '/settings#subscription',
        icon: <CloudServerOutlined />,
        label: t('pages.settings.subSettings'),
        onMouseEnter: () => preloadRoute('/settings'),
      },
    ];
    if (showSubFormats) {
      children.push({
        key: '/settings#subscription-formats',
        icon: <CodeOutlined />,
        label: t('menu.subFormats'),
        onMouseEnter: () => preloadRoute('/settings'),
      });
    }
    if (showSubBalancers) {
      children.push({
        key: '/settings#subscription-balancers',
        icon: <ApartmentOutlined />,
        label: t('pages.settings.subBalancers.menu'),
        onMouseEnter: () => preloadRoute('/settings'),
      });
    }
    return children;
  }, [t, showSubFormats, showSubBalancers]);

  const xrayChildren = useMemo<NonNullable<MenuProps['items']>>(
    () => [
      {
        key: '/xray#basic',
        icon: <SettingOutlined />,
        label: t('pages.xray.basicTemplate'),
        onMouseEnter: () => preloadRoute('/xray'),
      },
      {
        key: '/xray#balancer',
        icon: <ClusterOutlined />,
        label: t('pages.xray.Balancers'),
        onMouseEnter: () => preloadRoute('/xray'),
      },
      {
        key: '/xray#dns',
        icon: <DatabaseOutlined />,
        label: 'DNS',
        onMouseEnter: () => preloadRoute('/xray'),
      },
      {
        key: '/xray#advanced',
        icon: <CodeOutlined />,
        label: t('pages.xray.advancedTemplate'),
        onMouseEnter: () => preloadRoute('/xray'),
      },
    ],
    [t],
  );

  const settingsActive = pathname === '/settings';
  const xrayActive = pathname === '/xray';
  const selectedKey = settingsActive
    ? `/settings${hash || '#general'}`
    : xrayActive
      ? `/xray${hash || '#basic'}`
      : pathname === ''
        ? '/'
        : pathname === '/hashem' || pathname === '/tunnel'
          ? '/nova-tunnel'
          : pathname;

  const openSubmenu = settingsActive ? '/settings' : xrayActive ? '/xray' : null;
  const [openKeys, setOpenKeys] = useState<string[]>(() => (openSubmenu ? [openSubmenu] : []));
  if (openSubmenu && !openKeys.includes(openSubmenu)) {
    setOpenKeys([...openKeys, openSubmenu]);
  }

  const toMenuItems = useCallback(
    (items: typeof tabs): MenuProps['items'] =>
      items.map((tab) => {
        const Icon = iconByName[tab.icon];
        if (tab.key === '/settings') {
          return {
            key: tab.key,
            icon: <Icon />,
            label: tab.title,
            children: settingsChildren,
            onMouseEnter: () => preloadRoute(tab.key),
          };
        }
        if (tab.key === '/xray') {
          return {
            key: tab.key,
            icon: <Icon />,
            label: tab.title,
            children: xrayChildren,
            onMouseEnter: () => preloadRoute(tab.key),
          };
        }
        return {
          key: tab.key,
          icon: <Icon />,
          label: tab.title,
          title: '',
          onMouseEnter: () => preloadRoute(tab.key),
        };
      }),
    [settingsChildren, xrayChildren],
  );

  const openLink = useCallback(
    async (key: string) => {
      if (key === LOGOUT_KEY) {
        clearAdminCache();
        await HttpUtil.post('/logout');
        window.location.href = window.X_UI_BASE_PATH || '/';
        return;
      }
      navigate(key);
    },
    [navigate],
  );

  const onMenuClick = useCallback<NonNullable<MenuProps['onClick']>>(
    ({ key }) => {
      openLink(String(key));
    },
    [openLink],
  );

  const cycleTheme = useCallback(
    (id: string) => {
      pauseAnimationsUntilLeave(id);
      if (!isDark) {
        toggleTheme();
        if (isUltra) toggleUltra();
      } else if (!isUltra) {
        toggleUltra();
      } else {
        toggleUltra();
        toggleTheme();
      }
    },
    [isDark, isUltra, toggleTheme, toggleUltra],
  );

  return (
    <div
      ref={rootRef}
      className={`ant-sidebar${pinned ? ' sidebar-pinned' : ''}`}
      style={railStyle}
      onMouseEnter={() => updateHovered(true)}
      onMouseLeave={() => updateHovered(false)}
    >
      <Layout.Sider
        theme={currentTheme}
        width={SIDER_WIDTH}
        collapsedWidth={RAIL_WIDTH}
        collapsed={railCollapsed}
      >
        <div className="sider-brand">
          <div className="brand-block">
            <span className="brand-mark" aria-hidden="true">
              N
            </span>
            {!railCollapsed && (
              <span className="brand-block-text">
                <span className="brand-text">NOVA X</span>
                <span className="brand-sub">PANEL</span>
              </span>
            )}
            {!railCollapsed && (
              <svg
                className="xmas-tree"
                width="22"
                height="30"
                viewBox="0 0 24 32"
                aria-hidden="true"
                focusable="false"
              >
                <path d="M12 1l1.4 2.8L16.5 4l-2.2 2.2.5 3.1L12 7.8l-2.8 1.5.5-3.1L7.5 4l3.1-.2z" fill="#f2c14e" />
                <path d="M12 6l5 6h-3.4L18 18h-3.2l4 6H5.2l4-6H6l4.4-6H7z" fill="#2f9e5f" />
                <rect x="10.6" y="24" width="2.8" height="4" rx="0.6" fill="#8a5a33" />
                <circle cx="9.4" cy="14.6" r="1.05" fill="#e0342f" />
                <circle cx="14.8" cy="17.4" r="1.05" fill="#f2c14e" />
                <circle cx="10.2" cy="20.6" r="1.05" fill="#f5f1e6" />
                <circle cx="15.4" cy="22.4" r="0.9" fill="#e0342f" />
              </svg>
            )}
          </div>
        </div>
        {/* Search removed per user request */}
        <Menu
          theme={currentTheme}
          mode="inline"
          selectedKeys={[selectedKey]}
          openKeys={railCollapsed ? undefined : openKeys}
          onOpenChange={(keys) => setOpenKeys(keys as string[])}
          className="sider-nav"
          items={toMenuItems(navItems)}
          onClick={onMenuClick}
        />
        {!railCollapsed && (
          <div className="sider-status">
            <div className="sider-status-row">
              <span className="sider-status-dot" />
              <span className="sider-status-title">{t('pages.index.xrayStatusRunning')}</span>
            </div>
            <div className="sider-status-sub">
              {t('pages.index.uptime')} · {TimeFormatter.formatSecond(status.appStats?.uptime ?? 0)}
            </div>
          </div>
        )}

        <Menu
          theme={currentTheme}
          mode="inline"
          selectedKeys={[selectedKey]}
          className="sider-utility"
          items={toMenuItems(utilItems)}
          onClick={onMenuClick}
        />

        {!railCollapsed && (
          <div className="sider-art" aria-hidden="true">
            <NeonLandscape variant="panel" />
            <div className="sider-art-brand">NOVA X</div>
            <div className="sider-art-tag">{t('menu.brandTagline')}</div>
          </div>
        )}

        <div className="sider-footer">
          <VersionBadge version={panelVersion} collapsed={railCollapsed} />
          {!railCollapsed && (
            <div className="sider-tools">
              <button
                type="button"
                className="sidebar-pin"
                aria-label={t('menu.pinSidebar')}
                aria-pressed={pinned}
                title={t(pinned ? 'menu.unpinSidebar' : 'menu.pinSidebar')}
                onClick={togglePinned}
              >
                {pinned ? <PushpinFilled /> : <PushpinOutlined />}
              </button>
              <DocsButton ariaLabel={t('menu.docs') || 'Documentation'} />
              <DonateButton ariaLabel={t('menu.donate') || 'Donate'} />
              <ThemeCycleButton
                id="theme-cycle"
                isDark={isDark}
                isUltra={isUltra}
                onCycle={() => cycleTheme('theme-cycle')}
                ariaLabel={t('menu.theme')}
              />
            </div>
          )}
        </div>
      </Layout.Sider>

      <Drawer
        placement="left"
        closable={false}
        open={drawerOpen}
        rootClassName={currentTheme}
        size="min(82vw, 320px)"
        styles={{
          wrapper: { padding: 0 },
          body: { padding: 0, display: 'flex', flexDirection: 'column', height: '100%' },
          header: { display: 'none' },
        }}
        onClose={() => setDrawerOpen(false)}
      >
        <div className="drawer-header">
          <div className="brand-block">
            <span className="drawer-brand">NOVA X PANEL</span>
          </div>
          <div className="drawer-header-actions">
            <button
              className="drawer-close"
              type="button"
              aria-label={t('close')}
              onClick={() => setDrawerOpen(false)}
            >
              <CloseOutlined />
            </button>
          </div>
        </div>
        {/* Search removed per user request */}
        <Menu
          theme={currentTheme}
          mode="inline"
          selectedKeys={[selectedKey]}
          openKeys={openKeys}
          onOpenChange={(keys) => setOpenKeys(keys as string[])}
          className="drawer-menu drawer-nav"
          items={toMenuItems(navItems)}
          onClick={(info) => {
            onMenuClick(info);
            setDrawerOpen(false);
          }}
        />
        <Menu
          theme={currentTheme}
          mode="inline"
          selectedKeys={[selectedKey]}
          className="drawer-menu drawer-utility"
          items={toMenuItems(utilItems)}
          onClick={(info) => {
            onMenuClick(info);
            setDrawerOpen(false);
          }}
        />
        <div className="drawer-footer">
          <VersionBadge version={panelVersion} />
          <div className="sider-tools">
            <DocsButton ariaLabel={t('menu.docs') || 'Documentation'} />
            <DonateButton ariaLabel={t('menu.donate') || 'Donate'} />
            <ThemeCycleButton
              id="theme-cycle-drawer"
              isDark={isDark}
              isUltra={isUltra}
              onCycle={() => cycleTheme('theme-cycle-drawer')}
              ariaLabel={t('menu.theme')}
            />
          </div>
        </div>
      </Drawer>

      {/* one landscape behind every page, so no screen is a flat colour */}
      <NeonLandscape variant="page" />

      {!drawerOpen && (
        <button
          className="drawer-handle"
          type="button"
          aria-label={t('menu.openMenu')}
          onClick={() => setDrawerOpen(true)}
        >
          <MenuOutlined />
        </button>
      )}
    </div>
  );
}
