import { designStyle } from './designStyle';
import { blocks, designSchema, type Block } from './design';
import {
  Fragment,
  type CSSProperties,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useState,
} from 'react';
import { useTranslation } from 'react-i18next';
import { Alert, Card, ConfigProvider, Layout, Tabs, message } from 'antd';
import type { TabsProps } from 'antd';
import {
  AppstoreOutlined,
  ClockCircleOutlined,
  CustomerServiceOutlined,
  LinkOutlined,
  UnorderedListOutlined,
} from '@ant-design/icons';

import { ClipboardManager, LanguageManager } from '@/utils';
import { setMessageInstance } from '@/utils/messageBus';
import { useTheme } from '@/hooks/useTheme';
import SubAppsTab from './SubAppsTab';
import SubConfigsTab from './SubConfigsTab';
import SubHeader from './SubHeader';
import SubHero from './SubHero';
import SubLinksTab from './SubLinksTab';
import { buildSubApps, detectPlatform } from './subPageModel';
import './SubPage.css';

const initialPlatform = detectPlatform(navigator.userAgent);
const RTL_LANGUAGES = new Set(['fa-IR', 'ar-EG']);

// The sub page runs its own violet accent, so every antd control on it picks the
// hue up instead of the panel blue useTheme pins. Mirrored in SubPage.css.
const ACCENT = {
  light: {
    primary: '#2563ff',
    hover: '#3b82f6',
    active: '#1d4ed8',
    rail: 'rgba(37, 99, 255, 0.16)',
  },
  dark: {
    primary: '#38bdf8',
    hover: '#67e8f9',
    active: '#0284c7',
    rail: 'rgba(56, 189, 248, 0.2)',
  },
};

export default function SubPage({
  subData = window.__SUB_PAGE_DATA__ || {},
  preview = false,
}: { subData?: SubPageData; preview?: boolean } = {}) {
  const design = useMemo(() => designSchema.safeParse(subData.design).data, [subData.design]);
  const labels = design?.labels;
  const colors =
    design &&
    ({
      '--bg-page': design.canvas,
      '--sd-gap': design.gap !== undefined ? design.gap + 'px' : undefined,
      '--sub-grad-from': design.primary,
      '--sub-grad-to': design.secondary,
      '--sub-ink-from': design.primary,
      '--sub-ink-to': design.secondary,
      '--sub-accent': design.primary,
      '--sub-blob-1': design.primary + '44',
      '--sub-blob-2': design.secondary + '44',
      '--sub-hairline': 'linear-gradient(90deg,' + design.primary + ',' + design.secondary + ')',
      '--sub-card-border': design.primary + '44',
      '--sub-row-border-hover': design.primary,
      '--sub-card-sheen':
        'linear-gradient(135deg,' +
        design.primary +
        '25,transparent 42%,' +
        design.secondary +
        '30)',
    } as CSSProperties);
  const sId = subData.sId || '';
  const subUrl = subData.subUrl || '';
  const subJsonUrl = subData.subJsonUrl || '';
  const subClashUrl = subData.subClashUrl || '';
  const subTitle = subData.subTitle || '';
  const subSupportUrl = subData.subSupportUrl || '';
  const updateHours = Number(subData.subUpdates || 0);
  const announce = subData.announce || '';
  const openvpn = subData.openvpn || null;
  const links: string[] = Array.isArray(subData.links) ? subData.links : [];
  const linkEmails: string[] = Array.isArray(subData.emails) ? subData.emails : [];
  const totalByte = Number(subData.totalByte || 0);
  const usedByte =
    Number(subData.usedByte || 0) ||
    Number(subData.downloadByte || 0) + Number(subData.uploadByte || 0);
  const expireMs = Number(subData.expire || 0) * 1000;
  const clientEmail = [...new Set(linkEmails.filter(Boolean))].join(', ');
  const heroData = {
    enabled: !!subData.enabled,
    usedByte,
    totalByte,
    expireMs,
    lastOnlineMs: Number(subData.lastOnline || 0),
    download: subData.download || '0',
    upload: subData.upload || '0',
    used: subData.used || '0',
    total: subData.total || '∞',
    remained: subData.remained || '',
    datepicker: subData.datepicker || 'gregorian',
  };

  const apps = buildSubApps({ subUrl, sId, subTitle });
  const { t, i18n } = useTranslation();
  const { isDark, isUltra, antdThemeConfig } = useTheme();
  const [messageApi, messageContextHolder] = message.useMessage();
  useEffect(() => {
    if (!preview) setMessageInstance(messageApi);
  }, [messageApi, preview]);
  const [lang, setLang] = useState<string>(() =>
    preview ? i18n.language : LanguageManager.getLanguage('subscription'),
  );

  const onLangChange = useCallback((next: string) => {
    setLang(next);
    LanguageManager.setLanguage(next, 'subscription');
  }, []);

  const copy = useCallback(
    async (value: string, toast?: string) => {
      if (!value) return;
      const ok = await ClipboardManager.copyText(value);
      if (ok) messageApi.success(toast ?? t('copied'));
    },
    [t, messageApi],
  );

  const open = useCallback((url: string) => {
    if (url) window.open(url, '_blank');
  }, []);

  const tabs = (() => {
    const items: NonNullable<TabsProps['items']> = [];
    if (subUrl || subJsonUrl || subClashUrl || openvpn?.enabled) {
      items.push({
        key: 'subscription',
        icon: <LinkOutlined />,
        label: labels?.links || t('subscription.tabLinks'),
        children: (
          <SubLinksTab
            subUrl={subUrl}
            subJsonUrl={subJsonUrl}
            subClashUrl={subClashUrl}
            openvpn={openvpn}
            onCopy={copy}
          />
        ),
      });
    }
    if (subUrl) {
      items.push({
        key: 'apps',
        icon: <AppstoreOutlined />,
        label: labels?.apps || t('subscription.tabApps'),
        children: <SubAppsTab apps={apps} initialPlatform={initialPlatform} onOpen={open} />,
      });
    }
    if (links.length > 0) {
      items.push({
        key: 'configs',
        icon: <UnorderedListOutlined />,
        label: (
          <>
            {labels?.configs || t('subscription.tabConfigs')}
            <span className="sub-tab-count">{links.length}</span>
          </>
        ),
        children: <SubConfigsTab links={links} onCopy={copy} />,
      });
    }
    return items.filter(
      (item) =>
        item.key === 'subscription' ||
        !design?.hidden.includes(item.key as 'apps' | 'configs') ||
        (item.key === 'configs' && !items.some((i) => i.key === 'subscription')),
    );
  })();

  const direction = RTL_LANGUAGES.has(lang) ? 'rtl' : 'ltr';
  const pageClass = ['subscription-page', isDark && 'is-dark', isUltra && 'is-ultra']
    .filter(Boolean)
    .join(' ');

  const themeConfig = useMemo(() => {
    const accent = design
      ? {
          primary: design.primary,
          hover: design.secondary,
          active: design.primary,
          rail: design.primary + '30',
        }
      : isDark
        ? ACCENT.dark
        : ACCENT.light;
    const primary = {
      colorPrimary: accent.primary,
      colorPrimaryHover: accent.hover,
      colorPrimaryActive: accent.active,
    };
    return {
      ...antdThemeConfig,
      token: {
        ...antdThemeConfig.token,
        ...primary,
        colorLink: accent.primary,
        colorInfo: accent.primary,
      },
      components: {
        ...antdThemeConfig.components,
        Button: { ...antdThemeConfig.components?.Button, ...primary },
        Progress: { ...antdThemeConfig.components?.Progress, remainingColor: accent.rail },
      },
    };
  }, [antdThemeConfig, isDark, design]);

  const sections: Record<Block, ReactNode> = {
    header: (
      <SubHeader
        title={labels?.title || subTitle}
        design={design}
        sId={sId}
        email={clientEmail}
        lang={lang}
        onLangChange={onLangChange}
      />
    ),
    announcement: (labels?.announcement || announce) && (
      <Alert
        type="info"
        showIcon
        title={labels?.announcement || announce}
        className="sub-announce"
      />
    ),
    usage: <SubHero design={design} {...heroData} lang={lang} />,
    access:
      tabs.length > 0 &&
      (design?.display === 'stack' ? (
        tabs.map((item) => (
          <section className="sub-stack" key={item.key}>
            <h3>
              {item.icon} {item.label}
            </h3>
            {item.children}
          </section>
        ))
      ) : (
        <Tabs className="sub-tabs" tabBarGutter={24} items={tabs} />
      )),
    note: labels?.note && <aside className="sd-note">{labels.note}</aside>,
    guide: labels?.guide && (
      <ol className="sd-guide">
        {labels.guide
          .split('\n')
          .filter(Boolean)
          .map((line, i) => (
            <li key={i}>{line}</li>
          ))}
      </ol>
    ),
    footer: (
      <footer className="sub-footer">
        {labels?.footer && <span>{labels.footer}</span>}
        {updateHours > 0 && (
          <span>
            <ClockCircleOutlined />
            {t('subscription.updateInterval', { hours: updateHours })}
          </span>
        )}
        {subSupportUrl && (
          <a href={subSupportUrl} target="_blank" rel="noopener noreferrer">
            <CustomerServiceOutlined />
            {labels?.support || t('support')}
          </a>
        )}
      </footer>
    ),
  };
  return (
    <ConfigProvider theme={themeConfig} direction={direction}>
      {messageContextHolder}
      <Layout style={colors} data-layout={design?.layout} className={pageClass} dir={direction}>
        <div className="sub-aurora" aria-hidden="true">
          <span className="sub-aurora-grid" />
        </div>
        <Layout.Content className="sub-content">
          <Card
            className="sub-card"
            data-phone={design?.phone}
            data-columns={design?.columns}
            data-style={Object.keys(design?.styles?.page ?? {}).join(' ')}
            style={designStyle(design?.styles?.page)}
          >
            {(design?.order ?? blocks).map((key) =>
              design?.hidden.some((k) => k === key) ? null : design?.styles?.[key] &&
                sections[key] ? (
                <div
                  key={key}
                  className="sd-section"
                  data-style={Object.keys(design.styles[key] ?? {}).join(' ')}
                  style={designStyle(design.styles[key])}
                >
                  {sections[key]}
                </div>
              ) : (
                <Fragment key={key}>{sections[key]}</Fragment>
              ),
            )}
          </Card>
        </Layout.Content>
      </Layout>
    </ConfigProvider>
  );
}
