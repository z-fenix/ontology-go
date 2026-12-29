package spec

import (
	"fmt"
	"math"
	"strings"
)

// PhysicalDimension identifies a supported physical measurement dimension on ValueType (VT004).
type PhysicalDimension string

const (
	DimLength      PhysicalDimension = "length"
	DimMass        PhysicalDimension = "mass"
	DimTemperature PhysicalDimension = "temperature"
	DimPressure    PhysicalDimension = "pressure"
	DimSpeed       PhysicalDimension = "speed"
	DimVolume      PhysicalDimension = "volume"
	DimDuration    PhysicalDimension = "duration"
)

type unitDef struct {
	dimension PhysicalDimension
	canonical string
	toSI      func(float64) float64
	fromSI    func(float64) float64
}

func linearUnit(dim PhysicalDimension, code string, factor float64) unitDef {
	return unitDef{
		dimension: dim,
		canonical: code,
		toSI:      func(v float64) float64 { return v * factor },
		fromSI:    func(v float64) float64 { return v / factor },
	}
}

var (
	dimensionUnits = map[PhysicalDimension][]string{
		DimLength:      {"mm", "cm", "m", "km", "in", "ft", "yd", "mi", "nm"},
		DimMass:        {"mg", "g", "kg", "t", "oz", "lb"},
		DimTemperature: {"C", "F", "K"},
		DimPressure:    {"Pa", "kPa", "MPa", "bar", "mbar", "atm", "psi"},
		DimSpeed:       {"m_s", "km_h", "mph", "kt", "ft_s"},
		DimVolume:      {"mL", "L", "m3", "gal", "bbl"},
		DimDuration:    {"ms", "s", "min", "h", "d"},
	}

	unitAliases = map[string]string{
		"°C":   "C",
		"degC": "C",
		"°F":   "F",
		"degF": "F",
		"m/s":  "m_s",
		"km/h": "km_h",
		"ft/s": "ft_s",
		"m³":   "m3",
		"ml":   "mL",
		"l":    "L",
	}

	unitRegistry = map[string]unitDef{
		// length (SI base: m)
		"mm": linearUnit(DimLength, "mm", 0.001),
		"cm": linearUnit(DimLength, "cm", 0.01),
		"m":  linearUnit(DimLength, "m", 1.0),
		"km": linearUnit(DimLength, "km", 1000.0),
		"in": linearUnit(DimLength, "in", 0.0254),
		"ft": linearUnit(DimLength, "ft", 0.3048),
		"yd": linearUnit(DimLength, "yd", 0.9144),
		"mi": linearUnit(DimLength, "mi", 1609.344),
		"nm": linearUnit(DimLength, "nm", 1852.0),

		// mass (SI base: kg)
		"mg": linearUnit(DimMass, "mg", 1e-6),
		"g":  linearUnit(DimMass, "g", 0.001),
		"kg": linearUnit(DimMass, "kg", 1.0),
		"t":  linearUnit(DimMass, "t", 1000.0),
		"oz": linearUnit(DimMass, "oz", 0.028349523125),
		"lb": linearUnit(DimMass, "lb", 0.45359237),

		// temperature (SI base: K; direct C<->F paths handled in ConvertUnit for exactness)
		"K": {
			dimension: DimTemperature,
			canonical: "K",
			toSI:      func(v float64) float64 { return v },
			fromSI:    func(v float64) float64 { return v },
		},
		"C": {
			dimension: DimTemperature,
			canonical: "C",
			toSI:      func(v float64) float64 { return v + 273.15 },
			fromSI:    func(v float64) float64 { return v - 273.15 },
		},
		"F": {
			dimension: DimTemperature,
			canonical: "F",
			toSI:      func(v float64) float64 { return (v-32.0)*5.0/9.0 + 273.15 },
			fromSI:    func(v float64) float64 { return (v-273.15)*9.0/5.0 + 32.0 },
		},

		// pressure (SI base: Pa)
		"Pa":   linearUnit(DimPressure, "Pa", 1.0),
		"kPa":  linearUnit(DimPressure, "kPa", 1000.0),
		"MPa":  linearUnit(DimPressure, "MPa", 1e6),
		"bar":  linearUnit(DimPressure, "bar", 1e5),
		"mbar": linearUnit(DimPressure, "mbar", 100.0),
		"atm":  linearUnit(DimPressure, "atm", 101325.0),
		"psi":  linearUnit(DimPressure, "psi", 6894.757293168361),

		// speed (SI base: m_s)
		"m_s":  linearUnit(DimSpeed, "m_s", 1.0),
		"km_h": linearUnit(DimSpeed, "km_h", 1.0/3.6),
		"mph":  linearUnit(DimSpeed, "mph", 0.44704),
		"kt":   linearUnit(DimSpeed, "kt", 1852.0/3600.0),
		"ft_s": linearUnit(DimSpeed, "ft_s", 0.3048),

		// volume (SI base: L)
		"mL":  linearUnit(DimVolume, "mL", 0.001),
		"L":   linearUnit(DimVolume, "L", 1.0),
		"m3":  linearUnit(DimVolume, "m3", 1000.0),
		"gal": linearUnit(DimVolume, "gal", 3.785411784),
		"bbl": linearUnit(DimVolume, "bbl", 158.987294928),

		// duration (SI base: s)
		"ms":  linearUnit(DimDuration, "ms", 0.001),
		"s":   linearUnit(DimDuration, "s", 1.0),
		"min": linearUnit(DimDuration, "min", 60.0),
		"h":   linearUnit(DimDuration, "h", 3600.0),
		"d":   linearUnit(DimDuration, "d", 86400.0),
	}
)

// ValidDimension reports whether dim is a supported ValueType physical dimension.
func ValidDimension(dim string) bool {
	_, ok := dimensionUnits[PhysicalDimension(strings.TrimSpace(dim))]
	return ok
}

// CanonicalUnit resolves common display aliases (such as "°C" or "km/h") to canonical unit codes.
func CanonicalUnit(unit string) string {
	u := strings.TrimSpace(unit)
	if mapped, ok := unitAliases[u]; ok {
		return mapped
	}
	return u
}

// ValidUnitForDimension reports whether unit is a canonical unit belonging to dim.
func ValidUnitForDimension(dim, unit string) bool {
	u := strings.TrimSpace(unit)
	def, ok := unitRegistry[u]
	if !ok {
		return false
	}
	return string(def.dimension) == strings.TrimSpace(dim)
}

// DimensionOfUnit returns the physical dimension for a canonical or aliased unit code.
func DimensionOfUnit(unit string) (string, bool) {
	def, ok := unitRegistry[CanonicalUnit(unit)]
	if !ok {
		return "", false
	}
	return string(def.dimension), true
}

// UnitsForDimension returns a copy of all canonical unit codes supported for dim.
func UnitsForDimension(dim string) []string {
	list, ok := dimensionUnits[PhysicalDimension(strings.TrimSpace(dim))]
	if !ok {
		return nil
	}
	out := make([]string, len(list))
	copy(out, list)
	return out
}

// ConvertUnit performs a deterministic conversion between two units of the same physical dimension.
func ConvertUnit(value float64, fromUnit, toUnit string) (float64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("convertUnit requires a finite numeric value")
	}
	fromCode := CanonicalUnit(fromUnit)
	toCode := CanonicalUnit(toUnit)
	fromDef, ok := unitRegistry[fromCode]
	if !ok {
		return 0, fmt.Errorf("unknown source unit %q", fromUnit)
	}
	toDef, ok := unitRegistry[toCode]
	if !ok {
		return 0, fmt.Errorf("unknown target unit %q", toUnit)
	}
	if fromDef.dimension != toDef.dimension {
		return 0, fmt.Errorf("incompatible unit dimensions: %q (%s) cannot convert to %q (%s)",
			fromUnit, fromDef.dimension, toUnit, toDef.dimension)
	}
	if fromCode == toCode {
		return value, nil
	}
	// Exact direct temperature conversions avoid intermediate Kelvin rounding noise.
	if fromCode == "C" && toCode == "F" {
		return value*9.0/5.0 + 32.0, nil
	}
	if fromCode == "F" && toCode == "C" {
		return (value - 32.0) * 5.0 / 9.0, nil
	}
	return toDef.fromSI(fromDef.toSI(value)), nil
}
