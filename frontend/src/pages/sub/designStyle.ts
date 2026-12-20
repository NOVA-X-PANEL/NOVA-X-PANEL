import type { CSSProperties } from 'react';
import type { BlockStyle } from './design';
export function designStyle(s?: BlockStyle): CSSProperties | undefined {
  if (!s) return;
  return {
    background: s.background,
    color: s.text,
    border: s.border ? '1px solid ' + s.border : undefined,
    borderRadius: s.radius,
    padding: s.padding,
    textAlign: s.align,
    fontSize: s.size,
    fontWeight: s.weight,
    fontFamily: s.font,
    '--sd-fg': s.text,
    '--sd-action': s.button,
    '--sd-ink': s.buttonText,
    '--sd-radius': s.radius !== undefined ? s.radius + 'px' : undefined,
    '--sd-size': s.size ? s.size + 'px' : undefined,
    '--sd-weight': s.weight,
    '--sd-font': s.font,
  } as CSSProperties;
}
