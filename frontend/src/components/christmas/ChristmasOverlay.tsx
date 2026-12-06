import { useEffect, useRef } from 'react';

// Christmas edition overlay: a lightweight canvas snowfall plus a string of
// decorative lights along the top of the viewport. Purely visual — the root
// element is pointer-events:none and aria-hidden, so it can never intercept
// input or be read as content. Snow pauses while the tab is hidden and is
// skipped entirely for prefers-reduced-motion users.

const BULB_COLORS = ['#e0342f', '#f2c14e', '#35c26e', '#ff8a5c', '#f5f1e6'];
const BULB_COUNT = 36;

interface Flake {
  x: number;
  y: number;
  r: number;
  speed: number;
  drift: number;
  phase: number;
  alpha: number;
}

export default function ChristmasOverlay() {
  const canvasRef = useRef<HTMLCanvasElement>(null);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;

    let width = 0;
    let height = 0;
    let raf = 0;
    let running = true;
    const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
    let flakes: Flake[] = [];

    const seed = () => {
      const count = Math.min(110, Math.max(40, Math.round((width * height) / 16000)));
      flakes = Array.from({ length: count }, () => ({
        x: Math.random() * width,
        y: Math.random() * height,
        r: 0.8 + Math.random() * 1.9,
        speed: 0.35 + Math.random() * 0.85,
        drift: 0.4 + Math.random() * 0.9,
        phase: Math.random() * Math.PI * 2,
        alpha: 0.45 + Math.random() * 0.5,
      }));
    };

    const resize = () => {
      width = window.innerWidth;
      height = window.innerHeight;
      canvas.width = Math.round(width * dpr);
      canvas.height = Math.round(height * dpr);
      canvas.style.width = `${width}px`;
      canvas.style.height = `${height}px`;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      seed();
    };

    const tick = (now: number) => {
      if (!running) return;
      ctx.clearRect(0, 0, width, height);
      const t = now / 1000;
      for (const f of flakes) {
        f.y += f.speed;
        f.x += Math.sin(t * f.drift + f.phase) * 0.35;
        if (f.y - f.r > height) {
          f.y = -f.r;
          f.x = Math.random() * width;
        }
        if (f.x < -4) f.x = width + 4;
        if (f.x > width + 4) f.x = -4;
        ctx.beginPath();
        ctx.arc(f.x, f.y, f.r, 0, Math.PI * 2);
        ctx.fillStyle = `rgba(255, 255, 255, ${f.alpha})`;
        ctx.fill();
      }
      raf = requestAnimationFrame(tick);
    };

    const onVisibility = () => {
      if (document.hidden) {
        running = false;
        cancelAnimationFrame(raf);
      } else if (!running) {
        running = true;
        raf = requestAnimationFrame(tick);
      }
    };

    resize();
    raf = requestAnimationFrame(tick);
    window.addEventListener('resize', resize);
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      running = false;
      cancelAnimationFrame(raf);
      window.removeEventListener('resize', resize);
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, []);

  return (
    <div className="xmas-overlay" aria-hidden="true">
      <div className="xmas-lights">
        {Array.from({ length: BULB_COUNT }, (_, i) => (
          <span
            key={i}
            className="xmas-bulb"
            style={
              {
                '--bulb': BULB_COLORS[i % BULB_COLORS.length],
                '--drop': `${6 + ((i * 7) % 3) * 5}px`,
                '--delay': `${(i % 9) * 0.35}s`,
              } as React.CSSProperties
            }
          />
        ))}
      </div>
      <canvas ref={canvasRef} className="xmas-snow" />
    </div>
  );
}
