package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

const (
	goneTestProjectId   = "aaaaaaaa-0000-0000-0000-000000000001"
	goneTestWorkspaceId = "11111111-1111-1111-1111-111111111111"
)

// List modes for newProjectGoneMockServer.
const (
	listAbsent  int32 = iota // the workspace lists other projects only
	listPresent              // the workspace still lists the project
	listDenied               // the token cannot list the workspace
)

// newProjectGoneMockServer serves a project that can be made to answer reads
// with "Not Authorized", the way Railway answers for a deleted project, and a
// workspace listing whose answer is chosen by listMode.
func newProjectGoneMockServer(t *testing.T, deleted, listMode, creates *int32) *httptest.Server {
	t.Helper()
	project := `{"id":"` + goneTestProjectId + `","name":"gone-test","description":"","isPublic":false,"prDeploys":false,"workspace":{"id":"` + goneTestWorkspaceId + `"},"environments":{"edges":[{"node":{"id":"env-default","name":"production","projectId":"` + goneTestProjectId + `"}}]}}`
	notAuthorized := `{"errors":[{"message":"Not Authorized","path":["project"]}],"data":null}`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mockGraphqlRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("mock server: %s", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.OperationName {
		case "createProject":
			atomic.AddInt32(creates, 1)
			atomic.StoreInt32(deleted, 0)
			_, _ = fmt.Fprint(w, `{"data":{"projectCreate":`+project+`}}`)
		case "getProject":
			if atomic.LoadInt32(deleted) == 1 {
				_, _ = fmt.Fprint(w, notAuthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"data":{"project":`+project+`}}`)
		case "listWorkspaceProjects":
			switch atomic.LoadInt32(listMode) {
			case listDenied:
				_, _ = fmt.Fprint(w, `{"errors":[{"message":"Not Authorized","path":["projects"]}],"data":null}`)
			case listPresent:
				_, _ = fmt.Fprint(w, `{"data":{"projects":{"edges":[{"node":{"id":"other"}},{"node":{"id":"`+goneTestProjectId+`"}}],"pageInfo":{"hasNextPage":false,"endCursor":"c1"}}}}`)
			default:
				_, _ = fmt.Fprint(w, `{"data":{"projects":{"edges":[{"node":{"id":"other"}}],"pageInfo":{"hasNextPage":false,"endCursor":"c1"}}}}`)
			}
		case "deleteProject":
			_, _ = fmt.Fprint(w, `{"data":{"projectDelete":true}}`)
		default:
			t.Errorf("mock server: unexpected operation %q", req.OperationName)
		}
	}))
}

const goneTestConfig = `
resource "railway_project" "test" {
  name = "gone-test"
}
`

// TestProjectResource_notAuthorizedAfterDeleteIsGone proves that when Railway
// answers a deleted project with "Not Authorized" and the workspace no longer
// lists it, refresh removes it from state and the next apply recreates it.
func TestProjectResource_notAuthorizedAfterDeleteIsGone(t *testing.T) {
	var deleted, listMode, creates int32
	listMode = listAbsent
	srv := newProjectGoneMockServer(t, &deleted, &listMode, &creates)
	defer srv.Close()

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{Config: testUnitProviderConfig(srv.URL) + goneTestConfig},
			{
				PreConfig: func() { atomic.StoreInt32(&deleted, 1) },
				Config:    testUnitProviderConfig(srv.URL) + goneTestConfig,
				Check: func(_ *terraform.State) error {
					if n := atomic.LoadInt32(&creates); n != 2 {
						return fmt.Errorf("project created %d times, want 2 (recreated after it was gone)", n)
					}
					return nil
				},
			},
		},
	})
}

// TestProjectResource_notAuthorizedIsReportedWhenUnconfirmed proves a "Not
// Authorized" read is reported, not hidden, when the token cannot list the
// workspace or the workspace still lists the project.
func TestProjectResource_notAuthorizedIsReportedWhenUnconfirmed(t *testing.T) {
	for name, mode := range map[string]int32{"listing denied": listDenied, "still listed": listPresent} {
		t.Run(name, func(t *testing.T) {
			var deleted, listMode, creates int32
			srv := newProjectGoneMockServer(t, &deleted, &listMode, &creates)
			defer srv.Close()

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testUnitProtoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{Config: testUnitProviderConfig(srv.URL) + goneTestConfig},
					{
						PreConfig: func() {
							atomic.StoreInt32(&deleted, 1)
							atomic.StoreInt32(&listMode, mode)
						},
						Config:      testUnitProviderConfig(srv.URL) + goneTestConfig,
						ExpectError: regexp.MustCompile(`Unable to read project[\s\S]*Not Authorized`),
					},
					{
						// Let the final destroy run.
						PreConfig: func() { atomic.StoreInt32(&deleted, 0) },
						Config:    testUnitProviderConfig(srv.URL) + goneTestConfig,
					},
				},
			})
			if n := atomic.LoadInt32(&creates); n != 1 {
				t.Errorf("project created %d times, want 1 (never treated as gone)", n)
			}
		})
	}
}

// TestProjectGoneFromWorkspace_pages proves the workspace listing is followed
// across pages before a project is called gone.
func TestProjectGoneFromWorkspace_pages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Variables struct {
				After *string `json:"after"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Variables.After == nil {
			_, _ = fmt.Fprint(w, `{"data":{"projects":{"edges":[{"node":{"id":"a"}}],"pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":{"projects":{"edges":[{"node":{"id":"b"}}],"pageInfo":{"hasNextPage":false,"endCursor":"c2"}}}}`)
	}))
	defer srv.Close()
	client := graphql.NewClient(srv.URL, srv.Client())

	for id, want := range map[string]bool{"a": false, "b": false, "c": true} {
		got, err := projectGoneFromWorkspace(context.Background(), client, "w", id)
		if err != nil || got != want {
			t.Errorf("projectGoneFromWorkspace(%q) = %v, %v; want %v", id, got, err, want)
		}
	}
}

// newLaggingDeleteMockServer serves a project that Railway still returns for
// staleReads reads after its deletion, then answers "Not Authorized" while the
// workspace keeps listing it for staleLists more listings, then drops it.
// staleLists < 0 means the workspace never drops it.
func newLaggingDeleteMockServer(t *testing.T, staleReads, staleLists int32) *httptest.Server {
	t.Helper()
	project := `{"id":"` + goneTestProjectId + `","name":"gone-test","description":"","isPublic":false,"prDeploys":false,"workspace":{"id":"` + goneTestWorkspaceId + `"},"environments":{"edges":[]}}`
	var reads, lists int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req mockGraphqlRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("mock server: %s", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.OperationName {
		case "getProject":
			if atomic.AddInt32(&reads, 1) <= staleReads {
				_, _ = fmt.Fprint(w, `{"data":{"project":`+project+`}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"errors":[{"message":"Not Authorized","path":["project"]}],"data":null}`)
		case "listWorkspaceProjects":
			edges := `{"node":{"id":"other"}}`
			if n := atomic.AddInt32(&lists, 1); staleLists < 0 || n <= staleLists {
				edges += `,{"node":{"id":"` + goneTestProjectId + `"}}`
			}
			_, _ = fmt.Fprint(w, `{"data":{"projects":{"edges":[`+edges+`],"pageInfo":{"hasNextPage":false,"endCursor":"c1"}}}}`)
		default:
			t.Errorf("mock server: unexpected operation %q", req.OperationName)
		}
	}))
}

// TestWaitUntilProjectGone_waitsOutRailwayLag proves the disappears test's
// wait: it keeps polling while Railway still returns the deleted project and
// while the workspace still lists it, and returns once both have caught up.
func TestWaitUntilProjectGone_waitsOutRailwayLag(t *testing.T) {
	server := newLaggingDeleteMockServer(t, 1, 1)
	defer server.Close()
	client := graphql.NewClient(server.URL, server.Client())

	if err := testAccWaitUntilProjectGone(client, goneTestProjectId, goneTestWorkspaceId, 30*time.Second); err != nil {
		t.Fatalf("expected the project to count as gone, got: %s", err)
	}
}

// TestWaitUntilProjectGone_isBounded proves the wait gives up with an
// error when the workspace never stops listing the project.
func TestWaitUntilProjectGone_isBounded(t *testing.T) {
	server := newLaggingDeleteMockServer(t, 0, -1)
	defer server.Close()
	client := graphql.NewClient(server.URL, server.Client())

	start := time.Now()
	err := testAccWaitUntilProjectGone(client, goneTestProjectId, goneTestWorkspaceId, 3*time.Second)
	if err == nil {
		t.Fatal("expected an error while the workspace still lists the project")
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("the wait ran for %s, past its 3s limit", elapsed)
	}
}
