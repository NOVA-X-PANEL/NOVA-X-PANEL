import { describe, it, expect, vi } from 'vitest';
import { screen } from '@testing-library/react';

import SubLinksTab from '@/pages/sub/SubLinksTab';
import type { OpenVPNSubData } from '@/pages/sub/SubLinksTab';
import { renderWithProviders } from './test-utils';

/*
 * Multi-inbound OpenVPN delivery on the subscription page: a user entitled
 * to two OpenVPN inbounds (e.g. TCP + UDP) must see the two profiles as two
 * SEPARATE files — one distinct card per profile, each titled with its
 * transport (proto + port) and holding its own download/copy/QR actions.
 * The shared credentials render once, in their own block, and the merged
 * all-in-one download stands alone outside the profile cards. The legacy
 * single downloadUrl always points at the default inbound, so in
 * multi-profile mode it steps aside entirely. Single-profile (or
 * profile-less) data keeps the exact legacy single-card rendering.
 */

const SUB_URL = 'https://panel.example.com/sub/abc123';
const LEGACY_URL = `${SUB_URL}/openvpn.ovpn`;
const TCP_URL = `${SUB_URL}/ovpn/server`;
const UDP_URL = `${SUB_URL}/ovpn/udp1195`;
const ALL_IN_ONE_URL = `${SUB_URL}/openvpn-all.ovpn`;

function renderTab(openvpn: OpenVPNSubData) {
  return renderWithProviders(
    <SubLinksTab
      subUrl={SUB_URL}
      subJsonUrl=""
      subClashUrl=""
      openvpn={openvpn}
      openconnect={null}
      l2tp={null}
      onCopy={vi.fn()}
    />,
  );
}

function hrefs(container: HTMLElement): string[] {
  return Array.from(container.querySelectorAll('a')).map((a) => a.getAttribute('href') ?? '');
}

function anchorsIn(el: Element): string[] {
  return Array.from(el.querySelectorAll('a')).map((a) => a.getAttribute('href') ?? '');
}

describe('SubLinksTab OpenVPN profiles', () => {
  it('renders each profile as its own separate card with title, transport and download', () => {
    const { container } = renderTab({
      enabled: true,
      name: 'user1',
      password: 'secret',
      downloadUrl: LEGACY_URL,
      profiles: [
        { name: 'server', remark: 'Default', proto: 'tcp', port: 1194, downloadUrl: TCP_URL },
        { name: 'udp1195', remark: 'OpenVPN UDP', proto: 'udp', port: 1195, downloadUrl: UDP_URL },
      ],
      allInOneUrl: ALL_IN_ONE_URL,
    });

    // Two separate, distinct card blocks.
    const cards = container.querySelectorAll('.sub-openvpn-profile-card');
    expect(cards).toHaveLength(2);
    const tcpCard = container.querySelector('[data-profile="server"]');
    const udpCard = container.querySelector('[data-profile="udp1195"]');
    expect(tcpCard).toBeTruthy();
    expect(udpCard).toBeTruthy();
    expect(tcpCard).not.toBe(udpCard);

    // Each card contains its own profile href exactly once (its download
    // button) and never the other profile's href.
    expect(anchorsIn(tcpCard!).filter((h) => h === TCP_URL)).toHaveLength(1);
    expect(anchorsIn(tcpCard!)).not.toContain(UDP_URL);
    expect(anchorsIn(udpCard!).filter((h) => h === UDP_URL)).toHaveLength(1);
    expect(anchorsIn(udpCard!)).not.toContain(TCP_URL);

    // Each card's title identifies the file: remark plus transport.
    expect(tcpCard!.querySelector('h3')?.textContent).toContain('Default');
    expect(tcpCard!.querySelector('h3')?.textContent).toContain('TCP 1194');
    expect(udpCard!.querySelector('h3')?.textContent).toContain('OpenVPN UDP');
    expect(udpCard!.querySelector('h3')?.textContent).toContain('UDP 1195');

    // The legacy default-inbound URL must not appear anywhere in multi mode.
    expect(hrefs(container)).not.toContain(LEGACY_URL);

    // The all-in-one download appears exactly once, in its own element,
    // outside both profile cards.
    expect(hrefs(container).filter((h) => h === ALL_IN_ONE_URL)).toHaveLength(1);
    const allInOne = container.querySelector('.sub-openvpn-allinone-card');
    expect(allInOne).toBeTruthy();
    expect(allInOne!.querySelector('a')?.getAttribute('href')).toBe(ALL_IN_ONE_URL);
    expect(tcpCard!.contains(allInOne)).toBe(false);
    expect(udpCard!.contains(allInOne)).toBe(false);
    expect(screen.getByText('All-in-One Profile')).toBeTruthy();

    // The shared credentials render exactly once and live outside the
    // profile cards (they belong to the client, not to a file).
    const credentials = Array.from(container.querySelectorAll('.sub-openvpn-credential')).map(
      (e) => e.textContent,
    );
    expect(credentials.filter((v) => v === 'user1')).toHaveLength(1);
    expect(credentials.filter((v) => v === 'secret')).toHaveLength(1);
    expect(tcpCard!.querySelector('.sub-openvpn-credential')).toBeNull();
    expect(udpCard!.querySelector('.sub-openvpn-credential')).toBeNull();
  });

  it('falls back to the profile name and skips transport when proto/port are absent', () => {
    const { container } = renderTab({
      enabled: true,
      name: 'user1',
      password: 'secret',
      downloadUrl: LEGACY_URL,
      profiles: [
        { name: 'server', downloadUrl: TCP_URL },
        { name: 'udp1195', downloadUrl: UDP_URL },
      ],
      allInOneUrl: ALL_IN_ONE_URL,
    });

    const cards = container.querySelectorAll('.sub-openvpn-profile-card');
    expect(cards).toHaveLength(2);
    expect(
      container.querySelector('[data-profile="server"] h3')?.textContent,
    ).toContain('server');
    expect(
      container.querySelector('[data-profile="udp1195"] h3')?.textContent,
    ).toContain('udp1195');
  });

  it('keeps the legacy single download when only one profile exists', () => {
    const { container } = renderTab({
      enabled: true,
      name: 'user1',
      password: 'secret',
      downloadUrl: LEGACY_URL,
      profiles: [
        { name: 'server', remark: 'Default', proto: 'tcp', port: 1194, downloadUrl: TCP_URL },
      ],
    });

    const links = hrefs(container);
    expect(links).toContain(LEGACY_URL);
    expect(links).not.toContain(TCP_URL);
    expect(links).not.toContain(ALL_IN_ONE_URL);
    expect(container.querySelectorAll('.sub-openvpn-profile-card')).toHaveLength(0);
  });

  it('keeps the legacy single download when profiles are absent', () => {
    const { container } = renderTab({
      enabled: true,
      name: 'user1',
      password: 'secret',
      downloadUrl: LEGACY_URL,
    });

    const links = hrefs(container);
    expect(links).toContain(LEGACY_URL);
    expect(links.filter((h) => h.includes('/ovpn/'))).toHaveLength(0);
    expect(container.querySelectorAll('.sub-openvpn-profile-card')).toHaveLength(0);
  });
});
