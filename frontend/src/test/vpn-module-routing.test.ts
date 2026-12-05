import { expect, test } from 'vitest';

import { moduleBaseForKind, modulePageForKind } from '@/pages/inbounds/vpn/api';
import type { VpnInboundKind } from '@/api/queries/useUnifiedInbounds';

/*
 * Per-kind routing for VPN rows on the unified pages: every kind must
 * land on its own module's endpoints (IKEv2 shares the L2TP/IPsec
 * module), never on the Xray inbound endpoints.
 */

const KINDS: VpnInboundKind[] = ['openvpn', 'openconnect', 'ikev2', 'l2tp'];

test('module base routes each kind to its module API', () => {
  expect(moduleBaseForKind('openvpn')).toBe('/panel/api/openvpn');
  expect(moduleBaseForKind('openconnect')).toBe('/panel/api/openconnect');
  expect(moduleBaseForKind('ikev2')).toBe('/panel/api/l2tp');
  expect(moduleBaseForKind('l2tp')).toBe('/panel/api/l2tp');
  for (const kind of KINDS) {
    expect(moduleBaseForKind(kind)).not.toContain('/inbounds');
  }
});

test('module page routes each kind to its module page', () => {
  expect(modulePageForKind('openvpn')).toBe('/openvpn');
  expect(modulePageForKind('openconnect')).toBe('/openconnect');
  expect(modulePageForKind('ikev2')).toBe('/l2tp');
  expect(modulePageForKind('l2tp')).toBe('/l2tp');
});
