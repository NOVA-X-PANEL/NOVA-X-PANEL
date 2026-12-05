import { expect, test } from 'vitest';

import { buildBulkDeleteSelection, inboundRowKey } from '@/pages/inbounds/list/selection';
import type { DBInboundRecord } from '@/pages/inbounds/list/types';

/*
 * The unified inbound list mixes Xray rows and VPN registry rows whose
 * id sequences overlap. Selection must be keyed compositely, and the
 * bulk-delete split must route each selected row to its own family —
 * an Xray id must never be sent to a module endpoint or vice versa.
 */

function row(partial: Partial<DBInboundRecord>): DBInboundRecord {
  return partial as unknown as DBInboundRecord;
}

test('row keys are composite and collision-free across families', () => {
  const xray = row({ id: 5 });
  const vpn = row({ id: 5, vpnKind: 'openvpn' });
  expect(inboundRowKey(xray)).toBe('xray:5');
  expect(inboundRowKey(vpn)).toBe('vpn:openvpn:5');
  expect(inboundRowKey(xray)).not.toBe(inboundRowKey(vpn));
});

test('bulk selection splits families and flags default VPN rows', () => {
  const rows = [
    row({ id: 1 }),
    row({ id: 2 }),
    row({ id: 1, vpnKind: 'openvpn', vpnIsDefault: true }),
    row({ id: 3, vpnKind: 'l2tp' }),
    row({ id: 9, vpnKind: 'openconnect' }),
  ];
  const keys = [inboundRowKey(rows[0]), inboundRowKey(rows[2]), inboundRowKey(rows[3])];
  const sel = buildBulkDeleteSelection(rows, keys);
  expect(sel.xrayIds).toEqual([1]);
  expect(sel.vpnRows).toEqual([
    { kind: 'openvpn', id: 1, isDefault: true },
    { kind: 'l2tp', id: 3, isDefault: false },
  ]);
});

test('unselected rows are not included even with colliding ids', () => {
  const rows = [row({ id: 4 }), row({ id: 4, vpnKind: 'ikev2' })];
  const sel = buildBulkDeleteSelection(rows, [inboundRowKey(rows[1])]);
  expect(sel.xrayIds).toEqual([]);
  expect(sel.vpnRows).toEqual([{ kind: 'ikev2', id: 4, isDefault: false }]);
});

test('empty selection yields empty families', () => {
  const sel = buildBulkDeleteSelection([row({ id: 1 })], []);
  expect(sel).toEqual({ xrayIds: [], vpnRows: [] });
});
