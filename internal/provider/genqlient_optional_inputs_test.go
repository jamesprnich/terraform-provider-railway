package provider

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2"
	gqlast "github.com/vektah/gqlparser/v2/ast"
)

// TestGeneratedInputs_optionalFieldsAreOmittable guards a class of bug that
// a schema refresh introduces silently: Railway adds a new OPTIONAL field to
// an input type the provider already sends (it did this with
// ServiceCreateInput.kind, ServiceInstanceUpdateInput.healthcheckType and
// others between July and December 2026). genqlient generates a plain value
// field for it, with no omitempty, so every request then sends the zero
// value ("" for an enum, 0, false) and Railway either rejects the request or
// silently applies the zero value.
//
// Every nullable input field must therefore be generated as a pointer with
// omitempty (annotate it in the operation's .graphql file:
// `# @genqlient(for: "Input.field", omitempty: true, pointer: true)`), or be
// listed in intentionalNonOmittable with the reason.
func TestGeneratedInputs_optionalFieldsAreOmittable(t *testing.T) {
	t.Parallel()

	// Fields deliberately sent on every request. Each one predates the guard
	// and is relied on by resource code; see the cited reason.
	intentionalNonOmittable := map[string]string{
		// Sent as JSON null to clear a cron schedule (pointer, no omitempty).
		"ServiceInstanceUpdateInput.cronSchedule": "null clears the schedule",
		// The provider always sends the configured (or empty) path.
		"ServiceInstanceUpdateInput.dockerfilePath":    "always managed by railway_service_instance",
		"ServiceInstanceUpdateInput.ipv6EgressEnabled": "always managed by railway_service_instance",
		"VariableUpsertInput.serviceId":                "null means a shared variable",
		"VariableDeleteInput.serviceId":                "null means a shared variable",
		"VariableCollectionUpsertInput.serviceId":      "null means shared variables",
		"ProjectCreateInput.workspaceId":               "null means the token's default workspace",
		"ProjectCreateInput.runtime":                   "pointer, nil sends null which Railway treats as default",
		// Sent on every request since before v0.12.0. Each is set explicitly
		// by resource code; whether each should be omittable is a follow-up
		// audit rather than part of the schema refresh.
		"EnvironmentCreateInput.applyChangesInBackground": "pre-v0.12.0, set explicitly by resource code",
		"EnvironmentCreateInput.ephemeral":                "pre-v0.12.0, set explicitly by resource code",
		"EnvironmentCreateInput.skipInitialDeploys":       "pre-v0.12.0, set explicitly by resource code",
		"EnvironmentCreateInput.stageInitialChanges":      "pre-v0.12.0, set explicitly by resource code",
		"ProjectCreateInput.defaultEnvironmentName":       "pre-v0.12.0, set explicitly by resource code",
		"ProjectCreateInput.description":                  "pre-v0.12.0, set explicitly by resource code",
		"ProjectCreateInput.isMonorepo":                   "pre-v0.12.0, set explicitly by resource code",
		"ProjectCreateInput.isPublic":                     "pre-v0.12.0, set explicitly by resource code",
		"ProjectCreateInput.name":                         "pre-v0.12.0, set explicitly by resource code",
		"ProjectCreateInput.prDeploys":                    "pre-v0.12.0, set explicitly by resource code",
		"ProjectUpdateInput.botPrEnvironments":            "pre-v0.12.0, set explicitly by resource code",
		"ProjectUpdateInput.description":                  "pre-v0.12.0, set explicitly by resource code",
		"ProjectUpdateInput.focusedPrEnvironments":        "pre-v0.12.0, set explicitly by resource code",
		"ProjectUpdateInput.isPublic":                     "pre-v0.12.0, set explicitly by resource code",
		"ProjectUpdateInput.name":                         "pre-v0.12.0, set explicitly by resource code",
		"ProjectUpdateInput.prDeploys":                    "pre-v0.12.0, set explicitly by resource code",
		"ServiceUpdateInput.icon":                         "pre-v0.12.0, set explicitly by resource code",
		"ServiceUpdateInput.name":                         "pre-v0.12.0, set explicitly by resource code",
		"VariableCollectionUpsertInput.replace":           "pre-v0.12.0, set explicitly by resource code",
		"VariableCollectionUpsertInput.skipDeploys":       "pre-v0.12.0, set explicitly by resource code",
		"VariableUpsertInput.skipDeploys":                 "pre-v0.12.0, set explicitly by resource code",
		"VolumeCreateInput.serviceId":                     "pre-v0.12.0, set explicitly by resource code",
		"VolumeInstanceUpdateInput.mountPath":             "pre-v0.12.0, set explicitly by resource code",
		"VolumeInstanceUpdateInput.serviceId":             "pre-v0.12.0, set explicitly by resource code",
		"VolumeUpdateInput.name":                          "pre-v0.12.0, set explicitly by resource code",
		"UpdateServiceEdgeRulesInput.edgeRules":           "null clears the ruleset (railway_edge_rules Delete)",
		"ProjectCreateInput.repo":                         "pointer, nil sends null which Railway treats as no repo",
	}

	schemaBytes, err := os.ReadFile("../../schema.graphql")
	if err != nil {
		t.Fatalf("reading schema.graphql: %s", err)
	}
	schema, gqlErr := gqlparser.LoadSchema(&gqlast.Source{Name: "schema.graphql", Input: string(schemaBytes)})
	if gqlErr != nil {
		t.Fatalf("parsing schema.graphql: %s", gqlErr)
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "generated.go", nil, 0)
	if err != nil {
		t.Fatalf("parsing generated.go: %s", err)
	}

	var problems []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts := spec.(*ast.TypeSpec)
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			def := schema.Types[ts.Name.Name]
			if def == nil || def.Kind != gqlast.InputObject {
				continue
			}
			for _, field := range st.Fields.List {
				if field.Tag == nil {
					continue
				}
				tag, _ := strconv.Unquote(field.Tag.Value)
				jsonTag := reflect.StructTag(tag).Get("json")
				parts := strings.Split(jsonTag, ",")
				gqlField := def.Fields.ForName(parts[0])
				if gqlField == nil || gqlField.Type.NonNull {
					continue
				}
				key := def.Name + "." + gqlField.Name
				if _, ok := intentionalNonOmittable[key]; ok {
					continue
				}
				_, isPointer := field.Type.(*ast.StarExpr)
				_, isSlice := field.Type.(*ast.ArrayType)
				_, isMap := field.Type.(*ast.MapType)
				hasOmitempty := len(parts) > 1 && parts[1] == "omitempty"
				if !hasOmitempty || (!isPointer && !isSlice && !isMap) {
					problems = append(problems, key)
				}
			}
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Errorf("optional input fields that would be sent as zero values on every request; "+
			"annotate them with `# @genqlient(for: \"<Input>.<field>\", omitempty: true, pointer: true)`:\n  %s",
			strings.Join(problems, "\n  "))
	}
}
