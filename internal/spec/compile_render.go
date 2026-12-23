package spec

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

var validRenderFormats = map[string]bool{
	"":         true,
	"text":     true,
	"number":   true,
	"percent":  true,
	"currency": true,
	"badge":    true,
	"datetime": true,
	"duration": true,
}

var validConditionalFormatOps = map[string]bool{
	"eq":         true,
	"ne":         true,
	"gt":         true,
	"gte":        true,
	"lt":         true,
	"lte":        true,
	"in":         true,
	"contains":   true,
	"isEmpty":    true,
	"isNotEmpty": true,
}

var validConditionalFormatTones = map[string]bool{
	"neutral": true,
	"info":    true,
	"success": true,
	"warning": true,
	"danger":  true,
}

func isNumericBaseType(b BaseType) bool {
	switch b {
	case TInteger, TLong, TDouble, TDecimal:
		return true
	}
	return false
}

// validateRenderHints checks OT037 on PropertyRenderHints attached to an ObjectType,
// SharedProperty, or InterfaceType property.
func (c *compiler) validateRenderHints(f string, valNode *yaml.Node, p string, tr TypeRef, rh *PropertyRenderHints) {
	if rh == nil {
		return
	}
	pos := fieldPos(f, valNode, "renderHints")
	fmtKind := strings.TrimSpace(rh.Format)
	if !validRenderFormats[fmtKind] {
		c.errf("OT037", pos, p+".format",
			"renderHints.format %q is invalid (must be text, number, percent, currency, badge, datetime, or duration)", rh.Format)
	}
	if rh.Precision != nil && (*rh.Precision < 0 || *rh.Precision > 8) {
		c.errf("OT037", pos, p+".precision",
			"renderHints.precision must be between 0 and 8; got %d", *rh.Precision)
	}
	if len(strings.TrimSpace(rh.CurrencyCode)) > 8 {
		c.errf("OT037", pos, p+".currencyCode",
			"renderHints.currencyCode %q is too long (max 8 characters)", rh.CurrencyCode)
	}
	if tr.Base != "" && tr.Base != TArray {
		switch fmtKind {
		case "number", "percent", "currency":
			if !isNumericBaseType(tr.Base) {
				c.errf("OT037", pos, p+".format",
					"renderHints.format %q requires a numeric property type; got %s", fmtKind, tr)
			}
		case "datetime":
			if tr.Base != TDate && tr.Base != TTimestamp && tr.Base != TString {
				c.errf("OT037", pos, p+".format",
					"renderHints.format %q requires date, timestamp, or string; got %s", fmtKind, tr)
			}
		case "duration":
			if !isNumericBaseType(tr.Base) && tr.Base != TString {
				c.errf("OT037", pos, p+".format",
					"renderHints.format %q requires a numeric or string property type; got %s", fmtKind, tr)
			}
		}
	}
	if rh.CurrencyCode != "" && fmtKind != "" && fmtKind != "currency" {
		c.errf("OT037", pos, p+".currencyCode",
			"renderHints.currencyCode is only allowed when format is currency (or unset)")
	}
	for i, rule := range rh.ConditionalFormatting {
		rp := fmt.Sprintf("%s.conditionalFormatting[%d]", p, i)
		if !validConditionalFormatOps[rule.Op] {
			c.errf("OT037", pos, rp+".op",
				"conditionalFormatting[%d].op %q is invalid", i, rule.Op)
		}
		if !validConditionalFormatTones[rule.Tone] {
			c.errf("OT037", pos, rp+".tone",
				"conditionalFormatting[%d].tone %q must be neutral, info, success, warning, or danger", i, rule.Tone)
		}
		switch rule.Op {
		case "in":
			vals, ok := rule.Value.([]any)
			if !ok || len(vals) == 0 {
				c.errf("OT037", pos, rp+".value",
					"conditionalFormatting[%d] with op=in requires a non-empty array value", i)
			}
		case "eq", "ne", "gt", "gte", "lt", "lte", "contains":
			if rule.Value == nil {
				c.errf("OT037", pos, rp+".value",
					"conditionalFormatting[%d] with op=%s requires a non-null value", i, rule.Op)
			}
		}
	}
}
