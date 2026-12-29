import {LockOutlined,UserOutlined,WifiOutlined} from '@ant-design/icons';
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button, QRCode, Segmented, Tag } from 'antd';
import { CopyOutlined, DownloadOutlined } from '@ant-design/icons';

import SubQrButton from './SubQrButton';

type SubLinkKind = 'SUB' | 'JSON' | 'CLASH';

interface SubLinkRow {
  kind: SubLinkKind;
  color: string;
  url: string;
  title: string;
  downloadable: boolean;
}

type SubPageFormat = NonNullable<SubPageData['subFormat']>;

const neonStyle={borderColor:'rgba(8,145,178,.5)',boxShadow:'0 0 10px rgba(8,145,178,.2)'};
export interface OpenVPNSubData {
  enabled?: boolean;
  name?: string;
  password?: string;
  downloadUrl?: string;
}

interface SubLinksTabProps {
openvpn?:OpenVPNSubData|null;
  subUrl: string;
  subJsonUrl: string;
  subClashUrl: string;
  format?: SubPageFormat;
  onCopy: (value: string) => void;
}

const appendRawView = (url: string) => `${url}${url.includes('?') ? '&' : '?'}view=raw`;

// The server names the format of the route that rendered the page; aliases
// such as /mihomo/ and /clash-legacy/ never match a row URL, so paths cannot.
const QR_KIND_BY_FORMAT: Record<SubPageFormat, SubLinkKind> = {
  raw: 'SUB',
  json: 'JSON',
  clash: 'CLASH',
};

export default function SubLinksTab({
  subUrl,
  subJsonUrl,
  subClashUrl,
  openvpn,format='raw',
  onCopy,
}: SubLinksTabProps) {
  const { t } = useTranslation();
  const subLabel = t('pages.settings.subSettings');
  const rows: SubLinkRow[] = [
    { kind: 'SUB' as const, color: 'green', url: subUrl, title: subLabel, downloadable: false },
    {
      kind: 'JSON' as const,
      color: 'purple',
      url: subJsonUrl,
      title: `${subLabel} JSON`,
      downloadable: true,
    },
    {
      kind: 'CLASH' as const,
      color: 'gold',
      url: subClashUrl,
      title: 'Clash / Mihomo',
      downloadable: true,
    },
  ].filter((row) => row.url);

  const [selectedKind, setSelectedKind] = useState<SubLinkKind>(QR_KIND_BY_FORMAT[format]);
  const activeRow = rows.find((row) => row.kind === selectedKind) ?? rows[0];

  return (
    <div className="sub-rows">
      {openvpn?.enabled && (
        <div
          className="sub-openvpn-cyber-card"
          style={{
            background:
              'linear-gradient(145deg, rgba(8, 145, 178, 0.06) 0%, rgba(8, 145, 178, 0.12) 100%)',
            border: '1px solid rgba(8, 145, 178, 0.4)',
            borderRadius: '16px',
            padding: '28px',
            marginTop: '16px',
            boxShadow: '0 0 25px rgba(8, 145, 178, 0.12), inset 0 1px 0 rgba(8, 145, 178, 0.1)',
            position: 'relative',
            overflow: 'hidden',
          }}
        >
          <div
            style={{
              position: 'absolute',
              top: 0,
              left: 0,
              right: 0,
              height: '2px',
              background:
                'linear-gradient(90deg, transparent, #0891b2, #00e5ff, #0891b2, transparent)',
              animation: 'sub-openvpn-scanline 3s linear infinite',
            }}
          />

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
            <div style={{ display: 'flex', alignItems: 'center', gap: '12px' }}>
              <div
                style={{
                  width: '44px',
                  height: '44px',
                  borderRadius: '12px',
                  background: 'linear-gradient(135deg, #0891b2 0%, #00e5ff 100%)',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  boxShadow: '0 0 20px rgba(8, 145, 178, 0.4)',
                }}
              >
                <LockOutlined style={{ color: '#000', fontSize: '20px', fontWeight: 900 }} />
              </div>
              <div>
                <h3
                  style={{
                    margin: 0,
                    color: '#0891b2',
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
                    color: 'rgba(8, 145, 178, 0.7)',
                    fontSize: '13px',
                    fontFamily: 'monospace',
                  }}
                >
                  PROTOCOL: TLSv1.3 | CIPHER: AES-256-GCM | AUTH: SHA256
                </p>
              </div>
            </div>

            {openvpn.downloadUrl && (
              <Button
                type="primary"
                icon={<DownloadOutlined />}
                href={openvpn.downloadUrl}
                target="_blank"
                rel="noopener noreferrer"
                size="large"
                style={{
                  background: 'linear-gradient(135deg, #0891b2 0%, #00e5ff 100%)',
                  border: 'none',
                  borderRadius: '10px',
                  fontWeight: 600,
                  padding: '10px 20px',
                  boxShadow: '0 0 20px rgba(8, 145, 178, 0.4)',
                  transition: 'all 0.3s ease',
                }}
              >
                دانلود مستقیم .ovpn
              </Button>
            )}
          </div>

          <div
            style={{
              display: 'grid',
              gridTemplateColumns: 'repeat(auto-fit, minmax(280px, 1fr))',
              gap: '16px',
              marginBottom: '16px',
            }}
          >
            {openvpn.name && (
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
                    color: 'rgba(8, 145, 178, 0.8)',
                    fontSize: '12px',
                    textTransform: 'uppercase',
                    letterSpacing: '1px',
                  }}
                >
                  <UserOutlined style={{ fontSize: '14px' }} />
                  نام کاربری (Username)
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
                      background: 'rgba(0, 229, 255, 0.1)',
                      padding: '8px 12px',
                      borderRadius: '8px',
                      border: '1px solid rgba(8, 145, 178, 0.3)',
                    }}
                  >
                    {openvpn.name}
                  </code>
                  <Button
                    size="small"
                    type="text"
                    icon={<CopyOutlined />}
                    onClick={() => onCopy(openvpn.name || '')}
                    style={{ color: '#0891b2' }}
                  />
                </div>
              </div>
            )}

            {openvpn.password && (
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
                    color: 'rgba(8, 145, 178, 0.8)',
                    fontSize: '12px',
                    textTransform: 'uppercase',
                    letterSpacing: '1px',
                  }}
                >
                  <LockOutlined style={{ fontSize: '14px' }} />
                  رمز عبور (Password)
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
                      background: 'rgba(0, 229, 255, 0.1)',
                      padding: '8px 12px',
                      borderRadius: '8px',
                      border: '1px solid rgba(8, 145, 178, 0.3)',
                    }}
                  >
                    {openvpn.password}
                  </code>
                  <Button
                    size="small"
                    type="text"
                    icon={<CopyOutlined />}
                    onClick={() => onCopy(openvpn.password || '')}
                    style={{ color: '#0891b2' }}
                  />
                </div>
              </div>
            )}
          </div>

          {openvpn.downloadUrl && (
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
                  color: 'rgba(8, 145, 178, 0.8)',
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
                      border: '1px solid rgba(8, 145, 178, 0.2)',
                      display: 'block',
                      wordBreak: 'break-all',
                    }}
                  >
                    {openvpn.downloadUrl}
                  </code>
                </div>
                <div style={{ display: 'flex', gap: '8px' }}>
                  <Button
                    icon={<CopyOutlined />}
                    onClick={() => onCopy(openvpn.downloadUrl ?? '')}
                    style={{ color: '#0891b2' }}
                  />
                  <Button
                    href={openvpn.downloadUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    icon={<DownloadOutlined />}
                    style={{
                      color: '#00e5ff',
                      background: 'rgba(8, 145, 178, 0.1)',
                      borderColor: 'rgba(8, 145, 178, 0.3)',
                    }}
                  />
                  <SubQrButton
                    value={openvpn.downloadUrl}
                    label="OpenVPN Subscription"
                    onCopy={onCopy}
                  />
                </div>
              </div>
            </div>
          )}

          <div
            className="sub-openvpn-footer"
            style={{
              paddingTop: '16px',
              borderTop: '1px solid rgba(8, 145, 178, 0.15)',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              flexWrap: 'wrap',
              gap: '12px',
              fontSize: '12px',
              fontFamily: 'monospace',
            }}
          >
            <span>
              💡 برای روترها: از نام کاربری و رمز بالا در تنظیمات OpenVPN Client استفاده کنید
            </span>
            <span>برای موبایل/PC: فایل .ovpn را دانلود و در OpenVPN Connect ایمپورت کنید</span>
          </div>
        </div>
      )}
      {rows.map((row) => (
        <div key={row.kind} className="sub-row">
          <Tag color={row.color} className="sub-row-tag">
            {row.kind}
          </Tag>
          <div className="sub-row-main">
            <a href={row.url} target="_blank" rel="noopener noreferrer" className="sub-row-title">
              {row.title}
            </a>
            <div className="sub-row-url" dir="ltr" title={row.url}>
              {row.url}
            </div>
          </div>
          <div className="sub-row-actions">
            {row.downloadable && (
              <Button
                href={appendRawView(row.url)}
                target="_blank"
                rel="noopener noreferrer"
                icon={<DownloadOutlined aria-hidden />}
                aria-label={t('download')}
                title={t('download')}
              />
            )}
            <Button
              icon={<CopyOutlined aria-hidden />}
              onClick={() => onCopy(row.url)}
              aria-label={t('copy')}
              title={t('copy')}
            />
            <SubQrButton value={row.url} label={row.title} onCopy={onCopy} />
          </div>
        </div>
      ))}
      {activeRow && (
        <div className="sub-qr-card">
          <div className="sub-qr-code">
            <QRCode
              value={activeRow.url}
              size={112}
              type="svg"
              bordered={false}
              color="#000000"
              bgColor="#ffffff"
            />
          </div>
          <div className="sub-qr-body">
            <div className="sub-qr-title">{t('subscription.scanTitle')}</div>
            <div className="sub-muted">{t('subscription.scanHint')}</div>
            {rows.length > 1 && (
              <Segmented<SubLinkKind>
                size="small"
                className="sub-qr-segmented"
                value={activeRow.kind}
                onChange={setSelectedKind}
                options={rows.map((row) => ({ value: row.kind, label: row.kind }))}
              />
            )}
          </div>
        </div>
      )}
    </div>
  );
}
