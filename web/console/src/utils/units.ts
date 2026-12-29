export type PhysicalDimension =
  | "length"
  | "mass"
  | "temperature"
  | "pressure"
  | "speed"
  | "volume"
  | "duration";

interface UnitDef {
  symbol: string;
  dimension: PhysicalDimension;
  /** Factor to canonical SI unit (unused for temperature). */
  toBase: number;
  aliases?: string[];
}

const UNITS: UnitDef[] = [
  // length (canonical: m)
  { symbol: "mm", dimension: "length", toBase: 0.001 },
  { symbol: "cm", dimension: "length", toBase: 0.01 },
  { symbol: "m", dimension: "length", toBase: 1 },
  { symbol: "km", dimension: "length", toBase: 1000 },
  { symbol: "in", dimension: "length", toBase: 0.0254 },
  { symbol: "ft", dimension: "length", toBase: 0.3048 },
  { symbol: "yd", dimension: "length", toBase: 0.9144 },
  { symbol: "mi", dimension: "length", toBase: 1609.344 },
  { symbol: "nm", dimension: "length", toBase: 1852, aliases: ["nmi"] },
  // mass (canonical: kg)
  { symbol: "mg", dimension: "mass", toBase: 1e-6 },
  { symbol: "g", dimension: "mass", toBase: 0.001 },
  { symbol: "kg", dimension: "mass", toBase: 1 },
  { symbol: "t", dimension: "mass", toBase: 1000 },
  { symbol: "oz", dimension: "mass", toBase: 0.028349523125 },
  { symbol: "lb", dimension: "mass", toBase: 0.45359237 },
  // temperature (canonical: K, affine exact C<->F)
  { symbol: "C", dimension: "temperature", toBase: 1, aliases: ["°C", "degC"] },
  { symbol: "F", dimension: "temperature", toBase: 1, aliases: ["°F", "degF"] },
  { symbol: "K", dimension: "temperature", toBase: 1 },
  // pressure (canonical: Pa)
  { symbol: "Pa", dimension: "pressure", toBase: 1 },
  { symbol: "kPa", dimension: "pressure", toBase: 1000 },
  { symbol: "MPa", dimension: "pressure", toBase: 1e6 },
  { symbol: "bar", dimension: "pressure", toBase: 1e5 },
  { symbol: "psi", dimension: "pressure", toBase: 6894.757293168 },
  { symbol: "atm", dimension: "pressure", toBase: 101325 },
  // speed (canonical: m/s)
  { symbol: "m/s", dimension: "speed", toBase: 1, aliases: ["m_s"] },
  { symbol: "km/h", dimension: "speed", toBase: 1000 / 3600, aliases: ["km_h", "kph"] },
  { symbol: "mph", dimension: "speed", toBase: 1609.344 / 3600 },
  { symbol: "kt", dimension: "speed", toBase: 1852 / 3600, aliases: ["kn", "knot"] },
  // volume (canonical: m3)
  { symbol: "mL", dimension: "volume", toBase: 1e-6, aliases: ["ml"] },
  { symbol: "L", dimension: "volume", toBase: 0.001, aliases: ["l"] },
  { symbol: "m3", dimension: "volume", toBase: 1, aliases: ["m³"] },
  { symbol: "gal", dimension: "volume", toBase: 0.003785411784 },
  // duration (canonical: s)
  { symbol: "ms", dimension: "duration", toBase: 0.001 },
  { symbol: "s", dimension: "duration", toBase: 1 },
  { symbol: "min", dimension: "duration", toBase: 60 },
  { symbol: "h", dimension: "duration", toBase: 3600, aliases: ["hr"] },
  { symbol: "d", dimension: "duration", toBase: 86400, aliases: ["day"] },
];

const BY_UNIT = new Map<string, UnitDef>();
for (const u of UNITS) {
  BY_UNIT.set(u.symbol, u);
  for (const a of u.aliases ?? []) {
    BY_UNIT.set(a, u);
  }
}

export function normalizeUnit(unit: string): UnitDef | undefined {
  return BY_UNIT.get(unit.trim());
}

export function dimensionOfUnit(unit: string): PhysicalDimension | undefined {
  return normalizeUnit(unit)?.dimension;
}

export function unitsForDimension(dimension: string): string[] {
  return UNITS.filter((u) => u.dimension === dimension).map((u) => u.symbol);
}

export function allPhysicalUnits(): string[] {
  return UNITS.map((u) => u.symbol);
}

export function convertUnit(value: number, fromUnit: string, toUnit: string): number {
  const from = normalizeUnit(fromUnit);
  const to = normalizeUnit(toUnit);
  if (!from) throw new Error(`Unknown source unit: ${fromUnit}`);
  if (!to) throw new Error(`Unknown target unit: ${toUnit}`);
  if (from.dimension !== to.dimension) {
    throw new Error(`Incompatible physical dimensions: ${from.dimension} vs ${to.dimension}`);
  }
  if (from.symbol === to.symbol) return value;

  if (from.dimension === "temperature") {
    if (from.symbol === "C" && to.symbol === "F") return (value * 9) / 5 + 32;
    if (from.symbol === "F" && to.symbol === "C") return ((value - 32) * 5) / 9;
    let kelvin = value;
    if (from.symbol === "C") kelvin = value + 273.15;
    else if (from.symbol === "F") kelvin = ((value - 32) * 5) / 9 + 273.15;
    if (to.symbol === "K") return kelvin;
    if (to.symbol === "C") return kelvin - 273.15;
    return ((kelvin - 273.15) * 9) / 5 + 32;
  }

  return (value * from.toBase) / to.toBase;
}

export function formatConvertedNumber(value: number): string {
  if (!Number.isFinite(value)) return String(value);
  const abs = Math.abs(value);
  if (abs === 0) return "0";
  if (abs >= 1000 || abs < 0.01) {
    return Number(value.toPrecision(6)).toString();
  }
  return Number(value.toFixed(4)).toString();
}
