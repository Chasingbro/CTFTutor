/**
 * CTFTutor 品牌标记：终端提示符（>_）落在圆角徽章里，矢量内联，
 * 侧栏/登录页/图标共用同一套几何。tone="mono" 用于深色或主色底，
 * 只保留白色笔画，不绘制徽章填充。
 */
export function BrandMark({
  size = 40,
  tone = "color",
  className,
}: {
  size?: number;
  tone?: "color" | "mono";
  className?: string;
}) {
  const gid = `brand-${tone}`;
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 64 64"
      role="img"
      aria-label="CTFTutor"
      className={className}
    >
      <defs>
        <linearGradient id={gid} x1="0" y1="0" x2="64" y2="64" gradientUnits="userSpaceOnUse">
          <stop offset="0" stopColor="#6b34db" />
          <stop offset="1" stopColor="#9b4dff" />
        </linearGradient>
      </defs>
      {tone === "color" ? (
        <rect x="2" y="2" width="60" height="60" rx="14" fill={`url(#${gid})`} />
      ) : null}
      <path
        d="M21 23.5 32 32l-11 8.5"
        fill="none"
        stroke="#fff"
        strokeWidth="5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path d="M36 43h10" fill="none" stroke="#fff" strokeWidth="5" strokeLinecap="round" />
    </svg>
  );
}
