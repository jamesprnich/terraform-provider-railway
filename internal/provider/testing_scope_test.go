package provider

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
)

// =============================================================================
// Project-scoped acceptance mode.
//
// The original harness (TestMain in provider_test.go) creates a throwaway
// project per run, which needs an account or workspace token. A Railway
// PROJECT token cannot create projects, and the operator's rule for this
// repo is that a project token's tests stay inside the one project it was
// issued for. So when RAILWAY_TEST_PROJECT_ID is set the harness:
//
//   - refuses to run unless the token's own project is that id AND the
//     project is named testAccScopedProjectName (provider-tests);
//   - creates its fixture service inside that project, and deletes it at
//     the end of the run (each test still deletes what it creates);
//   - skips, with a stated reason, every test that would create, change or
//     delete a whole project or touch anything outside it.
// =============================================================================

// testAccScopedProjectName is the only project a project-scoped run may touch.
const testAccScopedProjectName = "provider-tests"

// testAccProjectScoped is true when acceptance tests run on a project token.
var testAccProjectScoped = os.Getenv("RAILWAY_TEST_PROJECT_ID") != ""

// testAccSkipIfProjectScoped skips a test that cannot run inside one
// existing project. reason says what the test needs that the scope forbids.
func testAccSkipIfProjectScoped(t *testing.T, reason string) {
	t.Helper()
	if testAccProjectScoped {
		t.Skipf("skipped in project-scoped mode (RAILWAY_TEST_PROJECT_ID set): %s", reason)
	}
}

type scopedTokenInfo struct {
	ProjectToken struct {
		ProjectId     string `json:"projectId"`
		EnvironmentId string `json:"environmentId"`
	} `json:"projectToken"`
	Project struct {
		Name string `json:"name"`
	} `json:"project"`
}

// verifyScopedProject asks Railway which project the token belongs to, and
// fails unless it is the expected id and is named provider-tests.
func verifyScopedProject(ctx context.Context, client graphql.Client, projectId, environmentId string) (string, error) {
	var info scopedTokenInfo
	err := client.MakeRequest(ctx, &graphql.Request{
		OpName: "testScopedTokenInfo",
		Query: `query testScopedTokenInfo($id: String!) {
  projectToken { projectId environmentId }
  project(id: $id) { name }
}`,
		Variables: map[string]string{"id": projectId},
	}, &graphql.Response{Data: &info})
	if err != nil {
		return "", fmt.Errorf("reading the token's project: %w", err)
	}
	if info.ProjectToken.ProjectId != projectId {
		return "", fmt.Errorf("the token belongs to project %q, not RAILWAY_TEST_PROJECT_ID %q", info.ProjectToken.ProjectId, projectId)
	}
	if info.Project.Name != testAccScopedProjectName {
		return "", fmt.Errorf("project %s is named %q, not %q", projectId, info.Project.Name, testAccScopedProjectName)
	}
	if environmentId != "" && info.ProjectToken.EnvironmentId != environmentId {
		return "", fmt.Errorf("the token is for environment %q, not RAILWAY_TEST_ENVIRONMENT_ID %q", info.ProjectToken.EnvironmentId, environmentId)
	}
	return info.ProjectToken.EnvironmentId, nil
}

// runProjectScoped is TestMain's body in project-scoped mode.
func runProjectScoped(m *testing.M) int {
	ctx := context.Background()
	client := testAccNewClient()
	// Railway's clock and ours may differ a little; the margin is small so a
	// run that started a while before this one keeps its services.
	runStart := time.Now().Add(-30 * time.Second)

	projectId := os.Getenv("RAILWAY_TEST_PROJECT_ID")
	envId, err := verifyScopedProject(ctx, client, projectId, os.Getenv("RAILWAY_TEST_ENVIRONMENT_ID"))
	if err != nil {
		log.Printf("TestMain: REFUSING to run acceptance tests: %s", err)
		return 1
	}

	if err := allowScopedNonForkEnvironment(ctx, client, projectId, envId); err != nil {
		log.Printf("TestMain: REFUSING to run acceptance tests: %s", err)
		return 1
	}

	testAccProjectId = projectId
	testAccProjectName = testAccScopedProjectName
	testAccEnvironmentId = envId
	testAccEnvironmentName = "production"
	envResp, err := getEnvironment(ctx, client, envId)
	if err == nil {
		testAccEnvironmentName = envResp.Environment.Name
	}

	// The fixture service gets a unique name so a crashed run's leftover is
	// recognisable; it is deleted below whatever the tests' outcome.
	serviceName := fmt.Sprintf("%s-%d", testAccServiceName, time.Now().Unix())
	testAccServiceName = serviceName
	serviceResp, err := createService(ctx, client, ServiceCreateInput{
		Name:      &serviceName,
		ProjectId: testAccProjectId,
	})
	if err != nil {
		log.Printf("TestMain: failed to create fixture service: %s", err)
		return 1
	}
	testAccServiceId = serviceResp.ServiceCreate.Id
	defer func() {
		// Printed to stderr directly: the plugin SDK redirects the log
		// package during tests, which hid a failed cleanup in the first run.
		// A project token can only delete a service within its environment.
		if _, err := deleteService(ctx, client, testAccServiceId, &envId); err != nil && !isNotFound(err) {
			fmt.Fprintf(os.Stderr, "TestMain: WARNING: failed to delete fixture service %s (%s): %s\n", serviceName, testAccServiceId, err)
		} else {
			fmt.Fprintf(os.Stderr, "TestMain: deleted fixture service %s (%s)\n", serviceName, testAccServiceId)
		}
		sweepScopedProject(ctx, client, projectId, envId, runStart)
	}()

	image := "nginx:1.27-alpine"
	_, err = updateServiceInstanceInEnvironment(ctx, client, testAccEnvironmentId, testAccServiceId, ServiceInstanceUpdateInput{
		Source: &ServiceSourceInput{Image: &image},
	})
	if err != nil {
		log.Printf("TestMain: failed to attach image to fixture service: %s", err)
		return 1
	}
	err = retry.RetryContext(ctx, 60*time.Second, func() *retry.RetryError {
		if _, err := getServiceInstance(ctx, client, testAccEnvironmentId, testAccServiceId); err != nil {
			return retry.RetryableError(err)
		}
		return nil
	})
	if err != nil {
		log.Printf("TestMain: timed out waiting for fixture service instance: %s", err)
		return 1
	}

	log.Printf("TestMain: project-scoped fixtures ready: project=%s env=%s service=%s",
		testAccProjectId, testAccEnvironmentId, testAccServiceId)
	return m.Run()
}

// allowScopedNonForkEnvironment lets strict env-scoping accept the test
// project's own environment, which is not a fork. Strict mode refuses a
// non-fork target because Railway then creates the service in every non-fork
// environment of the project. That cannot leak here only if the project has
// no other non-fork environment, so the harness refuses to run otherwise.
// Every other strict check stays on, and any other project is still refused.
func allowScopedNonForkEnvironment(ctx context.Context, client graphql.Client, projectId, envId string) error {
	resp, err := getEnvironments(ctx, client, projectId)
	if err != nil {
		return fmt.Errorf("listing %s's environments: %w", testAccScopedProjectName, err)
	}
	found := false
	for _, edge := range resp.Environments.Edges {
		if edge.Node.Id == envId {
			found = true
			continue
		}
		if edge.Node.SourceEnvironment.Id == "" {
			return fmt.Errorf("%s has another non-fork environment %q (%s): a service created in %s would also appear there",
				testAccScopedProjectName, edge.Node.Name, edge.Node.Id, envId)
		}
	}
	if !found {
		return fmt.Errorf("environment %s is not in project %s", envId, projectId)
	}
	testOnlyNonForkEnvAllowedHook = func(p, e string) bool {
		return p == projectId && e == envId
	}
	return nil
}

// testAccScopedNamePrefixes are the name prefixes of services the tests
// create. The sweep deletes only services named this way.
var testAccScopedNamePrefixes = []string{"tf-acc-", "acc-test-service-"}

type scopedProjectContents struct {
	Project struct {
		Services struct {
			Edges []struct {
				Node struct {
					Id        string    `json:"id"`
					Name      string    `json:"name"`
					CreatedAt time.Time `json:"createdAt"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"services"`
		Volumes struct {
			Edges []struct {
				Node struct {
					Id   string `json:"id"`
					Name string `json:"name"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"volumes"`
	} `json:"project"`
}

// sweepScopedProject runs after every project-scoped run. Each test deletes
// what it creates, but the provider's Delete methods treat some Railway
// errors as "already gone", so a failed delete can pass unnoticed. The sweep
// deletes any test-named service this run created that is still in
// provider-tests, and names every volume left there: a project token cannot
// delete volumes, so those need an account token. A test-named service older
// than this run may belong to a run still going, so it is only named.
func sweepScopedProject(ctx context.Context, client graphql.Client, projectId, envId string, runStart time.Time) {
	var contents scopedProjectContents
	err := client.MakeRequest(ctx, &graphql.Request{
		OpName: "testScopedProjectContents",
		Query: `query testScopedProjectContents($id: String!) {
  project(id: $id) {
    services { edges { node { id name createdAt } } }
    volumes { edges { node { id name } } }
  }
}`,
		Variables: map[string]string{"id": projectId},
	}, &graphql.Response{Data: &contents})
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: WARNING: could not list %s's contents to sweep it: %s\n", testAccScopedProjectName, err)
		return
	}
	for _, edge := range contents.Project.Services.Edges {
		name := edge.Node.Name
		ours := false
		for _, prefix := range testAccScopedNamePrefixes {
			ours = ours || strings.HasPrefix(name, prefix)
		}
		if !ours {
			fmt.Fprintf(os.Stderr, "TestMain: WARNING: %s has a service the tests did not name, left alone: %s (%s)\n", testAccScopedProjectName, name, edge.Node.Id)
			continue
		}
		if edge.Node.CreatedAt.Before(runStart) {
			fmt.Fprintf(os.Stderr, "TestMain: WARNING: %s has a test service from before this run, left alone in case another run owns it: %s (%s, created %s)\n",
				testAccScopedProjectName, name, edge.Node.Id, edge.Node.CreatedAt.Format(time.RFC3339))
			continue
		}
		if _, err := deleteService(ctx, client, edge.Node.Id, &envId); err != nil {
			fmt.Fprintf(os.Stderr, "TestMain: WARNING: leftover test service %s (%s) could not be deleted: %s\n", name, edge.Node.Id, err)
		} else {
			fmt.Fprintf(os.Stderr, "TestMain: deleted leftover test service %s (%s)\n", name, edge.Node.Id)
		}
	}
	for _, edge := range contents.Project.Volumes.Edges {
		fmt.Fprintf(os.Stderr, "TestMain: WARNING: volume left in %s, needs an account token to delete: %s (%s)\n", testAccScopedProjectName, edge.Node.Name, edge.Node.Id)
	}
}
