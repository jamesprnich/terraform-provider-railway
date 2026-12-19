package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// =============================================================================
// railway_service acceptance tests (v0.11.0 shape)
//
// Runs against a live Railway API when TF_ACC=1 and RAILWAY_TOKEN are set.
// The shell shape is name + project_id + environment_id + optional volume +
// optional icon — every configuration field (source, cron, build, replicas,
// registry creds, etc.) belongs on railway_service_instance now.
//
// Full pre-v0.11.0 test coverage was removed with the fields; the CHANGELOG
// documents the migration.
// =============================================================================

func TestAccServiceResource_basic(t *testing.T) {
	name := testAccName("svc-" + acctest.RandString(4))

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckServiceDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccServiceResourceConfig_basic(name),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_service.test", "name", name),
					resource.TestCheckResourceAttrSet("railway_service.test", "id"),
					resource.TestCheckResourceAttrSet("railway_service.test", "project_id"),
					resource.TestCheckResourceAttrSet("railway_service.test", "environment_id"),
					// Shell shape — no source_* / cron / regions / registry
					resource.TestCheckNoResourceAttr("railway_service.test", "source_repo"),
					resource.TestCheckNoResourceAttr("railway_service.test", "source_image"),
					resource.TestCheckNoResourceAttr("railway_service.test", "cron_schedule"),
					resource.TestCheckNoResourceAttr("railway_service.test", "regions"),
				),
			},
			// Fork-scoped services must be imported as `<service_id>:<environment_id>`.
			// A bare service id would leave environment_id null in state, and the
			// plan following the import would see the fork env_id in HCL as a
			// change requiring replace — silently destroying and recreating the
			// service we just imported. ImportState rejects the bare form under
			// strict env-scoping (provider default) for exactly that reason.
			{
				ResourceName:      "railway_service.test",
				ImportState:       true,
				ImportStateIdFunc: testAccServiceImportStateIdFunc("railway_service.test"),
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccServiceResource_renameAndIcon(t *testing.T) {
	testAccSkipIfProjectScoped(t, "renaming a service uses serviceUpdate, which changes it in every environment; a project token is Not Authorized")
	name := testAccName("svc-" + acctest.RandString(4))
	renamed := name + "-r"

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckServiceDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccServiceResourceConfig_basic(name),
				Check:  resource.TestCheckResourceAttr("railway_service.test", "name", name),
			},
			{
				Config: testAccServiceResourceConfig_withIcon(renamed, "🐹"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_service.test", "name", renamed),
					resource.TestCheckResourceAttr("railway_service.test", "icon", "🐹"),
				),
			},
		},
	})
}

func TestAccServiceResource_withInlineVolume(t *testing.T) {
	testAccSkipIfProjectScoped(t, "it creates a volume, and a project token cannot delete volumes (volumeDelete is Not Authorized), so the volume would be left in provider-tests")
	name := testAccName("svc-" + acctest.RandString(4))

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckServiceDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccServiceResourceConfig_withVolume(name),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_service.test", "name", name),
					resource.TestCheckResourceAttrSet("railway_service.test", "volume.id"),
					resource.TestCheckResourceAttr("railway_service.test", "volume.name", "data"),
					resource.TestCheckResourceAttr("railway_service.test", "volume.mount_path", "/data"),
				),
			},
		},
	})
}

func TestAccServiceResource_disappears(t *testing.T) {
	name := testAccName("svc-" + acctest.RandString(4))

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckServiceDestroy,
		Steps: []resource.TestStep{
			{
				Config: testAccServiceResourceConfig_basic(name),
				Check: resource.ComposeAggregateTestCheckFunc(
					testAccCheckServiceDisappears("railway_service.test"),
				),
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

// -----------------------------------------------------------------------------
// HCL config builders — each creates a fork env off the fixture env, then
// a service scoped to that fork. This is the v0.11.0 strict-mode pattern.
// -----------------------------------------------------------------------------

// testAccServiceEnvironment returns the HCL for the environment a test
// service is scoped to, and the expression that references it. Normally a
// fresh fork of the fixture environment; on a project token, which cannot
// create environments, the fixture environment itself.
func testAccServiceEnvironment(name string) (block, ref string) {
	if testAccProjectScoped {
		return "", fmt.Sprintf("%q", testAccEnvironmentId)
	}
	return fmt.Sprintf(`resource "railway_environment" "test" {
  name                  = "%s-env"
  project_id            = "%s"
  source_environment_id = "%s"
}

`, name, testAccProjectId, testAccEnvironmentId), "railway_environment.test.id"
}

func testAccServiceResourceConfig_basic(name string) string {
	envBlock, envRef := testAccServiceEnvironment(name)
	return fmt.Sprintf(`
%sresource "railway_service" "test" {
  name           = "%s"
  project_id     = "%s"
  environment_id = %s
}
`, envBlock, name, testAccProjectId, envRef)
}

func testAccServiceResourceConfig_withIcon(name, icon string) string {
	envBlock, envRef := testAccServiceEnvironment(name)
	return fmt.Sprintf(`
%sresource "railway_service" "test" {
  name           = "%s"
  project_id     = "%s"
  environment_id = %s
  icon           = "%s"
}
`, envBlock, name, testAccProjectId, envRef, icon)
}

func testAccServiceResourceConfig_withVolume(name string) string {
	envBlock, envRef := testAccServiceEnvironment(name)
	return fmt.Sprintf(`
%sresource "railway_service" "test" {
  name           = "%s"
  project_id     = "%s"
  environment_id = %s

  volume = {
    name       = "data"
    mount_path = "/data"
  }
}
`, envBlock, name, testAccProjectId, envRef)
}

// testAccServiceImportStateIdFunc returns an import-id function that produces
// `<service_id>:<environment_id>` from the resource's current state. Fork-scoped
// services must be imported this way; see ImportState in resource_service.go
// for why the bare id form is rejected under strict env-scoping.
func testAccServiceImportStateIdFunc(resourceName string) resource.ImportStateIdFunc {
	return func(state *terraform.State) (string, error) {
		rs, ok := state.RootModule().Resources[resourceName]
		if !ok {
			return "", fmt.Errorf("resource %s not found in state", resourceName)
		}
		id := rs.Primary.Attributes["id"]
		envId := rs.Primary.Attributes["environment_id"]
		if id == "" || envId == "" {
			return "", fmt.Errorf("resource %s missing id or environment_id in state (id=%q, environment_id=%q)", resourceName, id, envId)
		}
		return id + ":" + envId, nil
	}
}
