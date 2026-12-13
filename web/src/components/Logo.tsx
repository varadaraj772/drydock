interface LogoProps {
  className?: string;
  size?: number;
}

export function Logo({ className = "", size = 24 }: LogoProps) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 120 120"
      fill="none"
      xmlns="http://www.w3.org/2000/svg"
      className={`shrink-0 ${className}`}
      aria-hidden="true"
    >
      <polygon points="75,14 96,26.1 54,50.4 33,38.3" fill="currentColor" />
      <polygon points="31.5,40.9 52.5,53 52.5,79.6 31.5,67.5" fill="currentColor" />
      <polygon points="55.5,53 97.5,28.7 97.5,41.3 55.5,65.6" fill="currentColor" />
      <polygon points="28.5,43.5 28.5,50.4 19,44.9 28.5,39.4" fill="currentColor" />
      <polygon points="17.5,47.5 28.5,53.9 28.5,71 55.5,86.6 55.5,69 65.5,74.8 65.5,105.5 17.5,77.8" fill="currentColor" />
      <polygon points="99,44.4 109.5,50.5 68.5,74.2 58,68.1" fill="currentColor" />
      <polygon points="68.5,77.6 111,53.1 111,79.2 68.5,103.8" fill="currentColor" />
    </svg>
  );
}

export function LogoWithText({ className = "" }: { className?: string }) {
  return (
    <div className={`flex items-center gap-2.5 ${className}`}>
      <Logo size={24} className="text-zinc-50" />
      <span className="text-[15px] font-semibold tracking-tight text-zinc-50">
        Drydock
      </span>
    </div>
  );
}
