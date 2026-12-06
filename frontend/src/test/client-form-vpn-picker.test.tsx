import { describe, it, expect, vi, beforeEach } from 'vitest';
import { fireEvent, waitFor, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';

import { HttpUtil, Msg } from '@/utils';
import ClientFormModal from '@/pages/clients/ClientFormModal';
import type { ClientRecord } from '@/hooks/useClients';
import { renderWithProviders } from './test-utils';

/*
 * The Clients create/edit form's inbound picker is ONE multi-select for
 * every inbound kind: Xray inbounds keep their numeric values, and the
 * VPN module inbounds (from GET /panel/api/unified-inbounds) render as
 * kind groups. The regression pinned here is the user's report: on a
 * panel whose inbounds are all VPN-module inbounds, the picker showed
 * "No data" and the client could not be attached to anything.
 */

const VPN_ENTRIES = [
  {
    family: 'vpn',
    kind: 'openvpn',
    id: 3,
    remark: 'Main VPN',
    name: 'server',
    port: 1194,
    enable: true,
    isDefault: true,
  },
  {
    family: 'vpn',
    kind: 'openconnect',
    id: 4,
    remark: '',
    name: 'default',
    port: 4443,
    enable: true,
  },
  {
    family: 'vpn',
    kind: 'l2tp',
    id: 5,
    remark: 'Legacy L2TP',
    name: 'default',
    port: 0,
    enable: true,
  },
];

function mockUnifiedInbounds(entries: unknown = VPN_ENTRIES) {
  vi.spyOn(HttpUtil, 'get').mockImplementation(async (url: string) => {
    if (url.includes('/panel/api/unified-inbounds')) {
      return new Msg(true, '', entries);
    }
    if (url.includes('/panel/api/inbounds/options')) {
      return new Msg(true, '', []);
    }
    return new Msg(true, '', {});
  });
}

function renderModal(props: Partial<React.ComponentProps<typeof ClientFormModal>> = {}) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const save = vi.fn().mockResolvedValue({ success: true });
  renderWithProviders(
    <QueryClientProvider client={queryClient}>
      <ClientFormModal
        open
        mode="add"
        client={null}
        inbounds={[]}
        save={save}
        onOpenChange={() => {}}
        {...props}
      />
    </QueryClientProvider>,
  );
  return { save };
}

function inboundSelect(): Element {
  const label = Array.from(document.querySelectorAll('.ant-form-item-label label')).find((l) =>
    (l.textContent ?? '').includes('Attached inbounds'),
  );
  const item = label?.closest('.ant-form-item');
  const select = item?.querySelector('.ant-select');
  if (!select) throw new Error('inbound picker not rendered');
  return select;
}

async function openPicker() {
  const select = await waitFor(() => inboundSelect());
  fireEvent.mouseDown(select);
  await waitFor(() => {
    expect(document.querySelectorAll('.ant-select-item-option').length).toBeGreaterThan(0);
  });
}

function dropdownTexts(selector: string): string[] {
  return Array.from(document.querySelectorAll(selector)).map((el) =>
    (el.textContent ?? '').trim(),
  );
}

function clickOption(text: string) {
  const option = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
    (o) => (o.textContent ?? '').trim() === text,
  );
  if (!option) throw new Error(`option '${text}' not found`);
  fireEvent.click(option);
}

function inputByLabel(text: string) {
  const label = Array.from(document.querySelectorAll('.ant-form-item-label label')).find((l) =>
    (l.textContent ?? '').includes(text),
  );
  const input = label?.closest('.ant-form-item')?.querySelector('input');
  if (!input) throw new Error(`input for '${text}' not found`);
  return input as HTMLInputElement;
}

beforeEach(() => {
  mockUnifiedInbounds();
});

describe('ClientFormModal unified inbound picker', () => {
  it('renders VPN kind groups when the panel has no Xray inbounds at all', async () => {
    renderModal();
    await openPicker();

    const groups = dropdownTexts('.ant-select-item-group');
    expect(groups).toContain('OpenVPN');
    expect(groups).toContain('OpenConnect (Cisco)');
    expect(groups).toContain('L2TP/IPsec');

    const options = dropdownTexts('.ant-select-item-option');
    expect(options).toContain('Main VPN (:1194)');
    expect(options).toContain('default (:4443)');
    expect(options).toContain('Legacy L2TP');
    expect(document.body.textContent).not.toContain('No data');
  });

  it('submits a VPN-only create with per-kind vpnInboundIds and empty Xray ids', async () => {
    const { save } = renderModal();
    await openPicker();
    clickOption('Main VPN (:1194)');
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    const payload = save.mock.calls[0][0] as {
      inboundIds: number[];
      vpnInboundIds?: Record<string, number[]>;
    };
    expect(payload.inboundIds).toEqual([]);
    expect(payload.vpnInboundIds).toBeDefined();
    expect(payload.vpnInboundIds?.openvpn).toEqual([3]);
    // Kinds visible in the picker are represented even when unselected,
    // so the backend sync semantics stay explicit.
    expect(payload.vpnInboundIds?.openconnect).toEqual([]);
    expect(payload.vpnInboundIds?.l2tp).toEqual([]);
  });

  it('submits the explicit OpenVPN credential pair for a userpass inbound', async () => {
    mockUnifiedInbounds(VPN_ENTRIES.map((e) => (e.kind === 'openvpn' ? { ...e, authMode: 'userpass' } : e)));
    const { save } = renderModal();
    await openPicker();
    clickOption('Main VPN (:1194)');

    const userInput = inputByLabel('OpenVPN username');
    const passInput = inputByLabel('OpenVPN password');
    fireEvent.change(userInput, { target: { value: 'vpn_alice' } });
    fireEvent.change(passInput, { target: { value: 's3cret-pw' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    const payload = save.mock.calls[0][0] as {
      vpnCredentials?: { openvpn?: { username: string; password: string; certOnly?: boolean } };
    };
    expect(payload.vpnCredentials?.openvpn?.username).toBe('vpn_alice');
    expect(payload.vpnCredentials?.openvpn?.password).toBe('s3cret-pw');
    expect(payload.vpnCredentials?.openvpn?.certOnly).toBeFalsy();
  });

  it('refuses a create with exactly one OpenVPN credential field filled', async () => {
    mockUnifiedInbounds(VPN_ENTRIES.map((e) => (e.kind === 'openvpn' ? { ...e, authMode: 'userpass' } : e)));
    const { save } = renderModal();
    await openPicker();
    clickOption('Main VPN (:1194)');

    // Username without password: the pair is required as a pair.
    fireEvent.change(inputByLabel('OpenVPN username'), { target: { value: 'vpn_alice' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await new Promise((r) => setTimeout(r, 300));
    expect(save).not.toHaveBeenCalled();

    // Password without username: same refusal.
    fireEvent.change(inputByLabel('OpenVPN username'), { target: { value: '' } });
    fireEvent.change(inputByLabel('OpenVPN password'), { target: { value: 's3cret-pw' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await new Promise((r) => setTimeout(r, 300));
    expect(save).not.toHaveBeenCalled();
  });

  it('submits certificate-only OpenVPN sign-in when both credential fields are left empty (fixed13b)', async () => {
    mockUnifiedInbounds(VPN_ENTRIES.map((e) => (e.kind === 'openvpn' ? { ...e, authMode: 'userpass' } : e)));
    const { save } = renderModal();
    await openPicker();
    clickOption('Main VPN (:1194)');

    // The user's literal order: an unfilled pair means "no username
    // and password" — the create goes through as certificate-only
    // without touching the cert-only switch and without a refusal.
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    const payload = save.mock.calls[0][0] as {
      vpnCredentials?: { openvpn?: { username: string; password: string; certOnly?: boolean } };
    };
    expect(payload.vpnCredentials?.openvpn?.certOnly).toBe(true);
    expect(payload.vpnCredentials?.openvpn?.password).toBe('');
  });

  it('submits certificate-only OpenVPN sign-in when the cert-only switch is on (fixed13)', async () => {
    mockUnifiedInbounds(VPN_ENTRIES.map((e) => (e.kind === 'openvpn' ? { ...e, authMode: 'userpass' } : e)));
    const { save } = renderModal();
    await openPicker();
    clickOption('Main VPN (:1194)');

    // The certificate-only switch is the explicit expression of the
    // same state an empty field pair submits (fixed13b).
    const toggle = screen.getByRole('switch', { name: /certificate-only/i });
    fireEvent.click(toggle);
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
    const payload = save.mock.calls[0][0] as {
      vpnCredentials?: { openvpn?: { username: string; password: string; certOnly?: boolean } };
    };
    expect(payload.vpnCredentials?.openvpn?.certOnly).toBe(true);
    expect(payload.vpnCredentials?.openvpn?.password).toBe('');
  });

  it('pre-selects the client\'s current VPN attachments in edit mode', async () => {
    const client = {
      email: 'vpnuser',
      uuid: '11111111-1111-1111-1111-111111111111',
      subId: 'subvpnuser',
      enable: true,
    } as unknown as ClientRecord;
    renderModal({
      mode: 'edit',
      client,
      attachedIds: [],
      attachedVpnInboundIds: { openvpn: [3], l2tp: [5] },
    });

    // The seeded attachments show as selected options once the picker
    // opens (responsive tag collapsing makes the closed control an
    // unreliable witness in jsdom).
    await openPicker();
    const selected = Array.from(
      document.querySelectorAll('.ant-select-item-option-selected'),
    ).map((el) => (el.textContent ?? '').trim());
    expect(selected).toContain('Main VPN (:1194)');
    expect(selected).toContain('Legacy L2TP');
    const unselected = Array.from(
      document.querySelectorAll('.ant-select-item-option:not(.ant-select-item-option-selected)'),
    ).map((el) => (el.textContent ?? '').trim());
    expect(unselected).toContain('default (:4443)');
  });
});
