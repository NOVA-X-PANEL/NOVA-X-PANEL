import { SafetyCertificateOutlined } from '@ant-design/icons';

import VpnModulePage from '@/pages/vpn-module/VpnModulePage';

export default function OpenConnectPage() {
  return (
    <VpnModulePage
      config={{
        module: 'openconnect',
        apiBase: '/panel/api/openconnect',
        icon: <SafetyCertificateOutlined />,
        settingsKind: 'openconnect',
      }}
    />
  );
}
