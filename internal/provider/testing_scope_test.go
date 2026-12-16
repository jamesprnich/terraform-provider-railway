package provider

import (
	"context"
	"fmt"
	"log"
	"os"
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

	projectId := os.Getenv("RAILWAY_TEST_PROJECT_ID")
	envId, err := verifyScopedProject(ctx, client, projectId, os.Getenv("RAILWAY_TEST_ENVIRONMENT_ID"))
	if err != nil {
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
