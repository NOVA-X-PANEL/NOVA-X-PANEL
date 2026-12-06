import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Menu, Popover, Space, Tag } from 'antd';
import {
  MoonFilled,
  MoonOutlined,
  SunOutlined,
  TranslationOutlined,
  WifiOutlined,
} from '@ant-design/icons';

import { LanguageManager } from '@/utils';
import { pauseAnimationsUntilLeave, useTheme } from '@/hooks/useTheme';

interface SubHeaderProps {
  title: string;
  sId: string;
  email: string;
  lang: string;
  onLangChange: (lang: string) => void;
}

export default function SubHeader({ title, sId, email, lang, onLangChange }: SubHeaderProps) {
  const { t } = useTranslation();
  const { isDark, isUltra, toggleTheme, toggleUltra } = useTheme();

  const cycleTheme = () => {
    pauseAnimationsUntilLeave('sub-theme-cycle');
    if (!isDark) {
      toggleTheme();
      if (isUltra) toggleUltra();
    } else if (!isUltra) {
      toggleUltra();
    } else {
      toggleUltra();
      toggleTheme();
    }
  };

  const langMenuItems = useMemo(
    () =>
      (LanguageManager.supportedLanguages as { value: string; name: string; icon: string }[]).map(
        (l) => ({
          key: l.value,
          label: (
            <Space size={8}>
              <span aria-hidden="true">{l.icon}</span>
              <span>{l.name}</span>
            </Space>
          ),
        }),
      ),
    [],
  );

  const themeIcon = !isDark ? <SunOutlined /> : !isUltra ? <MoonOutlined /> : <MoonFilled />;
  const initial = Array.from(title)[0]?.toUpperCase();

  return (
    <header className="sub-header">
      <div className="sub-brand">
        <span className="sub-brand-mark" aria-hidden="true">
          {initial ?? <WifiOutlined />}
        </span>
        {/* Same Christmas tree the panel sidebar carries (AppSidebar). */}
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
        <div className="sub-brand-text">
          <div
            className="sub-brand-title"
            dir="auto"
            style={{ display: 'flex', alignItems: 'center', gap: 8 }}
          >
            <span>{title || t('subscription.title')}</span>
            <Tag color="red" className="sub-pro-tunnel-tag">
              PRO TUNNEL
            </Tag>
          </div>
          <div className="sub-brand-id">
            <bdi>{email ? `${sId} - ${email}` : sId}</bdi>
          </div>
        </div>
      </div>
      <div className="sub-toolbar">
        <Button
          id="sub-theme-cycle"
          shape="circle"
          size="large"
          className="toolbar-btn"
          aria-label={t('menu.theme')}
          title={t('menu.theme')}
          icon={themeIcon}
          onClick={cycleTheme}
        />
        <Popover
          rootClassName={isDark ? 'dark' : 'light'}
          placement="bottomRight"
          trigger="click"
          styles={{ content: { padding: 4 } }}
          content={
            <Menu
              mode="vertical"
              selectable
              selectedKeys={[lang]}
              items={langMenuItems}
              onClick={({ key }) => onLangChange(key)}
              style={{ border: 'none', minWidth: 160 }}
            />
          }
        >
          <Button
            shape="circle"
            size="large"
            className="toolbar-btn"
            aria-label={t('pages.settings.language')}
            icon={<TranslationOutlined />}
          />
        </Popover>
      </div>
    </header>
  );
}
