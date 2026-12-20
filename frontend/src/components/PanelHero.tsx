import { useTranslation } from 'react-i18next';
import scene from '@/assets/orbital-scene.svg';
interface Props {
  section: string;
  metrics?: { label: string; value: number }[];
}
export default function PanelHero({ section, metrics }: Props) {
  const { t } = useTranslation();
  return (
    <header className="nova-header">
      <img src={scene} alt="" />
      <div className="nova-heading">
        <div className="nova-brand-line" dir="ltr">
          NOVA X &nbsp; / &nbsp; PANEL
        </div>
        <h1>{t('menu.' + section)}</h1>
      </div>
      {metrics?.length ? (
        <dl>
          {metrics.map(({ label, value }) => (
            <div key={label}>
              <dt>{label}</dt>
              <dd className="nc-hero-metric-value">{value}</dd>
            </div>
          ))}
        </dl>
      ) : null}
    </header>
  );
}
