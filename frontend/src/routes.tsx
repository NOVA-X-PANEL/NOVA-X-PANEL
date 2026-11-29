import { lazy, Suspense } from 'react';
import { createBrowserRouter, Navigate, type RouteObject } from 'react-router';
import { Spin } from 'antd';

import PanelLayout from '@/layouts/PanelLayout';
import RouteGuard from '@/pg-ui/components/layout/route-guard';

const IndexPage = lazy(() => import('@/pages/index/IndexPage'));
const InboundsPage = lazy(() => import('@/pages/inbounds/InboundsPage'));
const ClientsPage = lazy(() => import('@/pages/clients/ClientsPage'));
const GroupsPage = lazy(() => import('@/pages/groups/GroupsPage'));
const NodesPage = lazy(() => import('@/pages/nodes/NodesPage'));
const HashemPage = lazy(() => import('@/pages/hashem/HashemPage'));
const OpenVPNPage = lazy(() => import('@/pages/openvpn/OpenVPNPage'));
const OpenConnectPage = lazy(() => import('@/pages/openconnect/OpenConnectPage'));
const L2tpPage = lazy(() => import('@/pages/l2tp/L2tpPage'));
const TelegramShopPage = lazy(() => import('@/pages/telegram-shop/TelegramShopPage'));
const AdminsPage = lazy(() => import('@/pages/admins/AdminsPage'));
const AdminRolesPage = lazy(() => import('@/pages/admin-roles/AdminRolesPage'));
const HostsPage = lazy(() => import('@/pages/hosts/HostsPage'));
const MyApiPage = lazy(() => import('@/pages/my-api/MyApiPage'));
const SettingsPage = lazy(() => import('@/pages/settings/SettingsPage'));
const XrayPage = lazy(() => import('@/pages/xray/XrayPage'));
const ApiDocsPage = lazy(() => import('@/pages/api-docs/ApiDocsPage'));
const SponsorsPage = lazy(() => import('@/pages/sponsors/SponsorsPage'));

function withSuspense(node: React.ReactNode) {
  return (
    <Suspense
      fallback={
        <div
          style={{
            display: 'flex',
            justifyContent: 'center',
            alignItems: 'center',
            minHeight: '60vh',
          }}
        >
          <Spin size="large" />
        </div>
      }
    >
      {node}
    </Suspense>
  );
}

const routes: RouteObject[] = [
  {
    path: '/',
    element: (
      <RouteGuard>
        <PanelLayout />
      </RouteGuard>
    ),
    children: [
      { index: true, element: withSuspense(<IndexPage />) },
      { path: 'inbounds', element: withSuspense(<InboundsPage />) },
      { path: 'clients', element: withSuspense(<ClientsPage />) },
      { path: 'groups', element: withSuspense(<GroupsPage />) },
      { path: 'nodes', element: withSuspense(<NodesPage />) },
      { path: 'nova-tunnel', element: withSuspense(<HashemPage />) },
      { path: 'tunnel', element: <Navigate to="/nova-tunnel" replace /> },
      { path: 'hashem', element: <Navigate to="/nova-tunnel" replace /> },
      { path: 'openvpn', element: withSuspense(<OpenVPNPage />) },
      { path: 'openconnect', element: withSuspense(<OpenConnectPage />) },
      { path: 'l2tp', element: withSuspense(<L2tpPage />) },
      { path: 'telegram-shop', element: withSuspense(<TelegramShopPage />) },
      { path: 'admins', element: withSuspense(<AdminsPage />) },
      { path: 'my-api', element: withSuspense(<MyApiPage />) },
      { path: 'admin-roles', element: withSuspense(<AdminRolesPage />) },
      { path: 'hosts', element: withSuspense(<HostsPage />) },
      { path: 'settings', element: withSuspense(<SettingsPage />) },
      { path: 'xray', element: withSuspense(<XrayPage />) },
      { path: 'outbound', element: withSuspense(<XrayPage />) },
      { path: 'routing', element: withSuspense(<XrayPage />) },
      { path: 'api-docs', element: withSuspense(<ApiDocsPage />) },
      { path: 'sponsors', element: withSuspense(<SponsorsPage />) },
    ],
  },
];

function computeBasename() {
  const raw = (typeof window !== 'undefined' && window.X_UI_BASE_PATH) || '/';
  const trimmed = raw.replace(/\/+$/, '');
  return `${trimmed}/panel`;
}

export const router = createBrowserRouter(routes, {
  basename: computeBasename(),
});
