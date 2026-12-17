package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	edgeTestServiceId = "00000000-0000-0000-0000-000000000003"
	edgeTestEnvId     = "00000000-0000-0000-0000-000000000002"
)

// fakeEdgeAPI stands in for Railway: it keeps the last ruleset written and
// returns it on read, assigning rul_ ids to rules without one, as Railway
// does. It stores the ruleset verbatim, as Railway was observed to.
type fakeEdgeAPI struct {
	mu      sync.Mutex
	stored  map[string]interface{}
	writes  int
	nextID  int
	failMsg string
	// failReads makes getServiceEdgeRules fail with this message once a
	// write has been refused, so the refresh before it still works.
	failReads string
	refused   bool
}

func (f *fakeEdgeAPI) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OperationName string `json:"operationName"`
			Variables     struct {
				Input struct {
					EdgeRules map[string]interface{} `json:"edgeRules"`
				} `json:"input"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("fake edge API: bad request: %s", err)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.OperationName {
		case "updateServiceEdgeRules":
			if f.failMsg != "" {
				f.refused = true
				_, _ = fmt.Fprintf(w, `{"errors":[{"message":%q}],"data":null}`, f.failMsg)
				return
			}
			f.writes++
			f.stored = req.Variables.Input.EdgeRules
			if rules, ok := f.stored["rules"].([]interface{}); ok {
				for _, item := range rules {
					rule := item.(map[string]interface{})
					if _, has := rule["id"]; !has {
						f.nextID++
						rule["id"] = fmt.Sprintf("rul_fake%d", f.nextID)
					}
				}
			}
			body, _ := json.Marshal(map[string]interface{}{"data": map[string]interface{}{
				"updateServiceEdgeRules": map[string]interface{}{"id": "ec-1", "edgeRules": f.stored}}})
			_, _ = w.Write(body)
		case "getServiceEdgeRules":
			if f.failReads != "" && f.refused {
				_, _ = fmt.Fprintf(w, `{"errors":[{"message":%q}],"data":null}`, f.failReads)
				return
			}
			body, _ := json.Marshal(map[string]interface{}{"data": map[string]interface{}{
				"serviceInstance": map[string]interface{}{"edgeConfig": map[string]interface{}{"id": "ec-1", "edgeRules": f.stored}}}})
			_, _ = w.Write(body)
		default:
			t.Errorf("fake edge API: unexpected operation %q", req.OperationName)
		}
	}))
}

func (f *fakeEdgeAPI) snapshot() map[string]interface{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(f.stored)
	var out map[string]interface{}
	_ = json.Unmarshal(b, &out)
	return out
}

// The configuration Iora's origin lock uses: refuse any request whose
// X-Origin-Lock header is not the shared secret.
func edgeOriginLockConfig(serverURL, secret string) string {
	return testUnitProviderConfig(serverURL) + fmt.Sprintf(`
variable "origin_lock_secret" {
  type      = string
  sensitive = true
  default   = %q
}

resource "railway_edge_rules" "test" {
  service_id     = %q
  environment_id = %q

  rules = [
    {
      description = "Origin lock"
      priority    = 10
      match       = "none"
      conditions = [
        {
          attribute       = "header"
          header_name     = "x-origin-lock"
          operator        = "eq"
          sensitive_value = var.origin_lock_secret
        },
      ]
      action = "block"
      block  = { status = 403 }
    },
  ]
}
`, secret, edgeTestServiceId, edgeTestEnvId)
}

func TestEdgeRulesResource_originLockLifecycle(t *testing.T) {
	api := &fakeEdgeAPI{}
	srv := api.server(t)
	defer srv.Close()

	wantStored := map[string]interface{}{
		"version": float64(1),
		"rules": []interface{}{map[string]interface{}{
			"id": "rul_fake1", "description": "Origin lock", "priority": float64(10), "enabled": true,
			"if": map[string]interface{}{"not": map[string]interface{}{"or": []interface{}{
				map[string]interface{}{"attr": "http.header", "key": "x-origin-lock", "op": "eq", "value": "s3cret-1"},
			}}},
			"then": map[string]interface{}{"action": "block", "params": map[string]interface{}{"status": float64(403)}},
		}},
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			if s := api.snapshot(); s != nil {
				return fmt.Errorf("ruleset not cleared on destroy: %v", s)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: edgeOriginLockConfig(srv.URL, "s3cret-1"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_edge_rules.test", "id", edgeTestServiceId+":"+edgeTestEnvId),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.#", "1"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.id", "rul_fake1"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.enabled", "true"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.conditions.0.sensitive_value", "s3cret-1"),
					resource.TestCheckNoResourceAttr("railway_edge_rules.test", "rules.0.conditions.0.value"),
					func(*terraform.State) error {
						if got := api.snapshot(); !reflect.DeepEqual(got, wantStored) {
							return fmt.Errorf("stored ruleset\n got: %v\nwant: %v", got, wantStored)
						}
						return nil
					},
				),
			},
			// Rotating the secret is an in-place update that keeps the rule id.
			{
				Config: edgeOriginLockConfig(srv.URL, "s3cret-2"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("railway_edge_rules.test", plancheck.ResourceActionUpdate)},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.id", "rul_fake1"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.conditions.0.sensitive_value", "s3cret-2"),
				),
			},
			{
				ResourceName:      "railway_edge_rules.test",
				ImportState:       true,
				ImportStateId:     edgeTestServiceId + ":" + edgeTestEnvId,
				ImportStateVerify: true,
			},
		},
	})
}

func TestEdgeRulesResource_allMatchModesAndActions(t *testing.T) {
	api := &fakeEdgeAPI{}
	srv := api.server(t)
	defer srv.Close()

	config := testUnitProviderConfig(srv.URL) + fmt.Sprintf(`
resource "railway_edge_rules" "test" {
  service_id     = %q
  environment_id = %q

  rules = [
    {
      priority   = 10
      conditions = [
        { attribute = "path", operator = "matches", value = "/admin*" },
        { attribute = "client_ip", operator = "in", values = ["203.0.113.0/24", "198.51.100.7"] },
      ]
      action = "allow"
    },
    {
      priority   = 20
      match      = "any"
      conditions = [{ attribute = "host", operator = "eq", value = "old.example.com" }]
      action     = "redirect"
      redirect   = { host = "new.example.com", status = 308, preserve_query = false }
    },
    {
      priority   = 30
      enabled    = false
      conditions = [{ attribute = "path", operator = "contains", value = "/api" }]
      action     = "cache_override"
      cache_override = { bypass = true }
    },
    {
      priority   = 40
      conditions = [{ attribute = "header", header_name = "user-agent", operator = "contains", value = "BadBot" }]
      action     = "challenge"
    },
  ]
}
`, edgeTestServiceId, edgeTestEnvId)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.#", "4"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.match", "all"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.conditions.1.values.#", "2"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.1.redirect.host", "new.example.com"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.2.enabled", "false"),
					// A header comparison set with value stays in value.
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.3.conditions.0.value", "BadBot"),
					func(*terraform.State) error {
						rules := api.snapshot()["rules"].([]interface{})
						allow := rules[0].(map[string]interface{})["if"].(map[string]interface{})
						if _, ok := allow["and"]; !ok {
							return fmt.Errorf("two conditions with match=all should encode as and, got %v", allow)
						}
						redirect := rules[1].(map[string]interface{})["if"].(map[string]interface{})
						if _, ok := redirect["or"]; !ok {
							return fmt.Errorf("match=any should encode as or, got %v", redirect)
						}
						return nil
					},
				),
			},
			// Re-planning the same config must be empty (no drift from round trip).
			{Config: config, PlanOnly: true},
		},
	})
}

func TestEdgeRulesResource_driftFromNestedGroupIsOverwritten(t *testing.T) {
	api := &fakeEdgeAPI{}
	srv := api.server(t)
	defer srv.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: edgeOriginLockConfig(srv.URL, "s3cret-1"),
				Check: func(*terraform.State) error {
					// Someone edits the rule in Railway's dashboard into a nested group.
					api.mu.Lock()
					rule := api.stored["rules"].([]interface{})[0].(map[string]interface{})
					rule["if"] = map[string]interface{}{"and": []interface{}{
						map[string]interface{}{"or": []interface{}{map[string]interface{}{"attr": "http.path", "op": "eq", "value": "/"}}},
					}}
					api.mu.Unlock()
					return nil
				},
				ExpectNonEmptyPlan: true,
			},
			{
				Config: edgeOriginLockConfig(srv.URL, "s3cret-1"),
				Check:  resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.match", "none"),
			},
		},
	})
}

func TestEdgeRulesResource_explainsMissingDomain(t *testing.T) {
	api := &fakeEdgeAPI{failMsg: "Service has no domains routed through the edge — add a domain before configuring edge rules"}
	srv := api.server(t)
	defer srv.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{{
			Config:      edgeOriginLockConfig(srv.URL, "s3cret-1"),
			ExpectError: regexp.MustCompile(`(?s)railway_service_domain\s+or\s+railway_custom_domain\s+first`),
		}},
	})
}

func TestEdgeRulesResource_validation(t *testing.T) {
	cases := map[string]struct {
		rule string
		want string
	}{
		"header without header_name": {
			`{ priority = 1, conditions = [{ attribute = "header", operator = "eq", value = "x" }], action = "block" }`,
			`header_name is required`,
		},
		"header_name on path": {
			`{ priority = 1, conditions = [{ attribute = "path", header_name = "x", operator = "eq", value = "/" }], action = "block" }`,
			`header_name only applies`,
		},
		"operator not valid for attribute": {
			`{ priority = 1, conditions = [{ attribute = "client_ip", operator = "matches", value = "10.*" }], action = "block" }`,
			`client_ip does not support operator "matches"`,
		},
		"in with value": {
			`{ priority = 1, conditions = [{ attribute = "host", operator = "in", value = "a" }], action = "block" }`,
			`operator in takes values`,
		},
		"eq with both values": {
			`{ priority = 1, conditions = [{ attribute = "path", operator = "eq", value = "/", sensitive_value = "/" }], action = "block" }`,
			`exactly one of value or sensitive_value`,
		},
		"redirect without target": {
			`{ priority = 1, conditions = [{ attribute = "path", operator = "eq", value = "/" }], action = "redirect", redirect = { status = 301 } }`,
			`exactly one of host or location`,
		},
		"block options on allow": {
			`{ priority = 1, conditions = [{ attribute = "path", operator = "eq", value = "/" }], action = "allow", block = { status = 401 } }`,
			`block only applies when action is block`,
		},
		"empty block": {
			`{ priority = 1, conditions = [{ attribute = "path", operator = "eq", value = "/" }], action = "block", block = {} }`,
			`block sets neither status nor body`,
		},
		"cache_override needs one option": {
			`{ priority = 1, conditions = [{ attribute = "path", operator = "eq", value = "/" }], action = "cache_override", cache_override = { bypass = false } }`,
			`exactly one of ttl_seconds or bypass`,
		},
		"block status out of range": {
			`{ priority = 1, conditions = [{ attribute = "path", operator = "eq", value = "/" }], action = "block", block = { status = 500 } }`,
			`between 400 and 499`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
				Steps: []resource.TestStep{{
					Config: testUnitProviderConfig("http://127.0.0.1:1") + fmt.Sprintf(`
resource "railway_edge_rules" "test" {
  service_id     = %q
  environment_id = %q
  rules          = [%s]
}
`, edgeTestServiceId, edgeTestEnvId, tc.rule),
					PlanOnly:    true,
					ExpectError: regexp.MustCompile(regexp.QuoteMeta(tc.want)),
				}},
			})
		})
	}

	t.Run("duplicate priority", func(t *testing.T) {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
			Steps: []resource.TestStep{{
				Config: testUnitProviderConfig("http://127.0.0.1:1") + fmt.Sprintf(`
resource "railway_edge_rules" "test" {
  service_id     = %q
  environment_id = %q
  rules = [
    { priority = 5, conditions = [{ attribute = "path", operator = "eq", value = "/a" }], action = "block" },
    { priority = 5, conditions = [{ attribute = "path", operator = "eq", value = "/b" }], action = "block" },
  ]
}
`, edgeTestServiceId, edgeTestEnvId),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`both have priority 5`),
			}},
		})
	})
}

func TestEdgeRulesCodec_roundTrip(t *testing.T) {
	str := func(s string) *string { return &s }
	i64 := func(n int64) *int64 { return &n }
	yes := true
	rules := []edgeRule{
		{ID: "rul_1", Priority: 1, Enabled: true, Match: edgeMatchNone, Action: edgeActionBlock, BlockStatus: i64(403),
			Conditions: []edgeCondition{{Attribute: "header", HeaderName: str("x-origin-lock"), Operator: "eq", Value: str("s")}}},
		{Priority: 2, Enabled: false, Match: edgeMatchAll, Action: edgeActionAllow, Description: str("office"),
			Conditions: []edgeCondition{{Attribute: "client_ip", Operator: "not_in", Values: []string{"10.0.0.0/8"}}, {Attribute: "path", Operator: "matches", Value: str("/a*")}}},
		{Priority: 3, Enabled: true, Match: edgeMatchAny, Action: edgeActionRedirect, RedirectLocation: str("https://example.com/"), RedirectStatus: i64(302),
			Conditions: []edgeCondition{{Attribute: "host", Operator: "eq", Value: str("a.example.com")}}},
		{Priority: 4, Enabled: true, Match: edgeMatchAll, Action: edgeActionCacheOverride, CacheBypass: &yes,
			Conditions: []edgeCondition{{Attribute: "path", Operator: "contains", Value: str("/api")}}},
	}
	// Through JSON, as the request and response travel.
	b, err := json.Marshal(encodeEdgeRuleset(rules))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	got, err := decodeEdgeRuleset(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, rules) {
		t.Errorf("round trip changed the rules\n got: %+v\nwant: %+v", got, rules)
	}
}

func TestEdgeRulesCodec_decodesDashboardShapes(t *testing.T) {
	// The dashboard writes "not" around a single clause, and omits enabled.
	var raw map[string]interface{}
	_ = json.Unmarshal([]byte(`{"version":1,"rules":[
	  {"id":"rul_a","priority":1,"if":{"not":{"attr":"http.header","key":"x","op":"eq","value":"v"}},"then":{"action":"block"}},
	  {"id":"rul_b","priority":2,"if":{"and":[{"or":[{"attr":"http.path","op":"eq","value":"/"}]}]},"then":{"action":"block"}},
	  {"id":"rul_c","priority":3,"if":{"attr":"http.path","op":"eq","value":"/"},"then":{"action":"teleport"}}
	]}`), &raw)
	got, err := decodeEdgeRuleset(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Match != edgeMatchNone || !got[0].Enabled || len(got[0].Conditions) != 1 {
		t.Errorf("not(clause) should decode as match=none, enabled: got %+v", got[0])
	}
	if got[1].Match != edgeUnsupported {
		t.Errorf("a nested group should decode as unsupported, got %q", got[1].Match)
	}
	if got[2].Action != edgeUnsupported {
		t.Errorf("an unknown action should decode as unsupported, got %q", got[2].Action)
	}
	if rules, err := decodeEdgeRuleset(nil); err != nil || rules != nil {
		t.Errorf("a cleared (null) ruleset should decode to no rules, got %v, %v", rules, err)
	}
}

// edgeGrownConfig is the origin lock with three rules added in front of it,
// so the origin lock moves from position 0 to position 3.
func edgeGrownConfig(serverURL, secret string) string {
	return testUnitProviderConfig(serverURL) + fmt.Sprintf(`
resource "railway_edge_rules" "test" {
  service_id     = %q
  environment_id = %q

  rules = [
    {
      description = "Office may reach admin"
      priority    = 5
      conditions = [
        { attribute = "path", operator = "matches", value = "/admin*" },
        { attribute = "client_ip", operator = "in", values = ["203.0.113.0/24", "198.51.100.7"] },
      ]
      action = "allow"
    },
    {
      priority   = 20
      match      = "any"
      conditions = [{ attribute = "host", operator = "eq", value = "old.example.com" }]
      action     = "redirect"
      redirect   = { host = "new.example.com", status = 308 }
    },
    {
      priority       = 30
      enabled        = false
      conditions     = [{ attribute = "path", operator = "contains", value = "/api" }]
      action         = "cache_override"
      cache_override = { bypass = true }
    },
    {
      description = "Origin lock"
      priority    = 10
      match       = "none"
      conditions = [{
        attribute       = "header"
        header_name     = "x-origin-lock"
        operator        = "eq"
        sensitive_value = %q
      }]
      action = "block"
      block  = { status = 403 }
    },
  ]
}
`, edgeTestServiceId, edgeTestEnvId, secret)
}

// Adding rules in front of an existing one moves it to a new position; it
// keeps its id, matched by priority, and new rules get Railway's ids.
func TestEdgeRulesResource_rulesAddedInFront(t *testing.T) {
	api := &fakeEdgeAPI{}
	srv := api.server(t)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: edgeOriginLockConfig(srv.URL, "s3cret-1")},
			{
				Config: edgeGrownConfig(srv.URL, "s3cret-1"),
				Check: resource.ComposeAggregateTestCheckFunc(
					// The origin lock keeps its id at its new position.
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.3.id", "rul_fake1"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.id", "rul_fake2"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.1.id", "rul_fake3"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.2.id", "rul_fake4"),
				),
			},
			{Config: edgeGrownConfig(srv.URL, "s3cret-1"), PlanOnly: true},
			{
				// Back to the origin lock alone: it is still rul_fake1.
				Config: edgeOriginLockConfig(srv.URL, "s3cret-1"),
				Check:  resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.id", "rul_fake1"),
			},
		},
	})
}

// Railway answers "Not Authorized" for a service that is gone and also for a
// token that may not change it. Destroy must not report success while the
// rules are still on Railway.
func TestEdgeRulesResource_destroyRefusedIsNotSuccess(t *testing.T) {
	api := &fakeEdgeAPI{}
	srv := api.server(t)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: edgeOriginLockConfig(srv.URL, "s3cret-1")},
			{
				PreConfig: func() {
					api.mu.Lock()
					api.failMsg = "Not Authorized"
					api.mu.Unlock()
				},
				Config:      edgeOriginLockConfig(srv.URL, "s3cret-1"),
				Destroy:     true,
				ExpectError: regexp.MustCompile(`Unable to clear edge rules`),
			},
			{
				PreConfig: func() {
					api.mu.Lock()
					api.failMsg = ""
					api.mu.Unlock()
				},
				Config: edgeOriginLockConfig(srv.URL, "s3cret-1"),
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if rules, _ := api.snapshot()["rules"].([]interface{}); len(rules) != 0 {
				return fmt.Errorf("fake API still has %d rules", len(rules))
			}
			return nil
		},
	})
}

// If Railway refuses the clear and the read-back fails too, destroy cannot
// know the rules are gone, so it must not report success.
func TestEdgeRulesResource_destroyUnconfirmedIsNotSuccess(t *testing.T) {
	api := &fakeEdgeAPI{}
	srv := api.server(t)
	defer srv.Close()
	setFail := func(write, read string) func() {
		return func() {
			api.mu.Lock()
			api.failMsg, api.failReads, api.refused = write, read, false
			api.mu.Unlock()
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: edgeOriginLockConfig(srv.URL, "s3cret-1")},
			{
				PreConfig:   setFail("Not Authorized", "Problem processing request"),
				Config:      edgeOriginLockConfig(srv.URL, "s3cret-1"),
				Destroy:     true,
				ExpectError: regexp.MustCompile(`Unable to confirm edge rules were cleared`),
			},
			{PreConfig: setFail("", ""), Config: edgeOriginLockConfig(srv.URL, "s3cret-1")},
		},
	})
}
