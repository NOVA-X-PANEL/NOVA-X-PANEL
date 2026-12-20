import { describe, it, expect } from 'vitest';
import { designSchema, initial } from '../pages/sub/design';
import { canAccessRoute } from '../pg-ui/utils/rbac';
describe('Subscription Designer', () => {
  it('retains the exact v1 payload and independent permissions from client pages', () => {
    expect(designSchema.parse(initial)).toEqual(initial);
    for (const admin of [
      { role: { is_owner: true } },
      { role: { permissions: { settings: { read: true } } } },
      { role: { permissions: { clients: { read: true } } } },
      {},
    ]) {
      expect(canAccessRoute(admin, '/subscription-designer')).toBe(
        canAccessRoute(admin, '/settings'),
      );
    }
  });
  it('supports additional content and separately styled usage metrics', () => {
    const design = {
      ...initial,
      order: ['note', ...initial.order, 'guide'],
      styles: { left: { size: 16, background: '#223344' }, used: { weight: '700' } },
      meter: 'rings',
      metrics: 'left-first',
      phone: 'single',
      columns: 'double',
      labels: { guide: 'One\nTwo' },
    };
    expect(designSchema.parse(design)).toEqual(design);
  });
  it.each([
    { meter: 'html' },
    { styles: { left: { size: 400 } } },
    { canvas: 'url(x)' },
    { labels: { note: '<script>' } },
    { order: ['usage', 'header', 'usage'] },
    { hidden: ['access'] },
    { styles: { page: { html: 'x' } } },
  ])('rejects invalid overrides %j', (delta) => {
    expect(designSchema.safeParse({ ...initial, ...delta }).success).toBe(false);
  });
});
