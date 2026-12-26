import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { ConfigProvider } from 'antd';
import { MemoryRouter } from 'react-router';
import { afterEach, describe, expect, it, vi } from 'vitest';

import '@/pages/clients/ClientBulkAdjustModal';
import ClientsPage from '@/pages/clients/ClientsPage';
import { readClientDefaults } from '@/lib/clients/default-limits';
import { HttpUtil, Msg } from '@/utils';
import { renderWithProviders } from './test-utils';

vi.mock('@/pg-ui/service/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/pg-ui/service/api')>()),
  useGetAdminsSimple: () => ({
    data: { admins: [{ id: 9, username: 'Recipient', status: 'active' }] },
  }),
}));

let owner = false;
vi.mock('@/pg-ui/hooks/use-admin', () => ({
  useAdmin: () => ({ admin: { id: 8, role: { is_owner: owner } }, isLoading: false }),
}));

const api = '/panel/api/clients';
const rows = ['unlimited', 'limited', 'other'].map((name, i) => ({
  id: i + 1,
  email: name + '@example.test',
  enable: true,
  ownerAdminId: i === 2 ? 9 : 8,
  expiryTime: 2100000000000,
  totalGB: i === 0 ? 0 : 1024 ** 3,
}));

async function openClients(mobile = false, items = rows) {
  if (mobile) {
    const match = window.matchMedia.bind(window);
    vi.spyOn(window, 'matchMedia').mockImplementation((query) => {
      const media = match(query);
      if (query === '(max-width: 768px)') Object.defineProperty(media, 'matches', { value: true });
      return media;
    });
  }
  vi.spyOn(HttpUtil, 'get').mockImplementation(async (url) => {
    if (url.startsWith(api + '/list/paged?'))
      return new Msg(true, '', {
        items,
        page: 1,
        pageSize: Math.max(25, items.length),
        total: items.length,
        filtered: items.length,
      });
    if (url.endsWith('/server/status')) return new Msg(true, '', {});
    if (url === '/panel/api/setting/all') return new Msg(true, '', {});
    return new Msg(true, '', []);
  });
  const post = vi.spyOn(HttpUtil, 'post').mockImplementation(async (url) => {
    if (url.endsWith('/onlines')) return new Msg(true, '', []);
    if (url === api + '/bulkAdjust') return new Msg(true, '', { adjusted: 1 });
    if (url === '/panel/api/setting/defaultSettings')
      return new Msg(true, '', { pageSize: Math.max(25, items.length) });
    return new Msg(true, '', {});
  });
  renderWithProviders(
    <MemoryRouter initialEntries={['/panel/clients']}>
      <ConfigProvider theme={{ token: { motion: false } }}>
        <ClientsPage />
      </ConfigProvider>
    </MemoryRouter>,
  );
  const email = await screen.findByText(rows[0]!.email, {}, { timeout: 8000 });
  return {
    post,
    row: within(email.closest<HTMLElement>(mobile ? '.client-card' : '.ant-table-row')!),
  };
}

afterEach(() => {
  vi.restoreAllMocks();
  owner = false;
  localStorage.removeItem('nova.clientDefaults');
  localStorage.removeItem('clientsFilterState');
});

describe('Clients management', () => {
  it.each([false, true])('shows owner transfer and keeps clone, mobile=%s', async (mobile) => {
    owner = true;
    const { row } = await openClients(mobile);
    if (mobile) fireEvent.click(row.getByRole('button', { name: /^more$/i }));
    const role = mobile ? 'menuitem' : 'button';
    const transfer = await screen.findAllByRole(role, { name: /Transfer to Admin/i });
    expect(await screen.findAllByRole(role, { name: /^Clone$/i })).toBeTruthy();
    if (!mobile) {
      expect(transfer[0]!.textContent).toBe('');
      expect(row.getByText('U')).toBeTruthy();
    }
    fireEvent.click(transfer[0]!);
    const modal = within(await screen.findByRole('dialog', {}, { timeout: 8000 }));
    expect(modal.getByText('Transfer to Admin')).toBeTruthy();
    expect(modal.getByRole('combobox')).toBeTruthy();
  });

  it('keeps the single-line actions separate from enable and status separate from speed', async () => {
    const { row } = await openClients();
    const actions = row.getByRole('button', { name: /^Clone$/i }).closest('td')!;
    expect(actions.querySelectorAll('.nx-client-action-bar button')).toHaveLength(6);
    expect(row.getByRole('switch').closest('td')).toBe(actions.nextElementSibling);
    const headers = screen.getAllByRole('columnheader').map((th) => th.textContent);
    expect(headers.slice(1, 5)).toEqual(['Actions', 'Enabled', 'Online', 'Client']);
    expect(headers).toContain('Speed');
  });

  it('renders only the viewport for large lists but selects the entire page', async () => {
    const items = Array.from({ length: 100 }, (_, i) => ({
      ...rows[0]!,
      id: i + 1,
      email: i ? `demo-${i}@example.test` : rows[0]!.email,
    }));
    const { row } = await openClients(false, items);
    expect(document.querySelectorAll('.ant-table-row').length).toBeLessThan(items.length);
    const all = document.querySelector<HTMLInputElement>('thead input[type=checkbox]')!;
    fireEvent.click(all);
    expect((row.getByRole('checkbox') as HTMLInputElement).checked).toBe(true);
    expect(screen.getByText(/100 selected|selected.*100/i)).toBeTruthy();
  });

  it('keeps defaults editable without granting transfer to an operator', async () => {
    const { row } = await openClients();
    expect(row.queryByRole('button', { name: /Transfer to Admin/i })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: /Client Defaults/i }));
    const inputs = screen.getAllByRole('spinbutton');
    fireEvent.change(inputs[0]!, { target: { value: '2' } });
    fireEvent.change(inputs[1]!, { target: { value: '4' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(readClientDefaults()).toEqual({ limitIp: 2, limitHwid: 4 });
  });

  it.each([
    [false, false],
    [false, true],
    [true, false],
    [true, true],
  ] as const)(
    'posts the form target and unlimited preference (all=%s skip=%s)',
    async (all, skip) => {
      const { post, row } = await openClients();
      fireEvent.click(row.getByRole('checkbox'));
      fireEvent.click(screen.getByRole('button', { name: /^more$/i }));
      fireEvent.click(await screen.findByRole('menuitem', { name: 'Adjust' }));
      const dialog = within(await screen.findByRole('dialog', {}, { timeout: 8000 }));
      if (all) fireEvent.click(dialog.getByRole('radio', { name: /All clients/i }));
      if (!skip) fireEvent.click(dialog.getByRole('checkbox', { name: /Skip unlimited users/i }));
      fireEvent.change(dialog.getByRole('spinbutton', { name: 'Add days' }), {
        target: { value: '1' },
      });
      fireEvent.click(dialog.getByRole('button', { name: 'Apply' }));
      await waitFor(() =>
        expect(post).toHaveBeenCalledWith(
          api + '/bulkAdjust',
          expect.objectContaining({
            all,
            skipUnlimited: skip,
            addDays: 1,
            emails: all ? [] : [rows[0]!.email],
          }),
          expect.anything(),
        ),
      );
    },
  );
  it('opens all from the toolbar without selecting a page', async () => {
    await openClients();
    fireEvent.click(screen.getByRole('button', { name: 'Bulk Adjust All Clients' }));
    const dialog = within(await screen.findByRole('dialog', {}, { timeout: 8000 }));
    expect(dialog.queryByRole('radio')).toBeNull();
    expect(
      dialog.getByRole<HTMLInputElement>('checkbox', { name: /Skip unlimited users/i }).checked,
    ).toBe(true);
  });
});
