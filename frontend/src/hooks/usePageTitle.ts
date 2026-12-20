import { useEffect } from 'react';
import { useLocation } from 'react-router';
import { useTranslation } from 'react-i18next';

const TITLE_KEYS: Record<string, string> = {
  '/': 'menu.dashboard',
  '/inbounds': 'menu.inbounds',
  '/clients': 'menu.clients',
  '/groups': 'menu.groups',
  '/nodes': 'menu.nodes',
  '/admins': 'menu.admins',
  '/admin-roles': 'menu.adminRoles',
  '/hosts': 'menu.hosts',
  '/settings': 'menu.settings',
  '/xray': 'menu.xray',
  '/outbound': 'menu.outbounds',
  '/routing': 'menu.routing',
  '/api-docs': 'menu.apiDocs',
  '/sponsors': 'menu.sponsors',
};

export function usePageTitle() {
  const { pathname } = useLocation();
  const { t, i18n } = useTranslation();

  useEffect(() => {
    const key = TITLE_KEYS[pathname];
    const title =
      pathname === '/subscription-designer'
        ? i18n.language?.startsWith('fa')
          ? 'طراحی سابسکریپشن'
          : 'Subscription Designer'
        : key
          ? t(key)
          : 'NOVA X PANEL';
    const host = window.location.hostname;
    document.title = host ? `${host} - ${title}` : title;
  }, [pathname, t, i18n.language]);
}
