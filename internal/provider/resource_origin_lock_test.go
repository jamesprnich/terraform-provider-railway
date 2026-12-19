package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccOriginLock_removeRailwayDomain runs an origin lock end to end on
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
	name := testAccName("lock-" + acctest.RandString(4))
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

// TestAccOriginLock_httpRequests deploys a small HTTP service with a Railway
// domain, applies the origin-lock rules from docs/guides/origin-lock.md and
// sends real requests to Railway's edge. A request without the header, with
// an empty header or with a wrong value must be refused with 403; the secret
// must be answered with 200.
//
// It guards against the single "block unless the header equals the secret"
// rule (match = "none"), which Railway skips when the request has no such
// header, so requests without the header reached the service.
func TestAccOriginLock_httpRequests(t *testing.T) {
	name := testAccName("lockhttp-" + acctest.RandString(4))
	secret := acctest.RandString(32)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckServiceDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccOriginLockHTTPConfig(name, secret),
				Check: resource.ComposeAggregateTestCheckFunc(
					testAccCheckEdgeRulesStored("railway_edge_rules.lock", 2),
					testAccCheckOriginLockHTTP("railway_service_domain.lock", secret),
				),
			},
		},
	})
}

// testAccCheckOriginLockHTTP waits until the deploy answers and the rules are
// in force (the secret gets 200 and a wrong value gets 403), then checks that
// requests without the header and with an empty header are refused.
func testAccCheckOriginLockHTTP(domainResource, secret string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[domainResource]
		if !ok {
			return fmt.Errorf("resource not found in state: %s", domainResource)
		}
		url := "https://" + rs.Primary.Attributes["domain"] + "/"
		client := &http.Client{Timeout: 15 * time.Second}

		type probe struct {
			what   string
			header []string // nil: no header at all
			want   int
		}
		get := func(p probe) (int, error) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
			if err != nil {
				return 0, err
			}
			if p.header != nil {
				req.Header["X-Origin-Lock"] = p.header
			}
			resp, err := client.Do(req)
			if err != nil {
				return 0, err
			}
			_ = resp.Body.Close()
			return resp.StatusCode, nil
		}
		correct := probe{"the secret", []string{secret}, http.StatusOK}
		wrong := probe{"a wrong value", []string{"wrong-" + secret[:8]}, http.StatusForbidden}

		// Railway deploys the image and applies the rules asynchronously.
		deadline := time.Now().Add(8 * time.Minute)
		for {
			c, errC := get(correct)
			w, errW := get(wrong)
			if errC == nil && errW == nil && c == correct.want && w == wrong.want {
				break
			}
			if time.Now().After(deadline) {
				if err := errors.Join(errC, errW); err != nil {
					return fmt.Errorf("origin lock not in force after 8 minutes: the secret got %d, a wrong value got %d: %w", c, w, err)
				}
				return fmt.Errorf("origin lock not in force after 8 minutes: the secret got %d, a wrong value got %d", c, w)
			}
			time.Sleep(15 * time.Second)
		}

		for _, p := range []probe{
			{"no header", nil, http.StatusForbidden},
			{"an empty header", []string{""}, http.StatusForbidden},
			wrong,
			correct,
		} {
			got, err := get(p)
			if err != nil {
				return fmt.Errorf("request with %s: %w", p.what, err)
			}
			if got != p.want {
				return fmt.Errorf("request with %s: got HTTP %d, want %d", p.what, got, p.want)
			}
		}
		return nil
	}
}

// testAccOriginLockHTTPConfig is the documented origin lock on a deployed
// service: allow the secret, then block every path.
func testAccOriginLockHTTPConfig(name, secret string) string {
	envBlock, envRef := testAccServiceEnvironment(name)
	return fmt.Sprintf(`
%s
resource "railway_service" "lock" {
  name           = %q
  project_id     = %q
  environment_id = %s
}

resource "railway_service_instance" "lock" {
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
  source_image   = "nginx:1.27-alpine"
}

# nginx listens on port 80: route Railway's edge there.
resource "railway_variable" "port" {
  name           = "PORT"
  value          = "80"
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
}

resource "railway_service_domain" "lock" {
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
  depends_on     = [railway_service_instance.lock, railway_variable.port]
}

resource "railway_edge_rules" "lock" {
  service_id     = railway_service.lock.id
  environment_id = railway_service.lock.environment_id
  depends_on     = [railway_service_domain.lock]

  rules = [
    {
      description = "Allow requests from the CDN"
      priority    = 1
      conditions = [{
        attribute       = "header"
        header_name     = "x-origin-lock"
        operator        = "eq"
        sensitive_value = %q
      }]
      action = "allow"
    },
    {
      description = "Block everything else"
      priority    = 2
      conditions  = [{ attribute = "path", operator = "matches", value = "*" }]
      action      = "block"
    },
  ]
}
`, envBlock, name, testAccProjectId, envRef, secret)
}
