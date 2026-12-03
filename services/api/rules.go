package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/cel-go/cel"

	"glassbox/lib"
)

// RuleDef is a published rule (spec 5.3). reason_texts is an additive field: plain-language
// text per reason code, shown to the applicant.
type RuleDef struct {
	RuleID           string            `json:"rule_id"`
	Version          int               `json:"version"`
	Description      string            `json:"description"`
	FactsSchema      string            `json:"facts_schema"`
	Eligible         string            `json:"eligible"`
	Amount           string            `json:"amount"`
	Reasons          map[string]string `json:"reasons"`
	ReasonTexts      map[string]string `json:"reason_texts,omitempty"`
	HumanReviewAbove float64           `json:"human_review_above_usd"`
	// MaxAward is the most this rule may award to one case, and the most an appeal may overturn a decision to. A rule
	// published from now on must set it (createRule); one published before it existed has none and is still evaluated.
	MaxAward      float64 `json:"max_award_usd,omitempty"`
	ApprovedBy    string  `json:"approved_by,omitempty"`
	EffectiveFrom string  `json:"effective_from"`
}

// Outcome is what the rule decided.
type Outcome struct {
	Outcome     string  `json:"outcome"` // approved | denied
	Amount      float64 `json:"amount,omitempty"`
	ReasonCode  string  `json:"reason_code"`
	ReasonText  string  `json:"reason_text"`
	NeedsHuman  bool    `json:"needs_human"`
	FactsHash   string  `json:"facts_hash"`
	RuleVersion string  `json:"rule"` // rule_id@version
}

// compiled holds the CEL programs for a rule.
type compiled struct {
	def      RuleDef
	eligible cel.Program
	amount   cel.Program
	reasons  map[string]cel.Program
	codes    []string // sorted, so the first matching reason is deterministic
}

var celEnv *cel.Env

func init() {
	var err error
	celEnv, err = cel.NewEnv(cel.Variable("facts", cel.MapType(cel.StringType, cel.DynType)))
	if err != nil {
		panic(err)
	}
}

const celCostLimit = 100_000

func compileExpr(expr string, want ...*cel.Type) (cel.Program, error) {
	ast, iss := celEnv.Compile(expr)
	if iss.Err() != nil {
		return nil, iss.Err()
	}
	ok := false
	for _, w := range want {
		if ast.OutputType().IsAssignableType(w) || ast.OutputType() == cel.DynType {
			ok = true
		}
	}
	if !ok {
		return nil, fmt.Errorf("expression %q has type %s", expr, ast.OutputType())
	}
	return celEnv.Program(ast, cel.CostLimit(celCostLimit))
}

// ParseRule validates and compiles a rule definition. Invalid CEL is rejected at draft time.
func ParseRule(raw []byte) (*compiled, error) {
	var d RuleDef
	if err := strictUnmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("rule JSON: %w", err)
	}
	switch {
	case d.RuleID == "" || strings.ContainsAny(d.RuleID, " /@"):
		return nil, errors.New("rule_id is required and must not contain spaces, / or @")
	case len(d.RuleID) > maxRuleIDLen:
		return nil, fmt.Errorf("rule_id may be at most %d characters (it is written into every signed decision record)", maxRuleIDLen)
	case d.Version < 1:
		return nil, errors.New("version must be >= 1")
	case d.FactsSchema == "":
		return nil, errors.New("facts_schema is required")
	case d.HumanReviewAbove < 0:
		return nil, errors.New("human_review_above_usd must be >= 0")
	case d.MaxAward < 0 || d.MaxAward > lib.MaxUSD || math.IsNaN(d.MaxAward):
		return nil, fmt.Errorf("max_award_usd must be from 0 to %.0f", lib.MaxUSD)
	}
	if _, err := lib.WholeCents(d.MaxAward); d.MaxAward != 0 && err != nil {
		return nil, fmt.Errorf("max_award_usd: %v", err)
	}
	if _, err := time.Parse(time.RFC3339, d.EffectiveFrom); err != nil {
		return nil, errors.New("effective_from must be an RFC 3339 timestamp")
	}
	c := &compiled{def: d, reasons: map[string]cel.Program{}}
	var err error
	if c.eligible, err = compileExpr(d.Eligible, cel.BoolType); err != nil {
		return nil, fmt.Errorf("eligible: %w", err)
	}
	if c.amount, err = compileExpr(d.Amount, cel.DoubleType, cel.IntType); err != nil {
		return nil, fmt.Errorf("amount: %w", err)
	}
	for code, expr := range d.Reasons {
		if len(code) > maxReasonCodeLen {
			return nil, fmt.Errorf("reason code %.20q... is longer than %d characters (reason codes are written into signed records)", code, maxReasonCodeLen)
		}
		if c.reasons[code], err = compileExpr(expr, cel.BoolType); err != nil {
			return nil, fmt.Errorf("reason %q: %w", code, err)
		}
		c.codes = append(c.codes, code)
	}
	sort.Strings(c.codes)
	return c, nil
}

func strictUnmarshal(raw []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Evaluate runs the rule on confirmed facts. It has no side effects.
func (c *compiled) Evaluate(facts map[string]any) (Outcome, error) {
	fh, err := lib.JCS(facts)
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{FactsHash: lib.SHA256Hex(fh), RuleVersion: fmt.Sprintf("%s@%d", c.def.RuleID, c.def.Version)}
	in := map[string]any{"facts": facts}

	v, _, err := c.eligible.Eval(in)
	if err != nil {
		return Outcome{}, fmt.Errorf("eligible: %w", err)
	}
	if ok, _ := v.Value().(bool); !ok {
		out.Outcome = "denied"
		out.ReasonCode = "not_eligible"
		for _, code := range c.codes {
			rv, _, err := c.reasons[code].Eval(in)
			if err != nil {
				return Outcome{}, fmt.Errorf("reason %q: %w", code, err)
			}
			if hit, _ := rv.Value().(bool); hit {
				out.ReasonCode = code
				break
			}
		}
		out.ReasonText = c.def.ReasonTexts[out.ReasonCode]
		if out.ReasonText == "" {
			out.ReasonText = "Not eligible under this programme's published rule (" + out.ReasonCode + ")."
		}
		return out, nil
	}

	av, _, err := c.amount.Eval(in)
	if err != nil {
		return Outcome{}, fmt.Errorf("amount: %w", err)
	}
	var amt float64
	switch n := av.Value().(type) {
	case float64:
		amt = n
	case int64:
		amt = float64(n)
	default:
		return Outcome{}, fmt.Errorf("amount expression returned %T", n)
	}
	amt = lib.RoundCents(amt)
	if amt > lib.MaxUSD {
		return Outcome{}, fmt.Errorf("amount %.2f is above the largest amount the system pays (%.0f)", amt, lib.MaxUSD)
	}
	if amt <= 0 || math.IsNaN(amt) || math.IsInf(amt, 0) {
		out.Outcome, out.ReasonCode = "denied", "no_amount"
		out.ReasonText = "The rule awarded no amount for these facts."
		return out, nil
	}
	capped := false
	if c.def.MaxAward > 0 && amt > c.def.MaxAward {
		// The rule's own ceiling: whatever the amount expression says, one case is never awarded more than this.
		amt, capped = c.def.MaxAward, true
	}
	out.Outcome, out.Amount, out.ReasonCode = "approved", amt, "eligible"
	out.NeedsHuman = amt > c.def.HumanReviewAbove
	out.ReasonText = c.def.ReasonTexts["eligible"]
	if out.ReasonText == "" {
		out.ReasonText = "Eligible under this programme's published rule."
	}
	if capped {
		out.ReasonText += fmt.Sprintf(" The award is limited to this programme's maximum of $%.2f.", c.def.MaxAward)
	}
	if out.NeedsHuman {
		out.ReasonText += fmt.Sprintf(" Amounts over $%.0f are checked by a named staff member before payment.", c.def.HumanReviewAbove)
	}
	return out, nil
}

// ValidateFacts checks facts against the JSON Schema subset the fact schemas use:
// type object, required, additionalProperties:false, and per-property type/minimum/maximum/enum.
func ValidateFacts(schema map[string]any, facts map[string]any) error {
	props, _ := schema["properties"].(map[string]any)
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if _, present := facts[r.(string)]; !present {
				return fmt.Errorf("missing fact %q", r)
			}
		}
	}
	for k, v := range facts {
		ps, known := props[k].(map[string]any)
		if !known {
			if ap, ok := schema["additionalProperties"].(bool); ok && !ap {
				return fmt.Errorf("unknown fact %q", k)
			}
			continue
		}
		switch ps["type"] {
		case "number", "integer":
			f, ok := v.(float64)
			if !ok {
				return fmt.Errorf("fact %q must be a number", k)
			}
			if ps["type"] == "integer" && f != math.Trunc(f) {
				return fmt.Errorf("fact %q must be an integer", k)
			}
			if m, ok := ps["minimum"].(float64); ok && f < m {
				return fmt.Errorf("fact %q must be at least %v", k, m)
			}
			if m, ok := ps["maximum"].(float64); ok && f > m {
				return fmt.Errorf("fact %q must be at most %v", k, m)
			}
		case "string":
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("fact %q must be a string", k)
			}
			if en, ok := ps["enum"].([]any); ok {
				found := false
				for _, e := range en {
					found = found || e == s
				}
				if !found {
					return fmt.Errorf("fact %q is not an allowed value", k)
				}
			}
		case "boolean":
			if _, ok := v.(bool); !ok {
				return fmt.Errorf("fact %q must be true or false", k)
			}
		}
	}
	return nil
}
