package provider

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

var regexpRuleID = regexp.MustCompile(`^rul_[a-z0-9]+$`)

// TestAccEdgeRulesResource runs an origin-lock rule against Railway: a
// service of its own with a Railway domain (Railway only accepts Edge Rules
// on a service with a domain), the rule created, read back, rotated in
// place, imported, extended with more rules, and cleared on destroy. The
// service and domain are destroyed with the test.
func TestAccEdgeRulesResource(t *testing.T) {
	name := testAccName("edge-" + acctest.RandString(4))

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckServiceDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccEdgeRulesConfig(name, "acc-secret-1", false),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.#", "1"),
					resource.TestMatchResourceAttr("railway_edge_rules.test", "rules.0.id", regexpRuleID),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.match", "none"),
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.conditions.0.sensitive_value", "acc-secret-1"),
					testAccCheckEdgeRulesStored("railway_edge_rules.test", 1),
				),
			},
			{
				Config: testAccEdgeRulesConfig(name, "acc-secret-2", false),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction("railway_edge_rules.test", plancheck.ResourceActionUpdate)},
				},
				Check: resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.0.conditions.0.sensitive_value", "acc-secret-2"),
			},
			{
				ResourceName:      "railway_edge_rules.test",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: testAccEdgeRulesConfig(name, "acc-secret-2", true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_edge_rules.test", "rules.#", "4"),
					testAccCheckEdgeRulesStored("railway_edge_rules.test", 4),
				),
			},
			// The same configuration plans clean after Railway's round trip.
			{Config: testAccEdgeRulesConfig(name, "acc-secret-2", true), PlanOnly: true},
			// Removing the rules resource alone clears the ruleset on Railway.
			{
				Config: testAccEdgeRulesServiceOnly(name),
				Check:  testAccCheckEdgeRulesCleared("railway_service.edge"),
			},
		},
	})
}

func testAccEdgeRulesServiceOnly(name string) string {
	envBlock, envRef := testAccServiceEnvironment(name)
	return fmt.Sprintf(`
%s
resource "railway_service" "edge" {
  name           = %q
  project_id     = %q
  environment_id = %s
}

resource "railway_service_domain" "edge" {
  service_id     = railway_service.edge.id
  environment_id = railway_service.edge.environment_id
}
`, envBlock, name, testAccProjectId, envRef)
}

func testAccEdgeRulesConfig(name, secret string, more bool) string {
	extra := ""
	if more {
		extra = `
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
    },`
	}
	return testAccEdgeRulesServiceOnly(name) + fmt.Sprintf(`
resource "railway_edge_rules" "test" {
  service_id     = railway_service.edge.id
  environment_id = railway_service.edge.environment_id

  # Railway refuses Edge Rules on a service without a domain.
  depends_on = [railway_service_domain.edge]

  rules = [%s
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
`, extra, secret)
}

// testAccCheckEdgeRulesStored reads the ruleset straight from Railway.
func testAccCheckEdgeRulesStored(resourceName string, want int) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[resourceName]
		if !ok {
			return fmt.Errorf("resource not found in state: %s", resourceName)
		}
		resp, err := getServiceEdgeRules(context.Background(), testAccNewClient(), rs.Primary.Attributes["service_id"], rs.Primary.Attributes["environment_id"])
		if err != nil {
			return err
		}
		if resp.ServiceInstance.EdgeConfig == nil {
			return fmt.Errorf("service has no edge config on Railway")
		}
		rules, err := decodeEdgeRuleset(resp.ServiceInstance.EdgeConfig.EdgeRules)
		if err != nil {
			return err
		}
		if len(rules) != want {
			return fmt.Errorf("Railway has %d edge rules, want %d", len(rules), want)
		}
		return nil
	}
}

func testAccCheckEdgeRulesCleared(serviceResource string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[serviceResource]
		if !ok {
			return fmt.Errorf("resource not found in state: %s", serviceResource)
		}
		resp, err := getServiceEdgeRules(context.Background(), testAccNewClient(), rs.Primary.ID, rs.Primary.Attributes["environment_id"])
		if err != nil {
			return err
		}
		if cfg := resp.ServiceInstance.EdgeConfig; cfg != nil {
			if rules, _ := decodeEdgeRuleset(cfg.EdgeRules); len(rules) > 0 {
				return fmt.Errorf("Railway still has %d edge rules after the resource was destroyed", len(rules))
			}
		}
		return nil
	}
}
