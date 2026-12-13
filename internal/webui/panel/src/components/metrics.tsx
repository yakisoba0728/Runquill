// Meters and number tiles, for the screens that show them. Apart from index.tsx so Stratum's Meter and Stat load with
// those screens, not with the shell.
import { Meter as StratumMeter, Stat } from "@yakihyuk0728/stratum-ui";
import type { ReactNode } from "react";
import { t } from "../i18n";

/**
 * G1: a capacity meter on Stratum's Meter, in the accent colour and the warning colour from warnAt of the range up.
 * The value reads as "3 of 4" unless valueText says otherwise.
 */
export function Meter({ value, max, label, valueText, warnAt = 0.85 }: { value: number; max: number; label: string; valueText?: string; warnAt?: number }) {
  const top = Math.max(1, max);
  return (
    <StratumMeter className="capacity-meter" value={Math.min(top, Math.max(0, value))} max={top} aria-label={label}
      valueText={valueText ?? t("{used} of {limit}", { used: value, limit: max })} data-tone={value / top >= warnAt ? "warning" : undefined} />
  );
}

/** G12: a number tile on Stratum's Stat. */
export function StatTile({ label, value, children }: { label: ReactNode; value: ReactNode; children?: ReactNode }) {
  return (
    <Stat className="stat-tile">
      <Stat.Label>{label}</Stat.Label>
      <Stat.Value>{value}</Stat.Value>
      {children && <Stat.Help>{children}</Stat.Help>}
    </Stat>
  );
}
