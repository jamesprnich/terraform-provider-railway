package provider

// Hooks that only the acceptance-test harness sets. Each is nil in every
// build of the provider, and only code inside this package can set it.

// testOnlyNonForkEnvAllowed lets the project-scoped acceptance harness use
// its one test project's non-fork environment under strict env-scoping. It
// is nil in every build of the provider: only test code sets it, and the
// harness sets it only after proving the project is the test project and
// that it has no other non-fork environment for a service to leak into.
var testOnlyNonForkEnvAllowedHook func(projectId, environmentId string) bool

func testOnlyNonForkEnvAllowed(projectId, environmentId string) bool {
	return testOnlyNonForkEnvAllowedHook != nil && testOnlyNonForkEnvAllowedHook(projectId, environmentId)
}
