import { readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

/*
 * Contract tests for the multi-inbound entitlement pickers in the VPN
 * module client forms and the unified Inbounds page.
 *
 * The defect class pinned here shipped to production: the OpenVPN
 * add/edit client forms rendered their inbound-entitlement picker only
 * when the panel had MORE THAN ONE inbound (`length > 1`), so on the
 * common single-inbound panel the picker never appeared and admins
 * could not see or choose a client's inbound. The backend was healthy
 * the whole time — a pure render-gate defect that neither tsc nor the
 * build can see, and the 3000-line page is impractical to render in
 * jsdom. The contract asserted is: every module client form renders its
 * entitlement control whenever at least one inbound exists, and the
 * unified list fetch is not gated on write permissions (view-only
 * admins must still see the VPN rows the backend serves them).
 */

const srcRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const read = (rel: string) => readFileSync(join(srcRoot, rel), 'utf8');

describe('VPN entitlement picker render gates', () => {
  it('OpenVPN add/edit client forms render the picker with a single inbound', () => {
    const page = read('pages/openvpn/OpenVPNPage.tsx');
    // No entitlement block may be hidden behind a > 1 count gate.
    expect(page).not.toMatch(/inbounds\?\.length \|\| 0\) > 1/);
    // Both forms (add + edit) gate their inboundIds field on > 0.
    const gates = page.match(/\(status\?\.inbounds\?\.length \|\| 0\) > 0/g) ?? [];
    const fields = page.match(/<Form\.Item name="inboundIds"/g) ?? [];
    expect(fields.length).toBe(2);
    expect(gates.length).toBeGreaterThanOrEqual(2);
  });

  it('VpnModulePage client form renders the picker whenever inbounds exist', () => {
    const page = read('pages/vpn-module/VpnModulePage.tsx');
    expect(page).toMatch(/\{inbounds\.length > 0 && \(\s*<Form\.Item name="inboundIds"/);
  });

  it('unified inbound list fetch is not gated on create/edit permission', () => {
    const page = read('pages/inbounds/InboundsPage.tsx');
    expect(page).not.toMatch(/useUnifiedInbounds\(canCreate \|\| canEdit\)/);
    expect(page).toMatch(/useUnifiedInbounds\(\)/);
  });

  it('sidebar has no OpenConnect/L2TP entries, but their routes + RBAC entries stay', () => {
    const sidebar = read('layouts/AppSidebar.tsx');
    // No tab entries for the standalone module pages (the unified
    // Inbounds page owns their inbound management now) ...
    expect(sidebar).not.toMatch(/key: '\/openconnect'/);
    expect(sidebar).not.toMatch(/key: '\/l2tp'/);
    // ... while OpenVPN's own entry remains.
    expect(sidebar).toMatch(/key: '\/openvpn'/);
    // Deep links must keep working: routes and the route-access map
    // still carry both paths (the unified page links "manage clients"
    // to them).
    const routes = read('routes.tsx');
    expect(routes).toMatch(/path: 'openconnect'/);
    expect(routes).toMatch(/path: 'l2tp'/);
    const rbac = read('pg-ui/utils/rbac.ts');
    expect(rbac).toMatch(/'\/openconnect': \[/);
    expect(rbac).toMatch(/'\/l2tp': \[/);
  });
});
