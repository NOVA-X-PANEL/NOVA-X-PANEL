import { z } from 'zod';
export const blocks = ['header', 'announcement', 'usage', 'access', 'footer'] as const;
export const extras = ['note', 'guide'] as const;
const all = [...blocks, ...extras] as const;
export type Block = (typeof all)[number];
export const optional = ['announcement', 'usage', 'footer', 'apps', 'configs', ...extras] as const;
const color = z.string().regex(/^#[0-9a-f]{6}$/i);
const unique = (values: string[]) => new Set(values).size === values.length;
const style = z
  .strictObject({
    background: color,
    text: color,
    button: color,
    buttonText: color,
    border: color,
    radius: z.int().min(0).max(36),
    padding: z.int().min(0).max(32),
    size: z.int().min(12).max(24),
    weight: z.enum(['400', '500', '600', '700']),
    align: z.enum(['start', 'center', 'end']),
    font: z.enum(['inherit', 'system-ui', 'serif', 'monospace']),
  })
  .partial();
export type BlockStyle = z.infer<typeof style>;
export const scopes = ['page', ...all, 'used', 'left'] as const;
export type Scope = (typeof scopes)[number];
export const fields = [
  'title',
  'mark',
  'badge',
  'announcement',
  'used',
  'left',
  'links',
  'apps',
  'configs',
  'support',
  'footer',
  'note',
  'guide',
] as const;
export type Field = (typeof fields)[number];
export const designSchema = z.strictObject({
  version: z.literal(1),
  order: z.array(z.enum(all)).refine((v) => unique(v) && blocks.every((b) => v.includes(b))),
  hidden: z.array(z.enum(optional)).refine(unique),
  primary: color,
  secondary: color,
  layout: z.enum(['standard', 'compact', 'wide']),
  display: z.enum(['tabs', 'stack']),
  styles: z.partialRecord(z.enum(scopes), style).optional(),
  labels: z
    .partialRecord(
      z.enum(fields),
      z
        .string()
        .max(320)
        .regex(/^(?:[^\p{Cc}<>]|\n)*$/u),
    )
    .optional(),
  meter: z.enum(['classic', 'numbers', 'bars', 'rings', 'cards']).optional(),
  metrics: z.enum(['used-first', 'left-first', 'used', 'left']).optional(),
  phone: z.enum(['auto', 'single', 'double']).optional(),
  columns: z.enum(['auto', 'single', 'double']).optional(),
  canvas: color.optional(),
  gap: z.int().min(0).max(36).optional(),
  hideId: z.boolean().optional(),
  hideBadge: z.boolean().optional(),
  hideStats: z.boolean().optional(),
});
export type Design = z.infer<typeof designSchema>;
export const initial: Design = {
  version: 1,
  order: [...blocks],
  hidden: [],
  primary: '#2563ff',
  secondary: '#7140ff',
  layout: 'standard',
  display: 'tabs',
};
