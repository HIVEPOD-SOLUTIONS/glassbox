// Functional icons only (design system: no decorative dots or flourishes).
type P = { size?: number; title?: string };

function svgProps(size: number, title?: string) {
  return {
    width: size,
    height: size,
    viewBox: "0 0 24 24",
    fill: "none",
    stroke: "currentColor",
    strokeWidth: 2,
    strokeLinecap: "round" as const,
    strokeLinejoin: "round" as const,
    role: title ? "img" : undefined,
    "aria-hidden": title ? undefined : true,
    "aria-label": title,
  };
}

export function CheckIcon({ size = 16, title }: P) {
  return (
    <svg {...svgProps(size, title)}>
      <path d="M5 12.5l4.5 4.5L19 7.5" />
    </svg>
  );
}

export function BlockIcon({ size = 16, title }: P) {
  return (
    <svg {...svgProps(size, title)}>
      <circle cx="12" cy="12" r="9" />
      <path d="M5.7 5.7l12.6 12.6" />
    </svg>
  );
}

export function ClockIcon({ size = 16, title }: P) {
  return (
    <svg {...svgProps(size, title)}>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 7.5V12l3 2" />
    </svg>
  );
}

export function InfoIcon({ size = 16, title }: P) {
  return (
    <svg {...svgProps(size, title)}>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 11v5.5M12 7.5h.01" />
    </svg>
  );
}

export function ArrowRightIcon({ size = 16, title }: P) {
  return (
    <svg {...svgProps(size, title)}>
      <path d="M5 12h14M13 6l6 6-6 6" />
    </svg>
  );
}

export function ChevronDownIcon({ size = 16, title }: P) {
  return (
    <svg {...svgProps(size, title)}>
      <path d="M6 9l6 6 6-6" />
    </svg>
  );
}

/** Glassbox mark: an open box outline, solid and readable in both themes. */
export function GlassboxMark({ size = 22 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" aria-hidden>
      <rect x="3" y="3" width="18" height="18" rx="5" stroke="currentColor" strokeWidth="2" />
      <rect x="8" y="8" width="8" height="8" rx="2" fill="currentColor" />
    </svg>
  );
}
