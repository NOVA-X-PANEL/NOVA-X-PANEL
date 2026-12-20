import { fireEvent, screen } from '@testing-library/react';
import { expect, test, vi } from 'vitest';
import { Status } from '@/models/status';
import { OverviewHero, OverviewStats, OverviewRail } from '@/pages/index/OverviewChrome';
import ConnectionsCard from '@/pages/index/ConnectionsCard';
import { renderWithProviders } from './test-utils';

// jsdom has no canvas. Exercise the socket ring independently of uPlot.
vi.mock('@/components/viz', () => ({ Sparkline: () => null }));

test('overview keeps IPv4 private until the visibility control is used', () => {
  const status = new Status({ publicIP: { ipv4: '203.0.113.42', ipv6: 0 } });
  const toggle = vi.fn();
  const view = renderWithProviders(
    <>
      <OverviewStats status={status} showIp={false} onToggleIp={toggle} />
      <OverviewRail panelVersion="dev" status={status} />
    </>,
  );
  expect(screen.queryByText('203.0.113.42')).toBeNull();
  fireEvent.click(screen.getByRole('button'));
  expect(toggle).toHaveBeenCalledOnce();
  view.unmount();
  renderWithProviders(<OverviewStats status={status} showIp onToggleIp={toggle} />);
  expect(screen.getByText('203.0.113.42')).toBeTruthy();
});
test('hero follows Xray state without a hardcoded version', () => {
  const status = new Status({ xray: { state: 'stop' } });
  const view = renderWithProviders(<OverviewHero status={status} panelVersion="?" />);
  expect(view.container.querySelector('.nc-hero-sub')?.getAttribute('data-state')).toBe('stop');
  expect(view.container.textContent).not.toContain('v2.6.25');
});
test.each([
  [0, 0],
  [12, 8],
  [0, 9],
  [7, 0],
])('socket totals for %i TCP and %i UDP', (tcpCount, udpCount) => {
  const status = new Status({ tcpCount, udpCount });
  const view = renderWithProviders(
    <ConnectionsCard status={status} tcp={[]} udp={[]} labels={[]} isMobile={false} />,
  );
  expect(view.container.querySelector('.ov-socket-ring .ov-tile-number')?.textContent).toBe(
    String(tcpCount + udpCount),
  );
  expect(view.container.innerHTML).not.toContain('NaN');
});
