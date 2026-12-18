package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Khan/genqlient/graphql"
)

// TestAllowScopedNonForkEnvironment checks the project-scoped harness's one
// exception to strict env-scoping: it covers exactly the test project's own
// environment, and the harness refuses to run when a service created there
// could leak into another non-fork environment.
func TestAllowScopedNonForkEnvironment(t *testing.T) {
	const project = "10000000-0000-0000-0000-000000000001"
	const env = "20000000-0000-0000-0000-000000000001"

	type envRow struct{ id, name, source string }
	serve := func(rows []envRow) graphql.Client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req mockGraphqlRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.OperationName != "getEnvironments" {
				t.Errorf("unexpected operation %q", req.OperationName)
			}
			var edges []string
			for _, row := range rows {
				src := "null"
				if row.source != "" {
					src = fmt.Sprintf(`{"id":%q}`, row.source)
				}
				edges = append(edges, fmt.Sprintf(`{"node":{"id":%q,"name":%q,"projectId":%q,"isEphemeral":false,"sourceEnvironment":%s}}`,
					row.id, row.name, project, src))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":{"environments":{"edges":[%s]}}}`, strings.Join(edges, ","))
		}))
		t.Cleanup(srv.Close)
		return graphql.NewClient(srv.URL, srv.Client())
	}
	t.Cleanup(func() { testOnlyNonForkEnvAllowedHook = nil })

	cases := []struct {
		name    string
		rows    []envRow
		wantErr string
	}{
		{name: "only environment", rows: []envRow{{env, "production", ""}}},
		{name: "forks alongside are fine", rows: []envRow{{env, "production", ""}, {"30000000-0000-0000-0000-000000000001", "pr-1", env}}},
		{name: "another non-fork environment", rows: []envRow{{env, "production", ""}, {"30000000-0000-0000-0000-000000000002", "staging", ""}}, wantErr: `another non-fork environment "staging"`},
		{name: "environment not in project", rows: []envRow{{"30000000-0000-0000-0000-000000000003", "pr-2", "30000000-0000-0000-0000-000000000004"}}, wantErr: "is not in project"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			testOnlyNonForkEnvAllowedHook = nil
			err := allowScopedNonForkEnvironment(context.Background(), serve(tc.rows), project, env)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got error %v, want one containing %q", err, tc.wantErr)
				}
				if testOnlyNonForkEnvAllowed(project, env) {
					t.Fatal("a refused harness must not allow the environment")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %s", err)
			}
			if !testOnlyNonForkEnvAllowed(project, env) {
				t.Error("the test project's own environment should be allowed")
			}
			if testOnlyNonForkEnvAllowed("10000000-0000-0000-0000-000000000009", env) {
				t.Error("another project must still be refused")
			}
			if testOnlyNonForkEnvAllowed(project, "20000000-0000-0000-0000-000000000009") {
				t.Error("another environment must still be refused")
			}
		})
	}

	testOnlyNonForkEnvAllowedHook = nil
	if testOnlyNonForkEnvAllowed(project, env) {
		t.Error("with no harness the exception must be off")
	}
}
