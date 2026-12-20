import { useState } from 'react';
import { Button, Input, Switch } from 'antd';
import { useTranslation } from 'react-i18next';
import {
  extras,
  scopes,
  type BlockStyle,
  type Design,
  type Field,
  type Scope,
} from '../sub/design';

type Props = {
  d: Design;
  locked: boolean;
  change: (value: Design) => void;
  names: Record<string, string>;
};
export default function DesignOptions({ d, locked, change, names }: Props) {
  const { i18n } = useTranslation();
  const tr = (en: string, fa: string) => (i18n.language.startsWith('fa') ? fa : en);
  const [scope, setScope] = useState<Scope>('page');
  const custom = d.meter && d.meter !== 'classic';
  const style = d.styles?.[scope] ?? {};
  function patch(next: Partial<Design>) {
    if (!locked) change({ ...d, ...next });
  }
  function update(delta: BlockStyle) {
    const styles = { ...d.styles, [scope]: { ...style, ...delta } };
    if (!Object.values(styles[scope]!).some((v) => v !== undefined)) delete styles[scope];
    patch({ styles: Object.keys(styles).length ? styles : undefined });
  }
  const used = tr('Used', 'مصرف'),
    left = tr('Remaining', 'باقی‌مانده');
  const titles: Record<string, string> = {
    ...names,
    page: tr('Page card', 'کارت اصلی'),
    used,
    left,
    title: tr('Brand name', 'نام برند'),
    mark: tr('Monogram (3 characters)', 'نشان (۳ حرف)'),
    badge: tr('Badge', 'نشان کنار نام'),
    links: tr('Links tab', 'زبانه لینک'),
    support: tr('Support', 'پشتیبانی'),
  };
  function text(key: Field, multiline = false) {
    const props = {
      value: d.labels?.[key] ?? '',
      maxLength: key === 'mark' ? 3 : multiline ? 320 : 48,
      placeholder: tr('Default', 'پیش‌فرض'),
      onChange: (e: { target: { value: string } }) =>
        patch({
          labels: { ...d.labels, [key]: e.target.value.replace(/(?!\n)[\p{Cc}<>]/gu, '') },
        }),
    };
    return (
      <label key={key}>
        {titles[key]}
        {multiline ? <Input.TextArea rows={3} {...props} /> : <Input {...props} />}
      </label>
    );
  }
  function select(
    label: string,
    value: string,
    values: string[],
    labels: string[],
    onSelect: (v: string) => void,
  ) {
    return (
      <label>
        {label}
        <select aria-label={label} value={value} onChange={(e) => onSelect(e.target.value)}>
          {values.map((v, i) => (
            <option key={v} value={v}>
              {labels[i]}
            </option>
          ))}
        </select>
      </label>
    );
  }
  const columnLabels = [
    tr('Auto', 'خودکار'),
    tr('1 column', 'تک ستونه'),
    tr('2 columns', 'دو ستونه'),
  ];
  const defaultLabel = tr('Default', 'پیش‌فرض');
  const color = (
    key: 'background' | 'text' | 'border' | 'button' | 'buttonText' | 'canvas',
    label: string,
  ) => {
    const v = key === 'canvas' ? d.canvas : style[key];
    const set = (val?: string) =>
      key === 'canvas' ? patch({ canvas: val }) : update({ [key]: val });
    return (
      <div key={key}>
        <label>
          {label}
          <input
            type="color"
            value={v ?? (key === 'text' ? '#eeeeee' : d.primary)}
            onChange={(e) => set(e.target.value)}
          />
        </label>
        <button
          type="button"
          aria-label={defaultLabel + ' ' + label}
          disabled={!v || locked}
          onClick={() => set()}
        >
          ↺
        </button>
      </div>
    );
  };
  function range(
    key: 'gap' | 'radius' | 'padding' | 'size',
    label: string,
    min: number,
    max: number,
  ) {
    const value = key === 'gap' ? d.gap : style[key];
    const set = (v?: number) => (key === 'gap' ? patch({ gap: v }) : update({ [key]: v }));
    return (
      <div>
        <label>
          {label}
          <input
            type="range"
            min={min}
            max={max}
            value={value ?? min}
            onChange={(e) => set(Number(e.target.value))}
          />
          {value ?? '–'}
        </label>
        <button
          type="button"
          aria-label={defaultLabel + ' ' + label}
          disabled={value === undefined || locked}
          onClick={() => set()}
        >
          ↺
        </button>
      </div>
    );
  }
  return (
    <fieldset disabled={locked} className="sd-options">
      <details open>
        <summary>{tr('Traffic & quota', 'مصرف و حجم باقی‌مانده')}</summary>
        {select(
          tr('Meter', 'مدل نمایش'),
          d.meter ?? 'classic',
          ['classic', 'numbers', 'bars', 'rings', 'cards'],
          [
            defaultLabel,
            tr('Numbers & %', 'عدد و درصد'),
            tr('Bars', 'نوار'),
            tr('Rings', 'حلقه'),
            tr('Cards', 'کارت‌ها'),
          ],
          (meter) => patch({ meter: meter as Design['meter'] }),
        )}
        {custom &&
          select(
            tr('Show', 'نمایش'),
            d.metrics ?? 'used-first',
            ['used-first', 'left-first', 'used', 'left'],
            [used + ' / ' + left, left + ' / ' + used, used, left],
            (metrics) => patch({ metrics: metrics as Design['metrics'] }),
          )}
        <label>
          {tr('Plan details', 'جزئیات طرح')}
          <Switch
            disabled={locked}
            checked={!d.hideStats}
            onChange={(v) => patch({ hideStats: !v })}
          />
        </label>
      </details>
      <details>
        <summary>{tr('Brand & labels', 'هویت و برچسب‌ها')}</summary>
        {(
          [
            'title',
            'mark',
            'badge',
            'used',
            'left',
            'links',
            'apps',
            'configs',
            'support',
            'footer',
            'announcement',
          ] as const
        ).map((k) => text(k, k === 'announcement'))}
        <label>
          {tr('Show badge', 'نمایش نشان')}
          <Switch
            disabled={locked}
            checked={!d.hideBadge}
            onChange={(v) => patch({ hideBadge: !v })}
          />
        </label>
        <label>
          {tr('Show subscriber ID', 'نمایش شناسه')}
          <Switch disabled={locked} checked={!d.hideId} onChange={(v) => patch({ hideId: !v })} />
        </label>
      </details>
      <details>
        <summary>{tr('Content blocks', 'بلوک‌های محتوا')}</summary>
        {extras.map((key) => (
          <section key={key}>
            {d.order.includes(key) ? (
              <>
                {text(key, true)}
                <Button
                  disabled={locked}
                  size="small"
                  onClick={() =>
                    patch({
                      order: d.order.filter((k) => k !== key),
                      hidden: d.hidden.filter((k) => k !== key),
                    })
                  }
                >
                  {tr('Remove', 'حذف')}
                </Button>
              </>
            ) : (
              <Button
                disabled={locked}
                onClick={() =>
                  patch({
                    order: [...d.order, key],
                    labels: { ...d.labels, [key]: d.labels?.[key] || names[key] },
                  })
                }
              >
                + {names[key]}
              </Button>
            )}
          </section>
        ))}
      </details>
      <details>
        <summary>{tr('Page & responsive layout', 'صفحه و چیدمان واکنش‌گرا')}</summary>
        {color('canvas', tr('Backdrop', 'زمینه صفحه'))}
        {range('gap', tr('Block gap', 'فاصله بلوک‌ها'), 0, 36)}
        <p>{tr('Quota and plan columns', 'ستون‌های حجم و مشخصات طرح')}</p>
        {select(
          tr('Mobile', 'موبایل'),
          d.phone ?? 'auto',
          ['auto', 'single', 'double'],
          columnLabels,
          (phone) => patch({ phone: phone as Design['phone'] }),
        )}
        {select(
          tr('Computer', 'رایانه'),
          d.columns ?? 'auto',
          ['auto', 'single', 'double'],
          columnLabels,
          (columns) => patch({ columns: columns as Design['columns'] }),
        )}
      </details>
      <details>
        <summary>{tr('Block styles', 'استایل هر بلوک')}</summary>
        {select(
          tr('Element', 'جزء'),
          scope,
          [...scopes],
          scopes.map((k) => titles[k]),
          (k) => setScope(k as Scope),
        )}
        {(scope === 'used' || scope === 'left') && !custom && (
          <p>
            {tr(
              'Choose a non-default meter to style this value.',
              'برای استایل مستقل، مدل نمایش حجم را از پیش‌فرض تغییر دهید.',
            )}
          </p>
        )}
        {color('background', tr('Background', 'پس‌زمینه'))}
        {color('text', tr('Text', 'متن'))}
        {color('border', tr('Border', 'حاشیه'))}
        {color(
          'button',
          scope === 'left' || scope === 'used'
            ? tr('Meter color', 'رنگ نمودار')
            : tr('Button', 'دکمه'),
        )}
        {color('buttonText', tr('Button text', 'متن دکمه'))}
        {range('padding', tr('Padding', 'فضای داخلی'), 0, 32)}
        {range('radius', tr('Corners', 'گوشه‌ها'), 0, 36)}
        {range('size', tr('Text size', 'اندازه متن'), 12, 24)}
        {select(
          tr('Font', 'فونت'),
          style.font ?? '',
          ['', 'system-ui', 'serif', 'monospace'],
          [defaultLabel, 'System', 'Serif', 'Mono'],
          (font) => update({ font: (font || undefined) as BlockStyle['font'] }),
        )}
        {select(
          tr('Weight', 'ضخامت'),
          style.weight ?? '',
          ['', '400', '500', '600', '700'],
          [defaultLabel, '400', '500', '600', '700'],
          (weight) => update({ weight: (weight || undefined) as BlockStyle['weight'] }),
        )}
        {select(
          tr('Align', 'تراز'),
          style.align ?? '',
          ['', 'start', 'center', 'end'],
          [defaultLabel, tr('Start', 'ابتدا'), tr('Center', 'وسط'), tr('End', 'انتها')],
          (align) => update({ align: (align || undefined) as BlockStyle['align'] }),
        )}
        <Button
          disabled={locked}
          onClick={() => {
            const styles = { ...d.styles };
            delete styles[scope];
            patch({ styles: Object.keys(styles).length ? styles : undefined });
          }}
        >
          {tr('Reset this style', 'بازنشانی همین استایل')}
        </Button>
      </details>
    </fieldset>
  );
}
