package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Railway gives every environment one private network, named "railway", and
// no longer lets the API create or delete one. The resource adopts it.
const testAccRailwayNetworkName = "railway"

func TestAccPrivateNetworkResourceDefault(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// Destroy only forgets the network, so it must still be on Railway.
		CheckDestroy: testAccCheckPrivateNetworkStillExists,
		Steps: []resource.TestStep{
			{
				Config: testAccPrivateNetworkResourceConfig(testAccRailwayNetworkName),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("railway_private_network.test", "id"),
					resource.TestCheckResourceAttr("railway_private_network.test", "name", testAccRailwayNetworkName),
					resource.TestCheckResourceAttr("railway_private_network.test", "environment_id", testAccEnvironmentId),
					resource.TestCheckResourceAttr("railway_private_network.test", "project_id", testAccProjectId),
					resource.TestCheckResourceAttrSet("railway_private_network.test", "dns_name"),
					resource.TestCheckResourceAttrSet("railway_private_network.test", "network_id"),
				),
			},
			// Import
			{
				ResourceName: "railway_private_network.test",
				ImportState:  true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					rs, ok := s.RootModule().Resources["railway_private_network.test"]
					if !ok {
						return "", fmt.Errorf("resource not found")
					}
					return testAccEnvironmentId + ":" + rs.Primary.ID, nil
				},
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccPrivateNetworkResource_unknownNameFails(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      testAccPrivateNetworkResourceConfig("acc-no-such-network"),
				ExpectError: regexp.MustCompile(`no\s+private\s+network\s+named\s+"acc-no-such-network"`),
			},
		},
	})
}

func testAccPrivateNetworkResourceConfig(name string) string {
	return fmt.Sprintf(`
resource "railway_private_network" "test" {
  project_id     = "%s"
  environment_id = "%s"
  name           = "%s"
}
`, testAccProjectId, testAccEnvironmentId, name)
}

func TestPrivateNetworkResource_basic(t *testing.T) {
	fixtures := mockFixtures{
		"getPrivateNetworks": `{"data":{"privateNetworks":[{"publicId":"pn-abc","projectId":"00000000-0000-0000-0000-000000000001","environmentId":"00000000-0000-0000-0000-000000000002","name":"test-network","dnsName":"test-network.internal","networkId":42,"tags":[]}]}}`,
	}

	server := newMockGraphQLServer(t, fixtures)
	defer server.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: testUnitProviderConfig(server.URL) + `
resource "railway_private_network" "test" {
  project_id     = "00000000-0000-0000-0000-000000000001"
  environment_id = "00000000-0000-0000-0000-000000000002"
  name           = "test-network"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_private_network.test", "id", "pn-abc"),
					resource.TestCheckResourceAttr("railway_private_network.test", "dns_name", "test-network.internal"),
					resource.TestCheckResourceAttr("railway_private_network.test", "network_id", "42"),
					resource.TestCheckResourceAttr("railway_private_network.test", "name", "test-network"),
				),
			},
		},
	})
}

func TestPrivateNetworkResource_withTags(t *testing.T) {
	fixtures := mockFixtures{
		"getPrivateNetworks": `{"data":{"privateNetworks":[{"publicId":"pn-abc","projectId":"00000000-0000-0000-0000-000000000001","environmentId":"00000000-0000-0000-0000-000000000002","name":"test-network","dnsName":"test-network.internal","networkId":42,"tags":["tag1","tag2"]}]}}`,
	}

	server := newMockGraphQLServer(t, fixtures)
	defer server.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: testUnitProviderConfig(server.URL) + `
resource "railway_private_network" "test" {
  project_id     = "00000000-0000-0000-0000-000000000001"
  environment_id = "00000000-0000-0000-0000-000000000002"
  name           = "test-network"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_private_network.test", "id", "pn-abc"),
					resource.TestCheckResourceAttr("railway_private_network.test", "dns_name", "test-network.internal"),
					resource.TestCheckResourceAttr("railway_private_network.test", "network_id", "42"),
					resource.TestCheckResourceAttr("railway_private_network.test", "name", "test-network"),
					resource.TestCheckResourceAttr("railway_private_network.test", "tags.#", "2"),
					resource.TestCheckResourceAttr("railway_private_network.test", "tags.0", "tag1"),
					resource.TestCheckResourceAttr("railway_private_network.test", "tags.1", "tag2"),
				),
			},
		},
	})
}

func TestPrivateNetworkResource_disappears(t *testing.T) {
	srv, disappear := newDisappearsMockServer(t, mockFixtures{
		"getPrivateNetworks": `{"data":{"privateNetworks":[{"publicId":"pn-dis","projectId":"00000000-0000-0000-0000-000000000001","environmentId":"00000000-0000-0000-0000-000000000002","name":"test-network","dnsName":"test-network.internal","networkId":42,"tags":[]}]}}`,
	}, "getPrivateNetworks")
	defer srv.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: testUnitProviderConfig(srv.URL) + `
resource "railway_private_network" "test" {
  project_id     = "00000000-0000-0000-0000-000000000001"
  environment_id = "00000000-0000-0000-0000-000000000002"
  name           = "test-network"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("railway_private_network.test", "id", "pn-dis"),
					func(s *terraform.State) error {
						disappear()
						return nil
					},
				),
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestPrivateNetworkResource_import(t *testing.T) {
	fixtures := mockFixtures{
		"getPrivateNetworks": `{"data":{"privateNetworks":[{"publicId":"pn-abc","projectId":"00000000-0000-0000-0000-000000000001","environmentId":"00000000-0000-0000-0000-000000000002","name":"test-network","dnsName":"test-network.internal","networkId":42,"tags":[]}]}}`,
	}

	server := newMockGraphQLServer(t, fixtures)
	defer server.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: testUnitProviderConfig(server.URL) + `
resource "railway_private_network" "test" {
  project_id     = "00000000-0000-0000-0000-000000000001"
  environment_id = "00000000-0000-0000-0000-000000000002"
  name           = "test-network"
}
`,
			},
			{
				ResourceName:      "railway_private_network.test",
				ImportState:       true,
				ImportStateId:     "00000000-0000-0000-0000-000000000002:pn-abc",
				ImportStateVerify: true,
			},
		},
	})
}

func TestPrivateNetworkResource_unknownNameFails(t *testing.T) {
	server := newMockGraphQLServer(t, mockFixtures{
		"getPrivateNetworks": `{"data":{"privateNetworks":[{"publicId":"pn-abc","projectId":"00000000-0000-0000-0000-000000000001","environmentId":"00000000-0000-0000-0000-000000000002","name":"railway","dnsName":"railway","networkId":42,"tags":[]}]}}`,
	})
	defer server.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: testUnitProviderConfig(server.URL) + `
resource "railway_private_network" "test" {
  project_id     = "00000000-0000-0000-0000-000000000001"
  environment_id = "00000000-0000-0000-0000-000000000002"
  name           = "missing"
}
`,
				ExpectError: regexp.MustCompile(`(?s)no\s+private\s+network\s+named\s+"missing".*it\s+has:\s+railway`),
			},
		},
	})
}
