import DesignOptions from './DesignOptions';
import { useEffect, useState, useRef } from 'react';
import { createPortal } from 'react-dom';
import { useTranslation } from 'react-i18next';
import { Alert, Button, Popconfirm, Segmented, Spin, Switch, message } from 'antd';
import {
  ArrowUpOutlined,
  ArrowDownOutlined,
  HolderOutlined,
  MobileOutlined,
  DesktopOutlined,
  UndoOutlined,
  SaveOutlined,
} from '@ant-design/icons';
import { HttpUtil } from '@/utils';
import { useAdmin } from '@/pg-ui/hooks/use-admin';
import { hasPermission } from '@/pg-ui/utils/rbac';
import { initial, designSchema, type Design, type Block } from '../sub/design';
import SubPage from '../sub/SubPage';
import './SubscriptionDesigner.css';

const endpoint = '/panel/api/setting/subscriptionDesign';
const sample: SubPageData = {
  sId: 'demo',
  subUrl: 'https://example.invalid/sub/demo',
  subTitle: 'Nova Plus',
  emails: ['demo@example.invalid'],
  links: ['vless://demo@example.invalid:443#Nova'],
  enabled: true,
  subUpdates: 12,
  used: '12 GB',
  total: '40 GB',
  download: '10 GB',
  upload: '2 GB',
  remained: '28 GB',
  totalByte: 40 * 2 ** 30,
  usedByte: 12 * 2 ** 30,
};

// A separate viewport makes the public page's media queries work at either size.
// Only styles are copied. The preview has no scripts, user links or live account data.
function Preview({
  design,
  phone,
  title,
  notice,
  unlimited,
}: {
  design: Design | null;
  phone: boolean;
  title: string;
  notice: string;
  unlimited: boolean;
}) {
  const frame = useRef<HTMLIFrameElement>(null);
  const [body, setBody] = useState<HTMLElement>();
  const [available, setAvailable] = useState(390);
  const width = phone ? 390 : 1100;
  const zoom = Math.min(1, available / width);
  useEffect(() => {
    const doc = frame.current!.contentDocument!;
    const container = frame.current!.parentElement!;
    const observer = new ResizeObserver(([entry]) => setAvailable(entry.contentRect.width));
    observer.observe(container);
    doc.body.inert = true;
    doc.body.style.margin = '0';
    doc.documentElement.className = document.documentElement.className;
    const styles = new Set<Element>();
    function sync() {
      document.head.querySelectorAll('style,link[rel="stylesheet"]').forEach((node) => {
        if (!styles.has(node)) {
          styles.add(node);
          doc.head.append(node.cloneNode(true));
        }
      });
    }
    sync();
    const changes = new MutationObserver(sync);
    changes.observe(document.head, { childList: true });
    setBody(doc.body);
    return () => {
      changes.disconnect();
      observer.disconnect();
      doc.head.replaceChildren();
    };
  }, []);
  return (
    <div className="sd-stage">
      <iframe
        ref={frame}
        sandbox="allow-same-origin"
        title={title}
        style={{ width, height: 720 / zoom, transform: 'scale(' + zoom + ')' }}
      />
      {body &&
        createPortal(
          <SubPage
            preview
            subData={{
              ...sample,
              ...(unlimited ? { totalByte: 0, total: '∞', remained: '' } : {}),
              announce: notice,
              design: design ?? undefined,
            }}
          />,
          body,
        )}
    </div>
  );
}

export default function SubscriptionDesigner() {
  const { i18n } = useTranslation();
  const tr = (en: string, fa: string) => (i18n.language.startsWith('fa') ? fa : en);
  const { admin } = useAdmin();
  const allowed = hasPermission(admin, 'settings', 'update');
  const [toast, holder] = message.useMessage();
  const [saved, setSaved] = useState<Design | null>(null);
  const [draft, setDraft] = useState<Design | null>(null);
  const [custom, setCustom] = useState(false);
  const [status, setStatus] = useState<'load' | 'ready' | 'busy' | 'error'>('load');
  const [device, setDevice] = useState('phone');
  const [drag, setDrag] = useState<Block>();
  const [unlimited, setUnlimited] = useState(false);
  const d = draft ?? initial;
  const labels = {
    note: tr('Text note', 'یادداشت'),
    guide: tr('Steps (one per line)', 'راهنما (هر خط یک مرحله)'),
    header: tr('Header', 'سربرگ'),
    announcement: tr('Announcement', 'اطلاعیه'),
    usage: tr('Usage & plan', 'مصرف و طرح'),
    access: tr('Subscription links', 'لینک‌های اشتراک'),
    footer: tr('Footer', 'پاورقی'),
    apps: tr('Apps', 'برنامه‌ها'),
    configs: tr('Configs', 'کانفیگ‌ها'),
  };
  const failure = tr('Could not update subscription design', 'به‌روزرسانی ظاهر اشتراک انجام نشد');
  useEffect(() => {
    let live = true;
    async function load() {
      const res = (await HttpUtil.post(endpoint)) as {
        success: boolean;
        obj: { design: unknown; custom: boolean };
      };
      if (!live) return;
      if (!res.success) throw Error();
      const value = designSchema.nullable().parse(res.obj.design);
      setDraft(value);
      setSaved(value);
      setCustom(res.obj.custom);
      setStatus('ready');
    }
    load().catch(() => {
      if (live) setStatus('error');
    });
    return () => {
      live = false;
    };
  }, []);
  if (status === 'load') return <Spin />;
  if (status === 'error')
    return (
      <Alert
        type="error"
        title={tr('Could not load subscription design', 'بارگذاری ظاهر اشتراک انجام نشد')}
      />
    );
  const locked = !allowed || status === 'busy';
  const dirty = JSON.stringify(saved) !== JSON.stringify(draft);
  async function save(value: Design | null) {
    if (locked) return;
    setStatus('busy');
    try {
      const res = (await HttpUtil.post(endpoint + (value ? '/save' : '/reset'), value ?? {}, {
        headers: { 'Content-Type': 'application/json' },
      })) as { success: boolean };
      if (!res.success) throw Error();
      setSaved(value);
      setDraft(value);
      toast.success(
        value ? tr('Design saved', 'ظاهر ذخیره شد') : tr('Defaults restored', 'ظاهر پیش‌فرض برگشت'),
      );
    } catch {
      toast.error(failure);
    } finally {
      setStatus('ready');
    }
  }
  function move(key: Block, index: number) {
    if (locked || index < 0 || index >= d.order.length || key === d.order[index]) return;
    const order = d.order.filter((k) => k !== key);
    order.splice(index, 0, key);
    setDraft({ ...d, order });
  }
  function visibility(key: Design['hidden'][number]) {
    const visible = !d.hidden.includes(key);
    return (
      <Switch
        size="small"
        aria-label={labels[key]}
        checked={visible}
        disabled={locked}
        onChange={() =>
          setDraft({
            ...d,
            hidden: visible ? [...d.hidden, key] : d.hidden.filter((k) => k !== key),
          })
        }
      />
    );
  }
  return (
    <div className="sd-editor">
      {holder}
      <div className="sd-toolbar">
        <h2>{tr('Subscription Designer', 'طراحی سابسکریپشن')}</h2>
        <Popconfirm
          title={tr('Restore and save the original appearance?', 'ظاهر پیش‌فرض برگردد و ذخیره شود؟')}
          onConfirm={() => save(null)}
        >
          <Button icon={<UndoOutlined />} disabled={locked || (!saved && !draft)}>
            {tr('Reset', 'بازگشت به پیش‌فرض')}
          </Button>
        </Popconfirm>
        <Button
          type="primary"
          icon={<SaveOutlined />}
          disabled={locked || !dirty}
          onClick={() => save(draft)}
        >
          {tr('Save design', 'ذخیره ظاهر')}
        </Button>
      </div>
      {custom && (
        <Alert
          type="warning"
          title={tr(
            'A custom server template takes priority over this design.',
            'قالب سفارشی سرور بر این طرح اولویت دارد.',
          )}
        />
      )}
      <div className="sd-grid">
        <div className="sd-controls">
          <h3>{tr('Color palette', 'ترکیب رنگ')}</h3>
          <div className="sd-row">
            {[
              ['#2563ff', '#7140ff'],
              ['#00897b', '#06b6d4'],
              ['#9333ea', '#ec4899'],
              ['#dc2626', '#f59e0b'],
            ].map(([primary, secondary]) => (
              <button
                type="button"
                className="sd-swatch"
                aria-label={primary + ' / ' + secondary}
                disabled={locked}
                key={primary}
                style={{ background: 'linear-gradient(115deg,' + primary + ',' + secondary + ')' }}
                onClick={() => setDraft({ ...d, primary, secondary })}
              />
            ))}
          </div>
          <div className="sd-row">
            {(['primary', 'secondary'] as const).map((key) => (
              <label key={key}>
                <input
                  disabled={locked}
                  type="color"
                  value={d[key]}
                  onChange={(e) => setDraft({ ...d, [key]: e.target.value })}
                />
                {key === 'primary' ? tr('Primary', 'اصلی') : tr('Secondary', 'مکمل')}
              </label>
            ))}
          </div>
          <h3>{tr('Page width', 'عرض صفحه')}</h3>
          <Segmented
            block
            disabled={locked}
            value={d.layout}
            options={[
              { value: 'compact', label: tr('Compact', 'فشرده') },
              { value: 'standard', label: tr('Standard', 'معمولی') },
              { value: 'wide', label: tr('Wide', 'عریض') },
            ]}
            onChange={(layout) => setDraft({ ...d, layout: layout as Design['layout'] })}
          />
          <h3>{tr('Link display', 'نمایش لینک‌ها')}</h3>
          <Segmented
            block
            disabled={locked}
            value={d.display}
            options={[
              { value: 'tabs', label: tr('Tabs', 'زبانه‌ای') },
              { value: 'stack', label: tr('Stacked', 'زیر هم') },
            ]}
            onChange={(display) => setDraft({ ...d, display: display as Design['display'] })}
          />
          <div className="sd-row">
            {(['apps', 'configs'] as const).map((k) => (
              <label key={k}>
                {visibility(k)}
                {labels[k]}
              </label>
            ))}
          </div>
          <DesignOptions d={d} locked={locked} names={labels} change={setDraft} />
          <h3>{tr('Drag to arrange', 'برای جابه‌جایی بکشید')}</h3>
          {d.order.map((key, i) => (
            <div
              className="sd-block"
              data-block={key}
              key={key}
              draggable={!locked}
              onDragStart={(e) => {
                e.dataTransfer.setData('text/plain', key);
                setDrag(key);
              }}
              onDragOver={(e) => e.preventDefault()}
              onDragEnd={() => setDrag(undefined)}
              onDrop={(e) => {
                e.preventDefault();
                if (drag) move(drag, i);
                setDrag(undefined);
              }}
            >
              <HolderOutlined />
              <span className="sd-name">{labels[key]}</span>
              {key !== 'access' && key !== 'header' && visibility(key)}
              <Button
                type="text"
                size="small"
                disabled={locked || !i}
                aria-label={labels[key] + tr(' up', ' بالا')}
                icon={<ArrowUpOutlined />}
                onClick={() => move(key, i - 1)}
              />
              <Button
                type="text"
                size="small"
                disabled={locked || i === d.order.length - 1}
                aria-label={labels[key] + tr(' down', ' پایین')}
                icon={<ArrowDownOutlined />}
                onClick={() => move(key, i + 1)}
              />
            </div>
          ))}
        </div>
        <div className="sd-preview">
          <div className="sd-toolbar">
            <strong>{tr('Live preview · sample data', 'پیش‌نمایش با داده نمونه')}</strong>
            <label>
              <Switch size="small" checked={unlimited} onChange={setUnlimited} />{' '}
              {tr('Unlimited', 'نامحدود')}
            </label>
            <Segmented
              value={device}
              onChange={setDevice}
              options={[
                { icon: <MobileOutlined />, value: 'phone', label: tr('Phone', 'گوشی') },
                { icon: <DesktopOutlined />, value: 'desktop', label: tr('Desktop', 'دسکتاپ') },
              ]}
            />
          </div>
          <Preview
            design={draft}
            unlimited={unlimited}
            phone={device === 'phone'}
            title={tr('Preview', 'پیش‌نمایش')}
            notice={tr('Welcome to Nova Plus', 'به نوا پلاس خوش آمدید')}
          />
        </div>
      </div>
    </div>
  );
}
