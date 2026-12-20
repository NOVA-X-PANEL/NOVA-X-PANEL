import { z } from 'zod';
export const blocks = ['header', 'announcement', 'usage', 'access', 'footer'] as const;
export type Block = (typeof blocks)[number];
export const optional = ['announcement', 'usage', 'footer', 'apps', 'configs'] as const;
const color = z.string().regex(/^#[0-9a-f]{6}$/i);
const unique = (values: string[]) => new Set(values).size === values.length;
export const designSchema = z.strictObject({
  version: z.literal(1),
  order: z.array(z.enum(blocks)).length(blocks.length).refine(unique),
  hidden: z.array(z.enum(optional)).refine(unique),
  primary: color,
  secondary: color,
  layout: z.enum(['standard', 'compact', 'wide']),
  display: z.enum(['tabs', 'stack']),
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
