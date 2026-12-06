import { createRoot } from 'react-dom/client';
import { message } from 'antd';
import 'antd/dist/reset.css';

import { readyI18n } from '@/i18n/react';
import { ThemeProvider } from '@/hooks/useTheme';
import { QueryProvider } from '@/api/QueryProvider';
import ChristmasOverlay from '@/components/christmas/ChristmasOverlay';
import SubPage from '@/pages/sub/SubPage';
import '@/styles/christmas.css';

const messageContainer = document.getElementById('message');
if (messageContainer) {
  message.config({ getContainer: () => messageContainer });
}

readyI18n('subscription').then(() => {
  const root = document.getElementById('app');
  if (root) {
    createRoot(root).render(
      <ThemeProvider>
        <QueryProvider>
          <SubPage />
          <ChristmasOverlay />
        </QueryProvider>
      </ThemeProvider>,
    );
  }
});
