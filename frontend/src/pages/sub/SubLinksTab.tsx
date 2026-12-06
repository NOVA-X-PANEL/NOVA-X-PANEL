import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, QRCode, Tag } from 'antd';
import {
  CopyOutlined,
  DownloadOutlined,
  LockOutlined,
  UserOutlined,
  WifiOutlined,
} from '@ant-design/icons';

import SubQrButton from './SubQrButton';

export interface OpenVPNSubProfile {
  name: string;
  remark?: string;
  /** Transport of the inbound, e.g. "tcp" / "udp" (may be absent). */
  proto?: string;
  /** Public port of the inbound (may be absent). */
  port?: number;
  downloadUrl: string;
}

export interface OpenVPNSubData {
  enabled?: boolean;
  name?: string;
  password?: string;
  downloadUrl?: string;
  /** Per-inbound profiles (multi-inbound delivery). */
  profiles?: OpenVPNSubProfile[];
  allInOneUrl?: string;
}

export interface OpenConnectSubServer {
  name: string;
  remark?: string;
  server?: string;
  port?: number;
  certPin?: string;
  url?: string;
  qrUrl?: string;
}

export interface OpenConnectSubData {
  enabled?: boolean;
  name?: string;
  password?: string;
  server?: string;
  port?: number;
  certPin?: string;
  url?: string;
  /** Per-inbound servers (multi-inbound delivery). */
  servers?: OpenConnectSubServer[];
}

export interface L2tpSubData {
  enabled?: boolean;
  name?: string;
  password?: string;
  server?: string;
  psk?: string;
  mobileconfigUrl?: string;
  windowsScriptUrl?: string;
  ikev2?: {
    server?: string;
    username?: string;
    password?: string;
    remoteId?: string;
  };
  /** Per-inbound IKEv2 artifact sets (multi-inbound delivery). */
  ikev2Servers?: {
    name: string;
    remark?: string;
    server?: string;
    remoteId?: string;
    mobileconfigUrl?: string;
    sswanUrl?: string;
    windowsScriptUrl?: string;
  }[];
}

interface SubLinksTabProps {
  subUrl: string;
  subJsonUrl: string;
  subClashUrl: string;
  openvpn?: OpenVPNSubData | null;
  openconnect?: OpenConnectSubData | null;
  l2tp?: L2tpSubData | null;
  onCopy: (value: string) => void;
}

const appendRawView = (url: string) => `${url}${url.includes('?') ? '&' : '?'}view=raw`;

const neonStyle = {
  borderColor: 'rgba(29, 122, 74, 0.5)',
  boxShadow: '0 0 10px rgba(29, 122, 74, 0.2)',
};

export default function SubLinksTab({
  subUrl,
  subJsonUrl,
  subClashUrl,
  openvpn,
  openconnect,
  l2tp,
  onCopy,
}: SubLinksTabProps) {
  const { t } = useTranslation();

  // Multi-inbound OpenVPN delivery: with more than one entitled profile,
  // each profile is presented as its OWN separate card (its own file: title
  // with transport, download button, copy-link + QR), the shared credentials
  // render once in a single block above the profile cards, and the merged
  // all-in-one download stands alone below them. The legacy single
  // downloadUrl (which always points at the default inbound) is not used in
  // this mode. One or zero profiles keep the exact legacy single-card
  // rendering.
  const ovpnProfiles = openvpn?.profiles ?? [];
  const multiProfile = ovpnProfiles.length > 1;

  const profileTitle = (p: OpenVPNSubProfile): string => {
    const base = p.remark || p.name;
    const proto = p.proto?.trim().toUpperCase();
    const transport = proto ? (p.port ? `${proto} ${p.port}` : proto) : '';
    return transport ? `${base} · ${transport}` : base;
  };

  const ovpnCardStyle = {
    background:
      'linear-gradient(145deg, rgba(29, 122, 74, 0.06) 0%, rgba(29, 122, 74, 0.12) 100%)',
    border: '1px solid rgba(29, 122, 74, 0.4)',
    borderRadius: '16px',
    padding: '28px',
    marginTop: '16px',
    boxShadow: '0 0 25px rgba(29, 122, 74, 0.12), inset 0 1px 0 rgba(29, 122, 74, 0.1)',
    position: 'relative',
    overflow: 'hidden',
  } as const;

  const ovpnScanline = (
    <div
      style={{
        position: 'absolute',
        top: 0,
        left: 0,
        right: 0,
        height: '2px',
        background:
          'linear-gradient(90deg, transparent, #1d7a4a, #f2c14e, #1d7a4a, transparent)',
        animation: 'sub-openvpn-scanline 3s linear infinite',
      }}
    />
  );

  const ovpnHeaderTitle = (
    <div style={{ display: 'flex', alignItems: 'center', gap: '12px' }}>
      <div
        style={{
          width: '44px',
          height: '44px',
          borderRadius: '12px',
          background: 'linear-gradient(135deg, #1d7a4a 0%, #f2c14e 100%)',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          boxShadow: '0 0 20px rgba(29, 122, 74, 0.4)',
        }}
      >
        <LockOutlined style={{ color: '#000', fontSize: '20px', fontWeight: 900 }} />
      </div>
      <div>
        <h3
          style={{
            margin: 0,
            color: '#1d7a4a',
            fontSize: '20px',
            fontWeight: 700,
            letterSpacing: '0.5px',
          }}
        >
          OpenVPN Subscription Center
        </h3>
        <p
          style={{
            margin: '4px 0 0',
            color: 'rgba(29, 122, 74, 0.7)',
            fontSize: '13px',
            fontFamily: 'monospace',
          }}
        >
          PROTOCOL: TLSv1.3 | CIPHER: AES-256-GCM | AUTH: SHA256
        </p>
      </div>
    </div>
  );

  const ovpnCredentialBlock = (icon: ReactNode, label: string, value?: string) =>
    value ? (
      <div
        className="sub-openvpn-detail"
        style={{
          ...neonStyle,
          borderRadius: '12px',
          padding: '16px 20px',
          display: 'flex',
          flexDirection: 'column',
          gap: '8px',
        }}
      >
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: '8px',
            color: 'rgba(29, 122, 74, 0.8)',
            fontSize: '12px',
            textTransform: 'uppercase',
            letterSpacing: '1px',
          }}
        >
          {icon}
          {label}
        </div>
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: '8px',
          }}
        >
          <code
            className="sub-openvpn-credential"
            style={{
              fontSize: '16px',
              fontWeight: 700,
              fontFamily: 'monospace',
              background: 'rgba(242, 193, 78, 0.12)',
              padding: '8px 12px',
              borderRadius: '8px',
              border: '1px solid rgba(29, 122, 74, 0.3)',
            }}
          >
            {value}
          </code>
          <Button
            size="small"
            type="text"
            icon={<CopyOutlined />}
            onClick={() => onCopy(value)}
            style={{ color: '#1d7a4a' }}
          />
        </div>
      </div>
    ) : null;

  const ovpnCredentialsGrid = (
    <div
      style={{
        display: 'grid',
        gridTemplateColumns: 'repeat(auto-fit, minmax(280px, 1fr))',
        gap: '16px',
        marginBottom: '16px',
      }}
    >
      {ovpnCredentialBlock(
        <UserOutlined style={{ fontSize: '14px' }} />,
        'نام کاربری (Username)',
        openvpn?.name,
      )}
      {ovpnCredentialBlock(
        <LockOutlined style={{ fontSize: '14px' }} />,
        'رمز عبور (Password)',
        openvpn?.password,
      )}
    </div>
  );

  // The link panel mirrors the legacy single card: the URL in a code block
  // with copy + QR actions. The legacy card additionally carries its own
  // download anchor in the panel; profile cards omit it because their header
  // already holds the profile's one download button.
  const ovpnLinkPanel = (url: string, withDownloadAction: boolean) => (
    <div
      className="sub-openvpn-link-panel"
      style={{
        ...neonStyle,
        borderRadius: '12px',
        padding: '16px 20px',
        display: 'flex',
        flexDirection: 'column',
        gap: '12px',
        marginBottom: '16px',
      }}
    >
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: '8px',
          color: 'rgba(29, 122, 74, 0.8)',
          fontSize: '12px',
          textTransform: 'uppercase',
          letterSpacing: '1px',
        }}
      >
        <WifiOutlined style={{ fontSize: '14px' }} />
        لینک اشتراک OpenVPN (برای کلاینت‌های پشتیبانی‌کننده)
      </div>
      <div style={{ display: 'flex', alignItems: 'center', gap: '12px', flexWrap: 'wrap' }}>
        <div style={{ flex: 1, minWidth: 200 }}>
          <code
            className="sub-openvpn-url"
            style={{
              fontSize: '13px',
              fontFamily: 'monospace',
              padding: '10px 12px',
              borderRadius: '8px',
              border: '1px solid rgba(29, 122, 74, 0.2)',
              display: 'block',
              wordBreak: 'break-all',
            }}
          >
            {url}
          </code>
        </div>
        <div style={{ display: 'flex', gap: '8px' }}>
          <Button
            icon={<CopyOutlined />}
            onClick={() => onCopy(url)}
            style={{ color: '#1d7a4a' }}
          />
          {withDownloadAction && (
            <Button
              href={url}
              target="_blank"
              rel="noopener noreferrer"
              icon={<DownloadOutlined />}
              style={{
                color: '#f2c14e',
                background: 'rgba(29, 122, 74, 0.1)',
                borderColor: 'rgba(29, 122, 74, 0.3)',
              }}
            />
          )}
          <SubQrButton value={url} label="OpenVPN Subscription" onCopy={onCopy} />
        </div>
      </div>
    </div>
  );

  const ovpnFooter = (
    <div
      className="sub-openvpn-footer"
      style={{
        paddingTop: '16px',
        borderTop: '1px solid rgba(29, 122, 74, 0.15)',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        flexWrap: 'wrap',
        gap: '12px',
        fontSize: '12px',
        fontFamily: 'monospace',
      }}
    >
      <span>💡 برای روترها: از نام کاربری و رمز بالا در تنظیمات OpenVPN Client استفاده کنید</span>
      <span>برای موبایل/PC: فایل .ovpn را دانلود و در OpenVPN Connect ایمپورت کنید</span>
    </div>
  );

  const credentialRow = (label: string, value?: string) =>
    value ? (
      <div
        key={label}
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: '8px',
        }}
      >
        <span className="sub-muted" style={{ fontSize: '12px', textTransform: 'uppercase' }}>
          {label}
        </span>
        <span style={{ display: 'flex', alignItems: 'center', gap: '4px' }}>
          <code style={{ fontFamily: 'monospace', fontWeight: 700 }} dir="ltr">
            {value}
          </code>
          <Button
            size="small"
            type="text"
            icon={<CopyOutlined />}
            onClick={() => onCopy(value)}
            aria-label={t('copy')}
          />
        </span>
      </div>
    ) : null;

  const moduleCard = (
    title: string,
    hint: string,
    rows: (ReactNode | null)[],
    footer?: ReactNode,
  ) => (
    <div
      className="sub-openvpn-cyber-card"
      style={{
        borderRadius: '16px',
        padding: '20px',
        display: 'flex',
        flexDirection: 'column',
        gap: '12px',
        marginTop: '16px',
      }}
    >
      <div style={{ fontWeight: 700, fontSize: '16px' }}>{title}</div>
      <div className="sub-muted" style={{ fontSize: '13px' }}>
        {hint}
      </div>
      {rows}
      {footer}
    </div>
  );

  return (
    <div className="sub-rows">
      <Tag color="green" className="sub-row-tag">
        SUB
      </Tag>
      <div className="sub-row-main">
        <a href={subUrl} target="_blank" rel="noopener noreferrer" className="sub-row-title">
          {t('pages.settings.subSettings')}
        </a>
        <div className="sub-row-url" dir="ltr" title={subUrl}>
          {subUrl}
        </div>
      </div>
      <div className="sub-row-actions">
        <Button
          icon={<CopyOutlined />}
          onClick={() => onCopy(subUrl)}
          aria-label={t('copy')}
          title={t('copy')}
        />
        <SubQrButton value={subUrl} label={t('pages.settings.subSettings')} onCopy={onCopy} />
      </div>

      {subJsonUrl && (
        <>
          <Tag color="purple" className="sub-row-tag">
            JSON
          </Tag>
          <div className="sub-row-main">
            <a
              href={subJsonUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="sub-row-title"
            >
              {t('pages.settings.subSettings')} JSON
            </a>
            <div className="sub-row-url" dir="ltr" title={subJsonUrl}>
              {subJsonUrl}
            </div>
          </div>
          <div className="sub-row-actions">
            <Button
              href={appendRawView(subJsonUrl)}
              target="_blank"
              rel="noopener noreferrer"
              icon={<DownloadOutlined />}
              aria-label={t('download')}
              title={t('download')}
            />
            <Button
              icon={<CopyOutlined />}
              onClick={() => onCopy(subJsonUrl)}
              aria-label={t('copy')}
              title={t('copy')}
            />
            <SubQrButton
              value={subJsonUrl}
              label={`${t('pages.settings.subSettings')} JSON`}
              onCopy={onCopy}
            />
          </div>
        </>
      )}

      {subClashUrl && (
        <>
          <Tag color="gold" className="sub-row-tag">
            CLASH
          </Tag>
          <div className="sub-row-main">
            <a
              href={subClashUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="sub-row-title"
            >
              Clash / Mihomo
            </a>
            <div className="sub-row-url" dir="ltr" title={subClashUrl}>
              {subClashUrl}
            </div>
          </div>
          <div className="sub-row-actions">
            <Button
              href={appendRawView(subClashUrl)}
              target="_blank"
              rel="noopener noreferrer"
              icon={<DownloadOutlined />}
              aria-label={t('download')}
              title={t('download')}
            />
            <Button
              icon={<CopyOutlined />}
              onClick={() => onCopy(subClashUrl)}
              aria-label={t('copy')}
              title={t('copy')}
            />
            <SubQrButton value={subClashUrl} label="Clash / Mihomo" onCopy={onCopy} />
          </div>
        </>
      )}

      {openvpn?.enabled &&
        (multiProfile ? (
          <>
            {/* Shared credentials: a single block for the client, above the
                per-profile file cards — credentials belong to the client,
                not to any one file. */}
            <div
              className="sub-openvpn-cyber-card sub-openvpn-credentials-card"
              style={ovpnCardStyle}
            >
              {ovpnScanline}
              <div
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  marginBottom: '20px',
                  flexWrap: 'wrap',
                  gap: '12px',
                }}
              >
                {ovpnHeaderTitle}
              </div>
              {ovpnCredentialsGrid}
              {ovpnFooter}
            </div>

            {/* One separate card per OpenVPN file, visually apart from its
                siblings and from the credentials block. */}
            {ovpnProfiles.map((p) => (
              <div
                key={p.name}
                data-profile={p.name}
                className="sub-openvpn-cyber-card sub-openvpn-profile-card"
                style={ovpnCardStyle}
              >
                {ovpnScanline}
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    marginBottom: '20px',
                    flexWrap: 'wrap',
                    gap: '12px',
                  }}
                >
                  <div>
                    <h3
                      style={{
                        margin: 0,
                        color: '#1d7a4a',
                        fontSize: '20px',
                        fontWeight: 700,
                        letterSpacing: '0.5px',
                      }}
                    >
                      {profileTitle(p)}
                    </h3>
                    <p
                      style={{
                        margin: '4px 0 0',
                        color: 'rgba(29, 122, 74, 0.7)',
                        fontSize: '13px',
                        fontFamily: 'monospace',
                      }}
                    >
                      PROFILE: {p.name}
                    </p>
                  </div>
                  <Button
                    type="primary"
                    icon={<DownloadOutlined />}
                    href={p.downloadUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    size="large"
                    style={{
                      background: 'linear-gradient(135deg, #1d7a4a 0%, #f2c14e 100%)',
                      border: 'none',
                      borderRadius: '10px',
                      fontWeight: 600,
                      padding: '10px 20px',
                      boxShadow: '0 0 20px rgba(29, 122, 74, 0.4)',
                      transition: 'all 0.3s ease',
                    }}
                  >
                    {p.remark || p.name}
                  </Button>
                </div>
                {ovpnLinkPanel(p.downloadUrl, false)}
              </div>
            ))}

            {/* The merged all-in-one file stands alone below the profile
                cards, never inside one of them. */}
            {openvpn.allInOneUrl && (
              <div
                className="sub-openvpn-cyber-card sub-openvpn-allinone-card"
                style={{
                  border: '1px solid rgba(29, 122, 74, 0.4)',
                  borderRadius: '16px',
                  padding: '16px 20px',
                  marginTop: '16px',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  flexWrap: 'wrap',
                  gap: '12px',
                }}
              >
                <span style={{ fontWeight: 700, fontSize: '15px', color: '#1d7a4a' }}>
                  {t('subscription.allInOneProfile')}
                </span>
                <Button
                  icon={<DownloadOutlined />}
                  href={openvpn.allInOneUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  style={{
                    color: '#f2c14e',
                    background: 'rgba(29, 122, 74, 0.1)',
                    borderColor: 'rgba(29, 122, 74, 0.3)',
                    borderRadius: '10px',
                    fontWeight: 600,
                  }}
                >
                  {t('download')}
                </Button>
              </div>
            )}
          </>
        ) : (
          <div className="sub-openvpn-cyber-card" style={ovpnCardStyle}>
            {ovpnScanline}

            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                marginBottom: '20px',
                flexWrap: 'wrap',
                gap: '12px',
              }}
            >
              {ovpnHeaderTitle}

              {openvpn.downloadUrl && (
                <Button
                  type="primary"
                  icon={<DownloadOutlined />}
                  href={openvpn.downloadUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  size="large"
                  style={{
                    background: 'linear-gradient(135deg, #1d7a4a 0%, #f2c14e 100%)',
                    border: 'none',
                    borderRadius: '10px',
                    fontWeight: 600,
                    padding: '10px 20px',
                    boxShadow: '0 0 20px rgba(29, 122, 74, 0.4)',
                    transition: 'all 0.3s ease',
                  }}
                >
                  دانلود مستقیم .ovpn
                </Button>
              )}
            </div>

            {ovpnCredentialsGrid}

            {openvpn.downloadUrl && ovpnLinkPanel(openvpn.downloadUrl, true)}

            {ovpnFooter}
          </div>
        ))}

      {openconnect?.enabled &&
        (openconnect.servers && openconnect.servers.length > 0
          ? openconnect.servers.map((srv) => (
              <div key={srv.name} style={{ display: 'contents' }}>
                {moduleCard(
                `${t('subscription.openconnectTitle')} — ${srv.remark || srv.name}`,
                t('subscription.openconnectHint'),
                [
                  credentialRow(t('subscription.server'), srv.server),
                  credentialRow(
                    t('subscription.port'),
                    srv.port ? String(srv.port) : undefined,
                  ),
                  credentialRow(t('subscription.username'), openconnect.name),
                  credentialRow(t('subscription.password'), openconnect.password),
                  credentialRow(t('subscription.certPin'), srv.certPin),
                ],
                  srv.url ? (
                    <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                      <SubQrButton
                        value={srv.url}
                        label={t('subscription.scanToConnect')}
                        onCopy={onCopy}
                      />
                      <span className="sub-muted" style={{ fontSize: '12px' }}>
                        {t('subscription.scanToConnect')}
                      </span>
                    </div>
                  ) : undefined,
                )}
              </div>
            ))
          : moduleCard(t('subscription.openconnectTitle'), t('subscription.openconnectHint'), [
              credentialRow(t('subscription.server'), openconnect.server),
              credentialRow(
                t('subscription.port'),
                openconnect.port ? String(openconnect.port) : undefined,
              ),
              credentialRow(t('subscription.username'), openconnect.name),
              credentialRow(t('subscription.password'), openconnect.password),
              credentialRow(t('subscription.certPin'), openconnect.certPin),
            ]))}

      {l2tp?.enabled &&
        moduleCard(
          t('subscription.l2tpTitle'),
          t('subscription.l2tpHint'),
          [
            credentialRow(t('subscription.server'), l2tp.server),
            credentialRow(t('subscription.username'), l2tp.name),
            credentialRow(t('subscription.password'), l2tp.password),
            credentialRow(t('subscription.psk'), l2tp.psk),
          ],
          <>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: '8px' }}>
              {l2tp.mobileconfigUrl && (
                <Button
                  type="primary"
                  href={l2tp.mobileconfigUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  icon={<DownloadOutlined />}
                >
                  {t('subscription.downloadMobileConfig')}
                </Button>
              )}
              {l2tp.windowsScriptUrl && (
                <Button
                  href={l2tp.windowsScriptUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  icon={<DownloadOutlined />}
                >
                  {t('subscription.l2tpWindowsScript')}
                </Button>
              )}
            </div>
            <div className="sub-muted" style={{ fontSize: '13px' }}>
              <strong>{t('subscription.ikev2Title')}:</strong> {t('subscription.ikev2Hint')}
            </div>
            {l2tp.ikev2Servers?.map((srv) => (
              <div key={srv.name} style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                <div style={{ fontWeight: 600, fontSize: '13px' }}>
                  {t('subscription.ikev2Title')} — {srv.remark || srv.name}
                </div>
                <div style={{ display: 'flex', flexWrap: 'wrap', gap: '8px' }}>
                  {srv.mobileconfigUrl && (
                    <Button
                      size="small"
                      href={srv.mobileconfigUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                      icon={<DownloadOutlined />}
                    >
                      {t('subscription.ikev2AppleProfile')}
                    </Button>
                  )}
                  {srv.sswanUrl && (
                    <Button
                      size="small"
                      href={srv.sswanUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                      icon={<DownloadOutlined />}
                    >
                      {t('subscription.ikev2AndroidProfile')}
                    </Button>
                  )}
                  {srv.windowsScriptUrl && (
                    <Button
                      size="small"
                      href={srv.windowsScriptUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                      icon={<DownloadOutlined />}
                    >
                      {t('subscription.ikev2WindowsScript')}
                    </Button>
                  )}
                </div>
              </div>
            ))}
          </>,
        )}

      {subUrl && (
        <div className="sub-qr-card">
          <div className="sub-qr-code">
            <QRCode
              value={subUrl}
              size={112}
              type="svg"
              bordered={false}
              color="#000000"
              bgColor="#ffffff"
            />
          </div>
          <div>
            <div className="sub-qr-title">{t('subscription.scanTitle')}</div>
            <div className="sub-muted">{t('subscription.scanHint')}</div>
          </div>
        </div>
      )}
    </div>
  );
}
