import { cn } from "@/lib/utils";

// Vault door: the frame follows the text colour, the dial uses the accent.
export function LogoMark({
  size = 26,
  className,
}: {
  size?: number;
  className?: string;
}) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 64 64"
      fill="none"
      aria-hidden="true"
      focusable="false"
      className={cn("shrink-0", className)}
    >
      <rect
        x="11"
        y="11"
        width="42"
        height="42"
        rx="6"
        stroke="currentColor"
        strokeWidth="4"
      />
      <path
        d="M11 22h-4M11 42h-4"
        stroke="currentColor"
        strokeWidth="4"
        strokeLinecap="round"
      />
      <g className="text-primary" stroke="currentColor" strokeWidth="4">
        <circle cx="32" cy="32" r="11" />
        <path d="M32 21v5M32 38v5M21 32h5M38 32h5" strokeLinecap="round" />
      </g>
      <circle cx="32" cy="32" r="3" className="fill-primary" />
    </svg>
  );
}

export default function Wordmark({
  size = 26,
  className,
}: {
  size?: number;
  className?: string;
}) {
  return (
    <span
      className={cn("flex items-center gap-3 text-base-content", className)}
    >
      <LogoMark size={size} />
      <span className="text-[15px] font-bold tracking-[0.2em] whitespace-nowrap">
        LINK<span className="text-primary">/</span>VAULT
      </span>
    </span>
  );
}
