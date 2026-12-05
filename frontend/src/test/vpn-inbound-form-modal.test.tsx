import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';

import { VpnInboundFormModal } from '@/pages/inbounds/vpn/VpnInboundModals';
import {
  createVpnInbound,
  fetchModuleInbound,
  formValuesFromRow,
  updateVpnInbound,
} from '@/pages/inbounds/vpn/api';

import { renderWithProviders } from './test-utils';

vi.mock('@/pages/inbounds/vpn/api', () => ({
  createVpnInbound: vi.fn(async () => undefined),
  updateVpnInbound: vi.fn(async () => undefined),
  fetchModuleInbound: vi.fn(async () => null),
  formValuesFromRow: vi.fn(() => ({})),
  // Faithful stand-in for the real validator's contract (bare host/IP
  // only); the real implementation is covered in vpn-listen-api.test.ts.
  isValidListenAddress: vi.fn(
    (v: string) => v.trim() === '' || (!v.includes('://') && !v.includes('/') && !v.includes('@')),
  ),
}));

const createMock = vi.mocked(createVpnInbound);
const updateMock = vi.mocked(updateVpnInbound);
const fetchMock = vi.mocked(fetchModuleInbound);
const formValuesMock = vi.mocked(formValuesFromRow);

function renderModal(onSaved = vi.fn(), onClose = vi.fn()) {
  renderWithProviders(
    <VpnInboundFormModal open kind="openvpn" editingId={null} onClose={onClose} onSaved={onSaved} />,
  );
  return { onSaved, onClose };
}

function fillNameAndSave() {
  const nameInput = document.getElementById('name');
  if (!nameInput) throw new Error('name input not rendered');
  fireEvent.change(nameInput, { target: { value: 'fresh-vpn' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
}

// Regression test for the "create a VPN inbound and nothing happens"
// report: the form modal used App.useApp() for its toasts, but the app
// never mounts antd's <App> provider, so the returned message API was
// an empty object — messageApi.success() threw inside the submit
// handler, the handler's own catch threw again on messageApi.error(),
// and onSaved/onClose never ran (no toast, no list refresh, modal
// stuck open). renderWithProviders mirrors production: no <App>
// provider either, so the old code fails these tests the same way.
describe('VpnInboundFormModal create flow', () => {
  beforeEach(() => {
    createMock.mockReset();
    createMock.mockResolvedValue({ success: true } as Awaited<ReturnType<typeof createVpnInbound>>);
  });

  it('closes, refreshes and toasts after a successful create', async () => {
    const { onSaved, onClose } = renderModal();
    fillNameAndSave();

    await waitFor(() => expect(onSaved).toHaveBeenCalledTimes(1));
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(createMock).toHaveBeenCalledTimes(1);
    expect(await screen.findByText('Inbound created')).toBeTruthy();
  });

  it('surfaces a create failure as an error toast and stays open', async () => {
    createMock.mockRejectedValue(new Error('port already in use'));
    const { onSaved, onClose } = renderModal();
    fillNameAndSave();

    expect(await screen.findByText('port already in use')).toBeTruthy();
    expect(onSaved).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });
});

// Feature A: the listen-address section mirrors the Xray form's
// share-address UX — Automatic hides the address field entirely;
// Custom reveals it, validates it, and the value round-trips through
// the submit payload (buildBody folds mode+field into remoteHost).
describe('VpnInboundFormModal listen address', () => {
  beforeEach(() => {
    createMock.mockReset();
    createMock.mockResolvedValue({ success: true } as Awaited<ReturnType<typeof createVpnInbound>>);
    updateMock.mockReset();
    updateMock.mockResolvedValue({ success: true } as Awaited<ReturnType<typeof updateVpnInbound>>);
    fetchMock.mockReset();
    fetchMock.mockResolvedValue(null);
    formValuesMock.mockReset();
    formValuesMock.mockImplementation(() => ({}));
  });

  async function chooseListenMode(optionText: string) {
    const input = document.getElementById('listenMode');
    if (!input) throw new Error('listenMode select not rendered');
    const select = input.closest('.ant-select') as HTMLElement;
    fireEvent.mouseDown(select.querySelector('.ant-select-selector') ?? select);
    const option = await waitFor(() => {
      const found = Array.from(document.querySelectorAll('.ant-select-item-option')).find(
        (o) => (o.textContent ?? '').trim() === optionText,
      );
      if (!found) throw new Error(`option ${optionText} not rendered`);
      return found;
    });
    fireEvent.click(option);
  }

  it('defaults to Automatic and hides the custom address field', async () => {
    renderModal();
    expect(document.getElementById('listenMode')).toBeTruthy();
    expect(document.getElementById('remoteHost')).toBeNull();

    fillNameAndSave();
    await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
    const values = createMock.mock.calls[0][1];
    expect(values.listenMode ?? 'auto').toBe('auto');
  });

  async function revealedHostInput(): Promise<HTMLElement> {
    return waitFor(() => {
      const el = document.getElementById('remoteHost');
      if (!el) throw new Error('remoteHost input not revealed by Custom mode');
      return el;
    });
  }

  it('reveals the address field in Custom mode and submits it', async () => {
    renderModal();
    await chooseListenMode('Custom');

    const hostInput = await revealedHostInput();
    fireEvent.change(hostInput, { target: { value: 'vpn.example.com' } });

    fillNameAndSave();
    await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
    const values = createMock.mock.calls[0][1];
    expect(values.listenMode).toBe('custom');
    expect(values.remoteHost).toBe('vpn.example.com');
  });

  it('rejects an invalid custom address and does not submit', async () => {
    renderModal();
    await chooseListenMode('Custom');
    const hostInput = await revealedHostInput();
    fireEvent.change(hostInput, { target: { value: 'https://bad.example/x' } });

    fillNameAndSave();
    expect(
      await screen.findByText('Enter a valid IP address or hostname (no scheme or port)'),
    ).toBeTruthy();
    expect(createMock).not.toHaveBeenCalled();
  });

  it('round-trips a stored custom address when editing', async () => {
    fetchMock.mockResolvedValue({
      id: 7,
      name: 'stored',
      enable: true,
    } as Awaited<ReturnType<typeof fetchModuleInbound>>);
    formValuesMock.mockImplementation(() => ({
      name: 'stored',
      listenMode: 'custom',
      remoteHost: 'preset.example.com',
    }));

    renderWithProviders(
      <VpnInboundFormModal open kind="openvpn" editingId={7} onClose={vi.fn()} onSaved={vi.fn()} />,
    );

    const hostInput = (await waitFor(() => {
      const el = document.getElementById('remoteHost');
      if (!el) throw new Error('remoteHost input not rendered for a custom row');
      return el;
    })) as HTMLInputElement;
    expect(hostInput.value).toBe('preset.example.com');

    const saveButton = await waitFor(() => {
      const el = document.querySelector('.ant-modal .ant-btn-primary');
      if (!el) throw new Error('save button not rendered');
      return el;
    });
    fireEvent.click(saveButton);
    await waitFor(() => expect(updateMock).toHaveBeenCalledTimes(1));
    const values = updateMock.mock.calls[0][2];
    expect(values.listenMode).toBe('custom');
    expect(values.remoteHost).toBe('preset.example.com');
  });
});
