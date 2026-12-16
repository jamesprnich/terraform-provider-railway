package provider

import (
	"fmt"
	"sort"
)

// This file converts between the provider's flat view of an Edge Rule and
// the JSON ruleset Railway's updateServiceEdgeRules mutation takes
// (https://docs.railway.com/networking/edge-rules). Railway stores the
// ruleset exactly as sent, so encode is deterministic and decode is its
// inverse; anything Railway returns that the flat view cannot express (a
// nested group, an unknown action) decodes with Match or Action set to
// edgeUnsupported, which never equals a configured value and so shows as
// drift for the next apply to overwrite.

const (
	edgeRulesetVersion = 1
	edgeUnsupported    = "unsupported"

	edgeMatchAll  = "all"
	edgeMatchAny  = "any"
	edgeMatchNone = "none"

	edgeActionBlock         = "block"
	edgeActionAllow         = "allow"
	edgeActionChallenge     = "challenge"
	edgeActionRedirect      = "redirect"
	edgeActionCacheOverride = "cache_override"
)

// edgeAttributes maps the provider's attribute names to Railway's
// identifiers, and lists the operators Railway accepts for each.
var edgeAttributes = map[string]struct {
	railway   string
	operators []string
}{
	"client_ip": {"ipv4.src", []string{"eq", "neq", "in", "not_in"}},
	"host":      {"http.host", []string{"eq", "neq", "in", "matches"}},
	"path":      {"http.path", []string{"eq", "neq", "contains", "matches"}},
	"header":    {"http.header", []string{"eq", "neq", "contains", "matches"}},
}

func edgeAttributeNames() []string {
	names := make([]string, 0, len(edgeAttributes))
	for name := range edgeAttributes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func edgeAttributeFromRailway(id string) (string, bool) {
	for name, a := range edgeAttributes {
		if a.railway == id {
			return name, true
		}
	}
	return "", false
}

func edgeOperatorTakesList(op string) bool { return op == "in" || op == "not_in" }

type edgeCondition struct {
	Attribute  string
	HeaderName *string
	Operator   string
	Value      *string
	Values     []string
}

type edgeRule struct {
	ID          string
	Description *string
	Priority    int64
	Enabled     bool
	Match       string
	Conditions  []edgeCondition
	Action      string

	BlockStatus *int64
	BlockBody   *string

	RedirectHost          *string
	RedirectLocation      *string
	RedirectStatus        *int64
	RedirectPreservePath  *bool
	RedirectPreserveQuery *bool

	CacheTTLSeconds *int64
	CacheBypass     *bool
}

// encodeEdgeRuleset builds the JSON ruleset for updateServiceEdgeRules.
func encodeEdgeRuleset(rules []edgeRule) map[string]interface{} {
	out := make([]interface{}, 0, len(rules))
	for _, r := range rules {
		rule := map[string]interface{}{
			"priority": r.Priority,
			"enabled":  r.Enabled,
			"if":       encodeEdgeMatch(r.Match, r.Conditions),
			"then":     encodeEdgeAction(r),
		}
		if r.ID != "" {
			rule["id"] = r.ID
		}
		if r.Description != nil {
			rule["description"] = *r.Description
		}
		out = append(out, rule)
	}
	return map[string]interface{}{"version": edgeRulesetVersion, "rules": out}
}

func encodeEdgeCondition(c edgeCondition) map[string]interface{} {
	clause := map[string]interface{}{
		"attr": edgeAttributes[c.Attribute].railway,
		"op":   c.Operator,
	}
	if c.HeaderName != nil {
		clause["key"] = *c.HeaderName
	}
	if edgeOperatorTakesList(c.Operator) {
		values := make([]interface{}, len(c.Values))
		for i, v := range c.Values {
			values[i] = v
		}
		clause["value"] = values
	} else if c.Value != nil {
		clause["value"] = *c.Value
	}
	return clause
}

// encodeEdgeMatch: all of one condition is the bare clause; all of several
// is "and"; any is "or"; none is "not" around "or" (the editor's "none of").
func encodeEdgeMatch(match string, conds []edgeCondition) map[string]interface{} {
	clauses := make([]interface{}, len(conds))
	for i, c := range conds {
		clauses[i] = encodeEdgeCondition(c)
	}
	switch match {
	case edgeMatchAny:
		return map[string]interface{}{"or": clauses}
	case edgeMatchNone:
		return map[string]interface{}{"not": map[string]interface{}{"or": clauses}}
	default:
		if len(clauses) == 1 {
			return clauses[0].(map[string]interface{})
		}
		return map[string]interface{}{"and": clauses}
	}
}

func encodeEdgeAction(r edgeRule) map[string]interface{} {
	params := map[string]interface{}{}
	switch r.Action {
	case edgeActionBlock:
		if r.BlockStatus != nil {
			params["status"] = *r.BlockStatus
		}
		if r.BlockBody != nil {
			params["body"] = *r.BlockBody
		}
	case edgeActionRedirect:
		if r.RedirectHost != nil {
			params["host"] = *r.RedirectHost
		}
		if r.RedirectLocation != nil {
			params["location"] = *r.RedirectLocation
		}
		if r.RedirectStatus != nil {
			params["status"] = *r.RedirectStatus
		}
		if r.RedirectPreservePath != nil {
			params["preserve_path"] = *r.RedirectPreservePath
		}
		if r.RedirectPreserveQuery != nil {
			params["preserve_query"] = *r.RedirectPreserveQuery
		}
	case edgeActionCacheOverride:
		if r.CacheTTLSeconds != nil {
			params["ttl_seconds"] = *r.CacheTTLSeconds
		}
		if r.CacheBypass != nil {
			params["bypass"] = *r.CacheBypass
		}
	}
	then := map[string]interface{}{"action": r.Action}
	if len(params) > 0 {
		then["params"] = params
	}
	return then
}

// decodeEdgeRuleset reads Railway's stored ruleset. A nil ruleset (cleared)
// decodes to no rules.
func decodeEdgeRuleset(raw map[string]interface{}) ([]edgeRule, error) {
	if raw == nil {
		return nil, nil
	}
	list, ok := raw["rules"].([]interface{})
	if !ok {
		if raw["rules"] == nil {
			return nil, nil
		}
		return nil, fmt.Errorf("edge ruleset has a rules field of type %T, expected a list", raw["rules"])
	}
	rules := make([]edgeRule, 0, len(list))
	for i, item := range list {
		m, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("edge rule %d is %T, expected an object", i, item)
		}
		rule := edgeRule{Enabled: true}
		rule.ID, _ = m["id"].(string)
		if d, ok := m["description"].(string); ok {
			rule.Description = &d
		}
		if p, ok := jsonInt(m["priority"]); ok {
			rule.Priority = p
		}
		if e, ok := m["enabled"].(bool); ok {
			rule.Enabled = e
		}
		ifClause, _ := m["if"].(map[string]interface{})
		rule.Match, rule.Conditions = decodeEdgeMatch(ifClause)
		then, _ := m["then"].(map[string]interface{})
		decodeEdgeAction(then, &rule)
		rules = append(rules, rule)
	}
	return rules, nil
}

func decodeEdgeMatch(clause map[string]interface{}) (string, []edgeCondition) {
	if clause == nil {
		return edgeUnsupported, nil
	}
	if c, ok := decodeEdgeCondition(clause); ok {
		return edgeMatchAll, []edgeCondition{c}
	}
	if conds, ok := decodeEdgeConditionList(clause["and"]); ok && len(clause) == 1 {
		return edgeMatchAll, conds
	}
	if conds, ok := decodeEdgeConditionList(clause["or"]); ok && len(clause) == 1 {
		return edgeMatchAny, conds
	}
	if inner, ok := clause["not"].(map[string]interface{}); ok && len(clause) == 1 {
		if c, ok := decodeEdgeCondition(inner); ok {
			return edgeMatchNone, []edgeCondition{c}
		}
		if conds, ok := decodeEdgeConditionList(inner["or"]); ok && len(inner) == 1 {
			return edgeMatchNone, conds
		}
	}
	return edgeUnsupported, nil
}

func decodeEdgeConditionList(v interface{}) ([]edgeCondition, bool) {
	list, ok := v.([]interface{})
	if !ok || len(list) == 0 {
		return nil, false
	}
	conds := make([]edgeCondition, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]interface{})
		if !ok {
			return nil, false
		}
		c, ok := decodeEdgeCondition(m)
		if !ok {
			return nil, false
		}
		conds = append(conds, c)
	}
	return conds, true
}

func decodeEdgeCondition(m map[string]interface{}) (edgeCondition, bool) {
	attrID, ok := m["attr"].(string)
	if !ok {
		return edgeCondition{}, false
	}
	attr, ok := edgeAttributeFromRailway(attrID)
	if !ok {
		return edgeCondition{}, false
	}
	op, _ := m["op"].(string)
	c := edgeCondition{Attribute: attr, Operator: op}
	if k, ok := m["key"].(string); ok {
		c.HeaderName = &k
	}
	switch v := m["value"].(type) {
	case string:
		c.Value = &v
	case []interface{}:
		c.Values = make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return edgeCondition{}, false
			}
			c.Values = append(c.Values, s)
		}
	default:
		return edgeCondition{}, false
	}
	return c, true
}

func decodeEdgeAction(then map[string]interface{}, r *edgeRule) {
	action, _ := then["action"].(string)
	params, _ := then["params"].(map[string]interface{})
	switch action {
	case edgeActionBlock:
		r.BlockStatus = jsonIntPtr(params["status"])
		r.BlockBody = jsonStringPtr(params["body"])
	case edgeActionRedirect:
		r.RedirectHost = jsonStringPtr(params["host"])
		r.RedirectLocation = jsonStringPtr(params["location"])
		r.RedirectStatus = jsonIntPtr(params["status"])
		r.RedirectPreservePath = jsonBoolPtr(params["preserve_path"])
		r.RedirectPreserveQuery = jsonBoolPtr(params["preserve_query"])
	case edgeActionCacheOverride:
		r.CacheTTLSeconds = jsonIntPtr(params["ttl_seconds"])
		r.CacheBypass = jsonBoolPtr(params["bypass"])
	case edgeActionAllow, edgeActionChallenge:
	default:
		action = edgeUnsupported
	}
	r.Action = action
}

// jsonInt accepts the float64 encoding/json produces and the int64 encode uses.
func jsonInt(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	}
	return 0, false
}

func jsonIntPtr(v interface{}) *int64 {
	if n, ok := jsonInt(v); ok {
		return &n
	}
	return nil
}

func jsonStringPtr(v interface{}) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func jsonBoolPtr(v interface{}) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}
