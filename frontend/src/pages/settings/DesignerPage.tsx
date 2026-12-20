import { Layout, ConfigProvider } from 'antd';
import { useTheme } from '@/hooks/useTheme';
import AppSidebar from '@/layouts/AppSidebar';
import SubscriptionDesigner from './SubscriptionDesigner';
import './SettingsPage.css';

export default function DesignerPage() {
  const { isDark, isUltra, antdThemeConfig } = useTheme();
  return (
    <ConfigProvider theme={antdThemeConfig}>
      <Layout
        className={['settings-page', isDark && 'is-dark', isUltra && 'is-ultra']
          .filter(Boolean)
          .join(' ')}
      >
        <AppSidebar />
        <Layout className="content-shell">
          <Layout.Content className="content-area" id="content-layout">
            <SubscriptionDesigner />
          </Layout.Content>
        </Layout>
      </Layout>
    </ConfigProvider>
  );
}
