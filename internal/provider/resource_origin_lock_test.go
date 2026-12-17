package provider

import (
	"context"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccOriginLock_removeRailwayDomain runs Iora's origin lock end to end on
// a service of its own: a Railway (*.up.railway.app) domain, a custom domain
// and the origin-lock Edge Rule, then the Railway domain removed while the
// custom domain and the rule stay. It proves, on Railway, that:
//   - removing railway_service_domain deletes only the Railway domain;
//   - the custom domain stays attached to the service;
//   - the Edge Rules stay in force, because the custom domain is still
//     routed through Railway's edge.
//
// It cannot prove that the custom domain serves traffic: Railway's edge only
// serves a custom domain once its DNS is verified, which needs a zone the
// test controls. See docs/guides/origin-lock.md.
func TestAccOriginLock_removeRailwayDomain(t *testing.T) {
	name := "tf-acc-lock-" + acctest.RandString(6)
	domain := testAccCustomDomainLabel() + ".example.com"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: resource.ComposeAggregateTestCheckFunc(
			testAccCheckServiceDestroy,
			testAccCheckCustomDomainDestroy,
		),
		Steps: []resource.TestStep{
			{
				Config: testAccOriginLockConfig(name, domain, true),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("railway_service_domain.lock", "domain"),
					resource.TestCheckResourceAttr("railway_custom_domain.lock", "domain", domain),
					testAccCheckEdgeRulesStored("railway_edge_rules.lock", 1),
				),
			},
			{
				Config: testAccOriginLockConfig(name, domain, false),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("railway_service_domain.lock", plancheck.ResourceActionDestroy),
						plancheck.ExpectResourceAction("railway_custom_domain.lock", plancheck.ResourceActionNoop),
						plancheck.ExpectResourceAction("railway_edge_rules.lock", plancheck.ResourceActionNoop),
					},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					testAccCheckOnlyCustomDomain("railway_service.lock", domain),
					testAccCheckEdgeRulesStored("railway_edge_rules.lock", 1),
				),
			},
			// Nothing drifts once the Railway domain is gone.
			{Config: testAccOriginLockConfig(name, domain, false), PlanOnly: true},
		},
	})
}

// testAccCheckOnlyCustomDomain reads the service's domains from Railway: no
// Railway domain, and the custom domain still attached.
func testAccCheckOnlyCustomDomain(serviceResource, domain string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[serviceResource]
		if !ok {
			return fmt.Errorf("resource not found in state: %s", serviceResource)
		}
		ctx, client := context.Background(), testAccNewClient()
		envId, svcId := rs.Primary.Attributes["environment_id"], rs.Primary.ID
		sd, err := listServiceDomains(ctx, client, envId, svcId, testAccProjectId)
		if err != nil {
			return err
		}
		if n := len(sd.Domains.ServiceDomains); n != 0 {
			return fmt.Errorf("service still has %d Railway domain(s)", n)
		}
		cd, err := listCustomDomains(ctx, client, envId, svcId, testAccProjectId)
		if err != nil {
			return err
		}
		for _, d := range cd.Domains.CustomDomains {
			if d.Domain == domain {
				return nil
			}
		}
		return fmt.Errorf("custom domain %s is no longer attached to the service", domain)
	}
}

func testAccOriginLockConfig(name, domain string, railwayDomain bool) string {
	envBlock, envRef := testAccServiceEnvironment(name)
	sd, dependsOn := "", "railway_custom_domain.lock"
	if railwayDomain {
		sd = `
resource "railway_service_domain" "lock" {
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
}
`
		dependsOn += ", railway_service_domain.lock"
	}
	return fmt.Sprintf(`
%s
resource "railway_service" "lock" {
  name           = %q
  project_id     = %q
  environment_id = %s
}
%s
resource "railway_custom_domain" "lock" {
  domain         = %q
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
}

resource "railway_edge_rules" "lock" {
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
  depends_on     = [%s]

  rules = [{
    description = "Origin lock"
    priority    = 10
    match       = "none"
    conditions = [{
      attribute       = "header"
      header_name     = "x-origin-lock"
      operator        = "eq"
      sensitive_value = "acc-origin-lock"
    }]
    action = "block"
  }]
}
`, envBlock, name, testAccProjectId, envRef, sd, domain, dependsOn)
}
