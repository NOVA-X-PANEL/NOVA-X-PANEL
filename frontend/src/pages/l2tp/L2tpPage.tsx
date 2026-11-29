import { GlobalOutlined } from '@ant-design/icons';

import VpnModulePage from '@/pages/vpn-module/VpnModulePage';

// downloadMobileConfig fetches the per-user Apple profile from the panel
// API (session-authenticated) and saves it as a .mobileconfig file.
async function downloadMobileConfig(name: string) {
  const base = (window.X_UI_BASE_PATH || '').replace(/\/+$/, '');
  const url = `${base}/panel/api/l2tp/client/mobileconfig?client=${encodeURIComponent(name)}`;
  const resp = await fetch(url, { credentials: 'same-origin' });
  if (!resp.ok) return;
  const blob = await resp.blob();
  const blobUrl = window.URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = blobUrl;
  a.download = `${name}.mobileconfig`;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  window.URL.revokeObjectURL(blobUrl);
}

export default function L2tpPage() {
  return (
    <VpnModulePage
      config={{
        module: 'l2tp',
        apiBase: '/panel/api/l2tp',
        icon: <GlobalOutlined />,
        settingsKind: 'l2tp',
        profileDownload: downloadMobileConfig,
      }}
    />
  );
}
