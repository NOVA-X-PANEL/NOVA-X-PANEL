import { screen } from '@testing-library/react';
import { expect, test } from 'vitest';
import { renderWithProviders } from './test-utils';
import { InboundsHero } from '@/pages/inbounds/InboundsChrome';
import { ClientsHero } from '@/pages/clients/ClientsChrome';
import { TelegramBanner } from '@/pages/index/TelegramBanner';
import { DonateBanner } from '@/pages/index/DonateBanner';

test('inbounds header reports the provided count without claiming an Xray version', () => {
  const view = renderWithProviders(<InboundsHero count={27} />);
  expect(screen.getByRole('heading').textContent).toBe('Inbounds');
  expect(screen.getByText('27')).toBeTruthy();
  expect(view.container.textContent).not.toContain('ARMED');
});
test('client header keeps zero online distinct from total', () => {
  renderWithProviders(<ClientsHero total={93} online={0} />);
  expect(screen.getByText('93')).toBeTruthy();
  expect(screen.getByText('0')).toBeTruthy();
});
test('community actions preserve both external destinations', () => {
  renderWithProviders(
    <>
      <TelegramBanner />
      <DonateBanner />
    </>,
  );
  expect(screen.getAllByRole('link').map((a) => a.getAttribute('href'))).toEqual([
    'https://t.me/NOVA_X_PANELL',
    'https://reymit.ir/nova-x',
  ]);
});
