import { splitUsd } from "@/lib/format";

/** Large balance numeral: 54/64 whole part, 38 fraction, tabular figures. Full value always shown. */
export function HeroAmount({ value, label }: { value: number; label: string }) {
  const { whole, fraction } = splitUsd(value);
  return (
    <div className="hero">
      <span className="label">{label}</span>
      <p className="hero-amount" aria-label={`${label}: ${whole}${fraction}`}>
        {whole}
        <span className="fraction">{fraction}</span>
      </p>
    </div>
  );
}
