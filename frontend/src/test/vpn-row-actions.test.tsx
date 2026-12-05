import { expect, test } from 'vitest';

import { buildVpnRowActionsMenu } from '@/pages/inbounds/list/VpnRowActions';
import type { DBInboundRecord } from '@/pages/inbounds/list/types';

/*
 * The unified Inbounds page's VPN row menu mirrors the Xray row menu:
 * Export All URLs, Export All URLs — Subscription, Export Inbound,
 * Reset Traffic, Clone, Attach Existing Clients…, Delete — in that
 * order, with the VPN rows' own Info / Manage clients entries between
 * the attach item and the delete divider. Registry deletes are
 * guard-free (any inbound, default included, can be deleted), so
 * Delete is never disabled. The write actions are owner-only
 * (canManage); Info and Manage clients stay available to any viewer so
 * scoped admins can still reach the module page.
 */

const t = (k: string) => k;

function record(vpnIsDefault?: boolean): DBInboundRecord {
  return {
    id: 7,
    vpnKind: 'openvpn',
    vpnIsDefault,
  } as unknown as DBInboundRecord;
}

function itemByKey(items: ReturnType<typeof buildVpnRowActionsMenu>, key: string) {
  return (items ?? []).find(
    (it) => it && typeof it === 'object' && 'key' in it && it.key === key,
  ) as { disabled?: boolean } | undefined;
}

function keysOf(items: ReturnType<typeof buildVpnRowActionsMenu>): string[] {
  return (items ?? [])
    .filter((it) => it && typeof it === 'object' && 'key' in it)
    .map((it) => String((it as { key: unknown }).key));
}

test('owner menu carries the seven Xray actions in Xray order', () => {
  const items = buildVpnRowActionsMenu({ record: record(false), t, canManage: true });
  const keys = keysOf(items);
  const xrayOrder = ['export', 'subs', 'clipboard', 'resetTraffic', 'clone', 'attachExisting'];
  expect(keys.slice(0, xrayOrder.length)).toEqual(xrayOrder);
  expect(keys[keys.length - 1]).toBe('delete');
});

test('default VPN inbound: delete present and NOT disabled (guard-free delete)', () => {
  const items = buildVpnRowActionsMenu({ record: record(true), t, canManage: true });
  expect(itemByKey(items, 'manage')).toBeDefined();
  expect(itemByKey(items, 'edit')).toBeDefined();
  expect(itemByKey(items, 'delete')).toBeDefined();
  expect(itemByKey(items, 'delete')?.disabled).toBeFalsy();
});

test('non-default VPN inbound: delete enabled for owners', () => {
  const items = buildVpnRowActionsMenu({ record: record(false), t, canManage: true });
  expect(itemByKey(items, 'delete')?.disabled).toBeFalsy();
});

test('non-owner viewer: only info + manage clients, no write actions', () => {
  const items = buildVpnRowActionsMenu({ record: record(false), t, canManage: false });
  expect(itemByKey(items, 'manage')).toBeDefined();
  expect(itemByKey(items, 'info')).toBeDefined();
  for (const key of [
    'export',
    'subs',
    'clipboard',
    'resetTraffic',
    'clone',
    'attachExisting',
    'edit',
    'delete',
  ]) {
    expect(itemByKey(items, key)).toBeUndefined();
  }
});

test('subscriptions item hidden when subscriptions are disabled', () => {
  const items = buildVpnRowActionsMenu({
    record: record(false),
    t,
    canManage: true,
    subEnable: false,
  });
  expect(itemByKey(items, 'subs')).toBeUndefined();
  expect(itemByKey(items, 'export')).toBeDefined();
});

test('info action is present for owners and viewers alike', () => {
  for (const canManage of [true, false]) {
    const items = buildVpnRowActionsMenu({ record: record(false), t, canManage });
    expect(itemByKey(items, 'info')).toBeDefined();
  }
});
