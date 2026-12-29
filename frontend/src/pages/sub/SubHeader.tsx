import type { Design } from './design';
import { useMemo } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, Menu, Popover, Space, Tag } from 'antd';
import {
  DesktopOutlined,
  MoonFilled,
  MoonOutlined,
  SunOutlined,
  TranslationOutlined,
  WifiOutlined,
} from '@ant-design/icons';

import { LanguageManager } from '@/utils';
import { pauseAnimationsUntilLeave, themeModeKey, useTheme } from '@/hooks/useTheme';

interface SubHeaderProps {
  design?: Design;
  title: string;
  sId: string;
  email: string;
  lang: string;
  onLangChange: (lang: string) => void;
}

export default function SubHeader({
  design,
  title,
  sId,
  email,
  lang,
  onLangChange,
}: SubHeaderProps) {
  const { t } = useTranslation();
  const { mode, isDark, isUltra, cycleTheme: advanceTheme } = useTheme();

  const cycleTheme = () => {
    pauseAnimationsUntilLeave('sub-theme-cycle');
    advanceTheme();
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

  const themeIcon =
    mode === 'system' ? (
      <DesktopOutlined aria-hidden />
    ) : !isDark ? (
      <SunOutlined aria-hidden />
    ) : !isUltra ? (
      <MoonOutlined aria-hidden />
    ) : (
      <MoonFilled aria-hidden />
    );
  const themeLabel = `${t('menu.theme')}: ${t(themeModeKey(mode, isUltra))}`;
  const initial = Array.from(title)[0]?.toUpperCase();

  return (
    <header className="sub-header">
      <div className="sub-brand">
        <span className="sub-brand-mark" aria-hidden="true">
          {design?.labels?.mark?.slice(0, 3) || initial || <WifiOutlined />}
        </span>
        <div className="sub-brand-text">
          <div
            className="sub-brand-title"
            dir="auto"
            style={{ display: 'flex', alignItems: 'center', gap: 8 }}
          >
            <span>{title || t('subscription.title')}</span>
            {!design?.hideBadge && (
              <Tag color="purple" className="sub-pro-tunnel-tag">
                {design?.labels?.badge || 'PRO TUNNEL'}
              </Tag>
            )}
          </div>
          {!design?.hideId && (
            <div className="sub-brand-id">
              <bdi>{email ? `${sId} - ${email}` : sId}</bdi>
            </div>
          )}
        </div>
      </div>
      <div className="sub-toolbar">
        <Button
          id="sub-theme-cycle"
          shape="circle"
          size="large"
          className="sub-toolbar-btn"
          aria-label={themeLabel}
          title={themeLabel}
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
            className="sub-toolbar-btn"
            aria-label={t('pages.settings.language')}
            icon={<TranslationOutlined aria-hidden />}
          />
        </Popover>
      </div>
    </header>
  );
}
