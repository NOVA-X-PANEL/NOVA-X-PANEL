import { describe, expect, it } from 'vitest';
import { MemoryRouter } from 'react-router';

import type { UnifiedVpnInbound } from '@/api/queries/useUnifiedInbounds';
import { InboundsHero, InboundsRail, InboundsStats } from '@/pages/inbounds/InboundsChrome';
import InboundList from '@/pages/inbounds/list/InboundList';
import type { DBInboundRecord } from '@/pages/inbounds/list/types';
import { makeTestQueryClient, renderWithProviders } from './test-utils';

/*
 * The unified Inbounds page merges Xray rows with VPN registry rows
 * whose id sequences overlap. The merged table must render globally
 * id ASC (not family-blocked), the hero/stats/rail must count the
 * merged list (not Xray rows only), and a VPN row with an empty
 * remark must show its name exactly once — never `name / name`.
 */

function xrayRow(partial: Partial<DBInboundRecord>): DBInboundRecord {
  return {
    id: 2,
    enable: true,
    remark: 'xray-two',
    subSortIndex: 1,
    port: 8080,
    protocol: 'vless',
    up: 0,
    down: 0,
    total: 0,
    expiryTime: 0,
    _expiryTime: null,
    nodeId: null,
    settings: null,
    streamSettings: null,
    ...partial,
  } as DBInboundRecord;
}

function vpnRow(partial: Partial<UnifiedVpnInbound>): UnifiedVpnInbound {
  return {
    family: 'vpn',
    kind: 'openvpn',
    id: 2,
    remark: '',
    port: 1194,
    enable: true,
    name: 'wqf',
    clientCount: 1,
    ...partial,
  };
}

function renderList(dbInbounds: DBInboundRecord[], vpnInbounds: UnifiedVpnInbound[]) {
  return renderWithProviders(
    <MemoryRouter initialEntries={['/inbounds']}>
      <InboundList
        dbInbounds={dbInbounds}
        clientCount={{}}
        onlineClients={[]}
        lastOnlineMap={{}}
        inboundSpeed={{}}
        expireDiff={0}
        trafficDiff={0}
        pageSize={10}
        isMobile={false}
        subEnable={false}
        nodesById={new Map()}
        hasActiveNode={false}
        hosts={[]}
        onAddInbound={() => {}}
        onGeneralAction={() => {}}
        onRowAction={() => {}}
        onBulkDelete={async () => true}
        vpnInbounds={vpnInbounds}
        canManageVpn
      />
    </MemoryRouter>,
    { queryClient: makeTestQueryClient() },
  );
}

/** ID-column values of the rendered table body rows, in render order. */
function renderedIds(container: HTMLElement): string[] {
  const headerCells = Array.from(container.querySelectorAll('.ant-table-thead th'));
  const idIndex = headerCells.findIndex((th) => (th.textContent ?? '').trim() === 'ID');
  expect(idIndex).toBeGreaterThanOrEqual(0);
  return Array.from(container.querySelectorAll('.ant-table-tbody tr')).map((tr) => {
    const cells = tr.querySelectorAll('td');
    return (cells[idIndex]?.textContent ?? '').trim();
  });
}

describe('inbound order: merged Xray + VPN table', () => {
  it('renders both rows for a colliding id, VPN row kind-tagged, name shown once', () => {
    const { container } = renderList([xrayRow({})], [vpnRow({})]);

    expect(renderedIds(container)).toEqual(['2', '2']);

    const rows = Array.from(container.querySelectorAll('.ant-table-tbody tr'));
    expect(rows).toHaveLength(2);
    const vpnRowEl = rows.find((tr) => (tr.textContent ?? '').includes('wqf'));
    expect(vpnRowEl).toBeTruthy();
    expect(vpnRowEl?.textContent ?? '').toContain('OpenVPN');

    // The VPN remark cell falls back to the name once; the pre-fix
    // `remark || name` mapping rendered `wqf / wqf`.
    const nameHits = (container.textContent ?? '').match(/wqf/g) ?? [];
    expect(nameHits).toHaveLength(1);
  });

  it('renders the merged table globally id ASC across families', () => {
    const { container } = renderList(
      [xrayRow({ id: 1, remark: 'xray-one', port: 8080 }), xrayRow({ id: 3, remark: 'xray-three', port: 7070 })],
      [
        vpnRow({ id: 2, name: 'vpn-two', port: 1197, clientCount: 0 }),
        vpnRow({ id: 4, name: 'vpn-four', port: 1196, clientCount: 0 }),
      ],
    );

    expect(renderedIds(container)).toEqual(['1', '2', '3', '4']);
  });
});

describe('inbound order: hero/stats/rail count the merged list', () => {
  it('shows merged totals for 1 Xray + 1 VPN row', () => {
    const mergedStats = [
      { id: 2, enable: true, up: 0, down: 0, total: 0 },
      { id: 2, enable: true, up: 0, down: 0, total: 0 },
    ];
    const mergedRail = [
      { id: 2, protocol: 'vless', port: 8080, remark: 'xray-two', enable: true },
      { id: 2, protocol: 'openvpn', port: 1194, remark: 'wqf', enable: true },
    ];

    const { container } = renderWithProviders(
      <>
        <InboundsHero count={2} />
        <InboundsStats
          dbInbounds={mergedStats}
          totals={{ up: 0, down: 0 }}
          clients={2}
          online={0}
        />
        <InboundsRail dbInbounds={mergedRail} totals={{ up: 0, down: 0 }} online={0} />
      </>,
      { queryClient: makeTestQueryClient() },
    );

    const text = container.textContent ?? '';
    expect(text).toContain('2 Active Ports');
    // Total inbounds card: 02 PORTS, 2 Enabled.
    expect(text).toContain('02 PORTS');
    expect(text).toMatch(/2\s+Enabled/);
    // Clients card: 02 USERS (1 Xray + 1 VPN client).
    expect(text).toContain('02 USERS');
    // Rail: 2 nodes, both protocols, both listening ports.
    expect(text).toContain('2 NODES OPTIMAL');
    expect(text).toContain('VLESS PROTOCOL');
    expect(text).toContain('OPENVPN PROTOCOL');
    expect(text).toContain('1 INBOUNDS (50%)');
    expect(text).toContain(':8080 · :1194');
  });
});
