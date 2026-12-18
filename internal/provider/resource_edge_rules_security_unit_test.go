package provider

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Tests for the security review of railway_edge_rules (17 Dec 2026).

func edgeSecPrior() []EdgeRuleModel {
	return []EdgeRuleModel{
		{Id: types.StringValue("rul_path"), Priority: types.Int64Value(5), Conditions: []EdgeConditionModel{
			{Attribute: types.StringValue("path"), Operator: types.StringValue("matches"), HeaderName: types.StringNull(), Value: types.StringValue("/admin*"), SensitiveValue: types.StringNull()},
		}},
		{Id: types.StringValue("rul_lock"), Priority: types.Int64Value(10), Conditions: []EdgeConditionModel{
			{Attribute: types.StringValue("path"), Operator: types.StringValue("contains"), HeaderName: types.StringNull(), Value: types.StringValue("/api"), SensitiveValue: types.StringNull()},
			{Attribute: types.StringValue("header"), Operator: types.StringValue("eq"), HeaderName: types.StringValue("x-origin-lock"), Value: types.StringNull(), SensitiveValue: types.StringValue("s3cret")},
		}},
	}
}

func edgeSecLock(id string, priority int64, conds ...edgeCondition) edgeRule {
	return edgeRule{ID: id, Priority: priority, Enabled: true, Match: edgeMatchNone, Action: edgeActionBlock, Conditions: conds}
}

// Finding 1 (critical): a secret must never be read back into the visible
// value attribute, whatever was added, removed or reordered on Railway.
func TestEdgeRuleModels_secretNeverMovesToValue(t *testing.T) {
	hn, secret, api, admin := "x-origin-lock", "s3cret", "/api", "/admin*" //nolint:gosec // test fixture, not a credential
	header := edgeCondition{Attribute: "header", HeaderName: &hn, Operator: "eq", Value: &secret}
	apiCond := edgeCondition{Attribute: "path", Operator: "contains", Value: &api}
	cases := map[string]struct {
		stored []edgeRule
		prior  []EdgeRuleModel
	}{
		"rule in front removed on Railway": {stored: []edgeRule{edgeSecLock("rul_lock", 10, apiCond, header)}, prior: edgeSecPrior()},
		"conditions reordered on Railway":  {stored: []edgeRule{edgeSecLock("rul_lock", 10, header, apiCond)}, prior: edgeSecPrior()},
		"id changed, priority kept":        {stored: []edgeRule{edgeSecLock("rul_new", 10, header)}, prior: edgeSecPrior()},
		"rule moved to another priority":   {stored: []edgeRule{edgeSecLock("rul_other", 5, header)}, prior: edgeSecPrior()},
		"secret reused on a path condition": {stored: []edgeRule{edgeSecLock("rul_path", 5,
			edgeCondition{Attribute: "path", Operator: "matches", Value: &secret})}, prior: edgeSecPrior()},
		"import, no prior": {stored: []edgeRule{edgeSecLock("rul_lock", 10, header)}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			for _, r := range edgeRuleModels(tc.stored, tc.prior) {
				for _, c := range r.Conditions {
					if c.Value.ValueString() == secret {
						t.Fatalf("secret read back into value: %+v", c)
					}
				}
			}
		})
	}
	// Non-secret values stay visible.
	got := edgeRuleModels([]edgeRule{
		{ID: "rul_path", Priority: 5, Enabled: true, Match: edgeMatchAll, Action: edgeActionAllow, Conditions: []edgeCondition{{Attribute: "path", Operator: "matches", Value: &admin}}},
		edgeSecLock("rul_lock", 10, apiCond, header),
	}, edgeSecPrior())
	if got[0].Conditions[0].Value.ValueString() != admin || got[1].Conditions[0].Value.ValueString() != api {
		t.Errorf("non-secret values should stay in value: %+v", got)
	}
	if got[1].Conditions[1].SensitiveValue.ValueString() != secret {
		t.Errorf("secret should be in sensitive_value: %+v", got[1].Conditions[1])
	}
}

// Finding 2: anything stored that the resource does not model makes the rule
// unsupported, so the plan shows a change rather than a weaker rule hiding
// behind matching attributes.
func TestEdgeRulesCodec_unmodelledSettingsAreUnsupported(t *testing.T) {
	base := `{"id":"rul_1","priority":10,"enabled":true,"if":{"not":{"or":[{"attr":"http.header","key":"x-origin-lock","op":"eq","value":"s"%s}]}},"then":{"action":"block","params":{"status":403%s}}%s}`
	cases := map[string]string{
		"top-level setting":  `{"version":1,"mode":"log_only","rules":[` + sprintf3(base, "", "", "") + `]}`,
		"unknown version":    `{"version":2,"rules":[` + sprintf3(base, "", "", "") + `]}`,
		"rule-level field":   `{"version":1,"rules":[` + sprintf3(base, "", "", `,"dry_run":true`) + `]}`,
		"condition field":    `{"version":1,"rules":[` + sprintf3(base, `,"negate":true`, "", "") + `]}`,
		"action param field": `{"version":1,"rules":[` + sprintf3(base, "", `,"log_only":true`, "") + `]}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			var raw map[string]interface{}
			if err := json.Unmarshal([]byte(doc), &raw); err != nil {
				t.Fatal(err)
			}
			rules, err := decodeEdgeRuleset(raw)
			if err != nil {
				t.Fatal(err)
			}
			if rules[0].Match != edgeUnsupported {
				t.Errorf("want unsupported, got %q", rules[0].Match)
			}
		})
	}
	var raw map[string]interface{}
	_ = json.Unmarshal([]byte(`{"version":1,"rules":[`+sprintf3(base, "", "", "")+`]}`), &raw)
	if rules, _ := decodeEdgeRuleset(raw); rules[0].Match != edgeMatchNone {
		t.Errorf("the exact origin lock should decode as match none, got %q", rules[0].Match)
	}
}

func sprintf3(f, a, b, c string) string {
	return strings.Replace(strings.Replace(strings.Replace(f, "%s", a, 1), "%s", b, 1), "%s", c, 1)
}

// Finding 3: creating over rules that already exist on Railway is refused,
// because the write would delete them without the plan showing it.
func TestEdgeRulesResource_createRefusesExistingRules(t *testing.T) {
	api := &fakeEdgeAPI{stored: map[string]interface{}{"version": 1, "rules": []interface{}{
		map[string]interface{}{"id": "rul_dash", "priority": 1, "enabled": true,
			"if": map[string]interface{}{"attr": "ipv4.src", "op": "eq", "value": "198.51.100.1"}, "then": map[string]interface{}{"action": "block"}},
	}}}
	srv := api.server(t)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      edgeOriginLockConfig(srv.URL, "s3cret-1"),
			ExpectError: regexp.MustCompile(`Edge rules already exist`),
		}},
	})
	if api.writes != 0 {
		t.Errorf("create wrote to Railway %d time(s) over existing rules", api.writes)
	}
}

// Finding 6: Railway's error text is shown without any secret in it.
func TestRedactEdgeSecrets(t *testing.T) {
	got := redactEdgeSecrets(`invalid edge rules: value "s3cret" too long`, edgeSecPrior())
	if strings.Contains(got, "s3cret") || !strings.Contains(got, "(sensitive value)") {
		t.Errorf("secret not redacted: %s", got)
	}
}

// Re-review W1: a public value next to a secret on the same header and
// operator, or a public value equal to a secret elsewhere, reads back where
// the configuration has it, so the plan settles.
func TestEdgeRuleModels_publicValuesSettle(t *testing.T) {
	hn, pub, sec := "x-h", "pub", "sec"
	prior := []EdgeRuleModel{{Id: types.StringValue("rul_1"), Priority: types.Int64Value(1), Conditions: []EdgeConditionModel{
		{Attribute: types.StringValue("header"), HeaderName: types.StringValue(hn), Operator: types.StringValue("eq"), Value: types.StringValue(pub), SensitiveValue: types.StringNull()},
		{Attribute: types.StringValue("header"), HeaderName: types.StringValue(hn), Operator: types.StringValue("eq"), Value: types.StringNull(), SensitiveValue: types.StringValue(sec)},
	}}, {Id: types.StringValue("rul_2"), Priority: types.Int64Value(2), Conditions: []EdgeConditionModel{
		{Attribute: types.StringValue("path"), HeaderName: types.StringNull(), Operator: types.StringValue("eq"), Value: types.StringValue(sec), SensitiveValue: types.StringNull()},
	}}}
	got := edgeRuleModels([]edgeRule{
		{ID: "rul_1", Priority: 1, Enabled: true, Match: edgeMatchAny, Action: edgeActionBlock, Conditions: []edgeCondition{
			{Attribute: "header", HeaderName: &hn, Operator: "eq", Value: &pub},
			{Attribute: "header", HeaderName: &hn, Operator: "eq", Value: &sec},
		}},
		{ID: "rul_2", Priority: 2, Enabled: true, Match: edgeMatchAll, Action: edgeActionBlock, Conditions: []edgeCondition{
			{Attribute: "path", Operator: "eq", Value: &sec},
		}},
	}, prior)
	if got[0].Conditions[0].Value.ValueString() != pub || got[0].Conditions[1].SensitiveValue.ValueString() != sec {
		t.Errorf("rule 1 did not read back as configured: %+v", got[0].Conditions)
	}
	if got[1].Conditions[0].Value.ValueString() != sec {
		t.Errorf("a value configured in plain value should stay there: %+v", got[1].Conditions)
	}
}

// Re-review W2: overlapping, JSON-escaped and case-changed echoes are redacted.
func TestRedactEdgeSecrets_forms(t *testing.T) {
	rules := []EdgeRuleModel{{Conditions: []EdgeConditionModel{
		{SensitiveValue: types.StringValue("abc")}, {SensitiveValue: types.StringValue("abcdef")}, {SensitiveValue: types.StringValue(`q"t\x`)},
	}}}
	for _, text := range []string{`value abcdef rejected`, `value ABCDEF rejected`, `{"value":"q\"t\\x"}`} {
		got := redactEdgeSecrets(text, rules)
		for _, leak := range []string{"abc", "ABC", "def", "DEF", `q\"t`, `q"t`} {
			if strings.Contains(got, leak) {
				t.Errorf("%q -> %q still contains %q", text, got, leak)
			}
		}
	}
}
