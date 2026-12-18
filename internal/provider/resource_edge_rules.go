package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &EdgeRulesResource{}
var _ resource.ResourceWithImportState = &EdgeRulesResource{}
var _ resource.ResourceWithValidateConfig = &EdgeRulesResource{}
var _ resource.ResourceWithModifyPlan = &EdgeRulesResource{}

func NewEdgeRulesResource() resource.Resource {
	return &EdgeRulesResource{}
}

// EdgeRulesResource manages a service's Edge Rules in one environment.
// Railway keeps one ordered ruleset per service instance and replaces it
// whole on every write (updateServiceEdgeRules), so the resource owns the
// whole ruleset: two resources on the same service and environment would
// overwrite each other.
type EdgeRulesResource struct {
	client *graphql.Client
}

type EdgeRulesResourceModel struct {
	Id            types.String    `tfsdk:"id"`
	ServiceId     types.String    `tfsdk:"service_id"`
	EnvironmentId types.String    `tfsdk:"environment_id"`
	Rules         []EdgeRuleModel `tfsdk:"rules"`
}

type EdgeRuleModel struct {
	Id            types.String         `tfsdk:"id"`
	Description   types.String         `tfsdk:"description"`
	Priority      types.Int64          `tfsdk:"priority"`
	Enabled       types.Bool           `tfsdk:"enabled"`
	Match         types.String         `tfsdk:"match"`
	Conditions    []EdgeConditionModel `tfsdk:"conditions"`
	Action        types.String         `tfsdk:"action"`
	Block         *EdgeBlockModel      `tfsdk:"block"`
	Redirect      *EdgeRedirectModel   `tfsdk:"redirect"`
	CacheOverride *EdgeCacheModel      `tfsdk:"cache_override"`
}

type EdgeConditionModel struct {
	Attribute      types.String `tfsdk:"attribute"`
	HeaderName     types.String `tfsdk:"header_name"`
	Operator       types.String `tfsdk:"operator"`
	Value          types.String `tfsdk:"value"`
	SensitiveValue types.String `tfsdk:"sensitive_value"`
	Values         []string     `tfsdk:"values"`
}

type EdgeBlockModel struct {
	Status types.Int64  `tfsdk:"status"`
	Body   types.String `tfsdk:"body"`
}

type EdgeRedirectModel struct {
	Host          types.String `tfsdk:"host"`
	Location      types.String `tfsdk:"location"`
	Status        types.Int64  `tfsdk:"status"`
	PreservePath  types.Bool   `tfsdk:"preserve_path"`
	PreserveQuery types.Bool   `tfsdk:"preserve_query"`
}

type EdgeCacheModel struct {
	TtlSeconds types.Int64 `tfsdk:"ttl_seconds"`
	Bypass     types.Bool  `tfsdk:"bypass"`
}

func (r *EdgeRulesResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_edge_rules"
}

func (r *EdgeRulesResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	desc := "Railway Edge Rules for one service in one environment: an ordered list of rules Railway's edge evaluates before a request reaches the service. " +
		"Each rule matches requests by client IP, host, path or request header, and blocks, allows, challenges, redirects or overrides caching for them. " +
		"Railway keeps one ruleset per service per environment and replaces it whole on every change, so declare at most one `railway_edge_rules` per service and environment. " +
		"Railway only accepts Edge Rules on a service with a domain routed through its edge (a `railway_service_domain` or `railway_custom_domain`). " +
		"Rules are evaluated from the lowest `priority` value up, and an `allow` rule skips every later rule, so a rule placed after an `allow` rule never runs for the requests that rule allows. For an origin lock, `allow` the secret header and then `block` every path (see the Origin Lock guide): a single rule that blocks unless the header equals the secret does not block requests without the header. " +
		"Creating this resource on a service that already has rules is refused: import them first. " +
		"See https://docs.railway.com/networking/edge-rules."
	str := func(d string) (string, string) { return d, d }
	attrDesc, attrMd := str("Request attribute to compare: `client_ip` (IPv4 address or CIDR range), `host` (lowercase hostname without port), `path` (normalized path without the query string, case-sensitive) or `header` (needs `header_name`).")
	resp.Schema = schema.Schema{
		Version:             0,
		MarkdownDescription: desc,
		Description:         desc,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the ruleset: `<service_id>:<environment_id>`.",
				Description:         "Identifier of the ruleset: <service_id>:<environment_id>.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"service_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the service the rules protect.",
				Description:         "Identifier of the service the rules protect.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:          []validator.String{stringvalidator.RegexMatches(uuidRegex(), "must be an id")},
			},
			"environment_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the environment whose service instance the rules apply to.",
				Description:         "Identifier of the environment whose service instance the rules apply to.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:          []validator.String{stringvalidator.RegexMatches(uuidRegex(), "must be an id")},
			},
			"rules": schema.ListNestedAttribute{
				MarkdownDescription: "The rules, in any order: Railway evaluates them by `priority`, lowest first. Your Railway plan limits how many rules a service can have.",
				Description:         "The rules, in any order: Railway evaluates them by priority, lowest first. Your Railway plan limits how many rules a service can have.",
				Required:            true,
				Validators:          []validator.List{listvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							MarkdownDescription: "Railway's identifier for the rule (`rul_...`). A rule keeps its identifier while its `priority` stays the same.",
							Description:         "Railway's identifier for the rule. A rule keeps its identifier while its priority stays the same.",
							Computed:            true,
						},
						"description": schema.StringAttribute{
							MarkdownDescription: "Human-readable name of the rule, up to 256 characters.",
							Description:         "Human-readable name of the rule, up to 256 characters.",
							Optional:            true,
							Validators:          []validator.String{stringvalidator.LengthAtMost(256)},
						},
						"priority": schema.Int64Attribute{
							MarkdownDescription: "Evaluation order, unique within the ruleset. Lower values run first.",
							Description:         "Evaluation order, unique within the ruleset. Lower values run first.",
							Required:            true,
							Validators:          []validator.Int64{int64validator.AtLeast(0)},
						},
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether Railway evaluates the rule. Defaults to `true`.",
							Description:         "Whether Railway evaluates the rule. Defaults to true.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
						"match": schema.StringAttribute{
							MarkdownDescription: "How the conditions combine: `all` (every condition matches), `any` (at least one) or `none` (no condition matches). Defaults to `all`. A header condition does not apply to a request that lacks that header, so `none` (or `neq`) does not block a request without the header: to refuse such requests, `allow` the expected value and then `block` every path, as in the Origin Lock guide.",
							Description:         "How the conditions combine: all, any or none. Defaults to all.",
							Optional:            true,
							Computed:            true,
							Default:             stringdefault.StaticString(edgeMatchAll),
							Validators:          []validator.String{stringvalidator.OneOf(edgeMatchAll, edgeMatchAny, edgeMatchNone)},
						},
						"conditions": schema.ListNestedAttribute{
							MarkdownDescription: "Request conditions, combined according to `match`.",
							Description:         "Request conditions, combined according to match.",
							Required:            true,
							Validators:          []validator.List{listvalidator.SizeBetween(1, 32)},
							NestedObject: schema.NestedAttributeObject{
								Attributes: map[string]schema.Attribute{
									"attribute": schema.StringAttribute{
										MarkdownDescription: attrMd,
										Description:         attrDesc,
										Required:            true,
										Validators:          []validator.String{stringvalidator.OneOf(edgeAttributeNames()...)},
									},
									"header_name": schema.StringAttribute{
										MarkdownDescription: "Header to compare, case-insensitive. Required when `attribute` is `header`, and only then.",
										Description:         "Header to compare, case-insensitive. Required when attribute is header, and only then.",
										Optional:            true,
									},
									"operator": schema.StringAttribute{
										MarkdownDescription: "`eq`, `neq`, `in`, `not_in`, `contains` or `matches` (`*` matches zero or more characters). `client_ip` takes `eq`, `neq`, `in`, `not_in`; `host` takes `eq`, `neq`, `in`, `matches`; `path` and `header` take `eq`, `neq`, `contains`, `matches`.",
										Description:         "eq, neq, in, not_in, contains or matches; which ones apply depends on attribute.",
										Required:            true,
										Validators:          []validator.String{stringvalidator.OneOf("eq", "neq", "in", "not_in", "contains", "matches")},
									},
									"value": schema.StringAttribute{
										MarkdownDescription: "Value to compare, for every operator except `in` and `not_in`. Header values are case-sensitive. Use `sensitive_value` instead for a secret.",
										Description:         "Value to compare, for every operator except in and not_in. Use sensitive_value instead for a secret.",
										Optional:            true,
										Validators:          []validator.String{stringvalidator.LengthBetween(1, 256)},
									},
									"sensitive_value": schema.StringAttribute{
										MarkdownDescription: "Like `value`, but hidden in plans and output: use it for a shared secret such as an origin-lock header. It is still stored in plain text in OpenTofu's state, so keep state encrypted and access-controlled. Railway also stores it, and anyone who can read the service's settings can see it. On import, header comparisons are imported into `sensitive_value`.",
										Description:         "Like value, but hidden in plans and output: use it for a shared secret.",
										Optional:            true,
										Sensitive:           true,
										Validators:          []validator.String{stringvalidator.LengthBetween(1, 256)},
									},
									"values": schema.ListAttribute{
										MarkdownDescription: "Values to compare, for `in` and `not_in` only, up to 64.",
										Description:         "Values to compare, for in and not_in only, up to 64.",
										Optional:            true,
										ElementType:         types.StringType,
										Validators:          []validator.List{listvalidator.SizeBetween(1, 64)},
									},
								},
							},
						},
						"action": schema.StringAttribute{
							MarkdownDescription: "What Railway does when the rule matches: `block` (an HTTP 4xx, 403 unless `block.status` says otherwise), `allow` (forward, and skip later rules), `challenge` (browser verification page), `redirect` (needs `redirect`) or `cache_override` (needs `cache_override`; does not stop later rules).",
							Description:         "What Railway does when the rule matches: block, allow, challenge, redirect or cache_override.",
							Required:            true,
							Validators: []validator.String{stringvalidator.OneOf(
								edgeActionBlock, edgeActionAllow, edgeActionChallenge, edgeActionRedirect, edgeActionCacheOverride)},
						},
						"block": schema.SingleNestedAttribute{
							MarkdownDescription: "Options for `action = \"block\"`. Omit for Railway's default (403, no body).",
							Description:         "Options for action = block. Omit for Railway's default (403, no body).",
							Optional:            true,
							Attributes: map[string]schema.Attribute{
								"status": schema.Int64Attribute{
									MarkdownDescription: "HTTP status, 400 to 499.",
									Description:         "HTTP status, 400 to 499.",
									Optional:            true,
									Validators:          []validator.Int64{int64validator.Between(400, 499)},
								},
								"body": schema.StringAttribute{
									MarkdownDescription: "Response body, up to 4,096 bytes.",
									Description:         "Response body, up to 4,096 bytes.",
									Optional:            true,
									Validators:          []validator.String{stringvalidator.LengthAtMost(4096)},
								},
							},
						},
						"redirect": schema.SingleNestedAttribute{
							MarkdownDescription: "Options for `action = \"redirect\"`: exactly one of `host` or `location`.",
							Description:         "Options for action = redirect: exactly one of host or location.",
							Optional:            true,
							Attributes: map[string]schema.Attribute{
								"host": schema.StringAttribute{
									MarkdownDescription: "Host to redirect to.",
									Description:         "Host to redirect to.",
									Optional:            true,
								},
								"location": schema.StringAttribute{
									MarkdownDescription: "Exact HTTP or HTTPS URL to redirect to.",
									Description:         "Exact HTTP or HTTPS URL to redirect to.",
									Optional:            true,
								},
								"status": schema.Int64Attribute{
									MarkdownDescription: "301, 302, 307 or 308.",
									Description:         "301, 302, 307 or 308.",
									Optional:            true,
									Validators:          []validator.Int64{int64validator.OneOf(301, 302, 307, 308)},
								},
								"preserve_path": schema.BoolAttribute{
									MarkdownDescription: "For a `host` redirect, keep the request path. Railway's default is `true`.",
									Description:         "For a host redirect, keep the request path. Railway's default is true.",
									Optional:            true,
								},
								"preserve_query": schema.BoolAttribute{
									MarkdownDescription: "For a `host` redirect, keep the query string. Railway's default is `true`.",
									Description:         "For a host redirect, keep the query string. Railway's default is true.",
									Optional:            true,
								},
							},
						},
						"cache_override": schema.SingleNestedAttribute{
							MarkdownDescription: "Options for `action = \"cache_override\"`: exactly one of `ttl_seconds` or `bypass = true`.",
							Description:         "Options for action = cache_override: exactly one of ttl_seconds or bypass = true.",
							Optional:            true,
							Attributes: map[string]schema.Attribute{
								"ttl_seconds": schema.Int64Attribute{
									MarkdownDescription: "Cache matching responses for this long, 1 to 2,592,000 seconds (30 days).",
									Description:         "Cache matching responses for this long, 1 to 2592000 seconds.",
									Optional:            true,
									Validators:          []validator.Int64{int64validator.Between(1, 2592000)},
								},
								"bypass": schema.BoolAttribute{
									MarkdownDescription: "Set to `true` to bypass the edge cache.",
									Description:         "Set to true to bypass the edge cache.",
									Optional:            true,
								},
							},
						},
					},
				},
			},
		},
	}
}

func (r *EdgeRulesResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	data := providerDataFrom(req.ProviderData, &resp.Diagnostics)
	if data == nil {
		return
	}
	r.client = data.Client
}

// ValidateConfig checks what the attribute validators cannot: combinations
// within a condition or rule. Values not yet known are skipped; Railway
// validates the whole ruleset again on write.
func (r *EdgeRulesResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data EdgeRulesResourceModel
	if diags := req.Config.Get(ctx, &data); diags.HasError() {
		return // unknown nested values at validate time; checked again at apply
	}
	priorities := map[int64]int{}
	for i, rule := range data.Rules {
		rulePath := path.Root("rules").AtListIndex(i)
		if !rule.Priority.IsNull() && !rule.Priority.IsUnknown() {
			if prev, dup := priorities[rule.Priority.ValueInt64()]; dup {
				resp.Diagnostics.AddAttributeError(rulePath.AtName("priority"), "Duplicate priority",
					fmt.Sprintf("Rules %d and %d both have priority %d; each rule needs its own.", prev, i, rule.Priority.ValueInt64()))
			}
			priorities[rule.Priority.ValueInt64()] = i
		}
		for j, c := range rule.Conditions {
			for _, msg := range validateEdgeCondition(c) {
				resp.Diagnostics.AddAttributeError(rulePath.AtName("conditions").AtListIndex(j), "Invalid edge rule condition", msg)
			}
		}
		for _, msg := range validateEdgeAction(rule) {
			resp.Diagnostics.AddAttributeError(rulePath, "Invalid edge rule action", msg)
		}
	}
}

func known(v interface {
	IsNull() bool
	IsUnknown() bool
}) bool {
	return !v.IsNull() && !v.IsUnknown()
}

func validateEdgeCondition(c EdgeConditionModel) []string {
	var problems []string
	if c.Attribute.IsUnknown() || c.Operator.IsUnknown() || c.Attribute.IsNull() || c.Operator.IsNull() {
		return nil
	}
	attr, op := c.Attribute.ValueString(), c.Operator.ValueString()
	if a, ok := edgeAttributes[attr]; ok {
		allowed := false
		for _, o := range a.operators {
			allowed = allowed || o == op
		}
		if !allowed {
			problems = append(problems, fmt.Sprintf("%s does not support operator %q; use one of %s.", attr, op, strings.Join(a.operators, ", ")))
		}
	}
	if attr == "header" && c.HeaderName.IsNull() {
		problems = append(problems, "header_name is required when attribute is header.")
	}
	if attr != "header" && !c.HeaderName.IsNull() {
		problems = append(problems, "header_name only applies when attribute is header.")
	}
	scalars := 0
	if !c.Value.IsNull() {
		scalars++
	}
	if !c.SensitiveValue.IsNull() {
		scalars++
	}
	if edgeOperatorTakesList(op) {
		if c.Values == nil || scalars > 0 {
			problems = append(problems, fmt.Sprintf("operator %s takes values (a list), not value or sensitive_value.", op))
		}
	} else {
		if c.Values != nil {
			problems = append(problems, fmt.Sprintf("values only applies to in and not_in; operator %s takes value or sensitive_value.", op))
		}
		if scalars != 1 {
			problems = append(problems, fmt.Sprintf("operator %s needs exactly one of value or sensitive_value.", op))
		}
	}
	return problems
}

func validateEdgeAction(rule EdgeRuleModel) []string {
	if !known(rule.Action) {
		return nil
	}
	action := rule.Action.ValueString()
	var problems []string
	if rule.Block != nil && action != edgeActionBlock {
		problems = append(problems, "block only applies when action is block.")
	}
	if rule.Redirect != nil && action != edgeActionRedirect {
		problems = append(problems, "redirect only applies when action is redirect.")
	}
	if rule.CacheOverride != nil && action != edgeActionCacheOverride {
		problems = append(problems, "cache_override only applies when action is cache_override.")
	}
	if b := rule.Block; b != nil && b.Status.IsNull() && b.Body.IsNull() {
		problems = append(problems, "block sets neither status nor body; omit block to use Railway's default.")
	}
	switch action {
	case edgeActionRedirect:
		if rule.Redirect == nil {
			problems = append(problems, "action redirect needs a redirect block with host or location.")
		} else if rule.Redirect.Host.IsNull() == rule.Redirect.Location.IsNull() {
			problems = append(problems, "redirect needs exactly one of host or location.")
		}
	case edgeActionCacheOverride:
		c := rule.CacheOverride
		if c == nil {
			problems = append(problems, "action cache_override needs a cache_override block with ttl_seconds or bypass = true.")
		} else {
			bypass := known(c.Bypass) && c.Bypass.ValueBool()
			if c.TtlSeconds.IsNull() == !bypass {
				problems = append(problems, "cache_override needs exactly one of ttl_seconds or bypass = true.")
			}
		}
	}
	return problems
}

func (r *EdgeRulesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan EdgeRulesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Railway replaces the whole ruleset on write, so creating over rules
	// that already exist would delete them without the plan showing it.
	existing, err := getServiceEdgeRules(ctx, *r.client, plan.ServiceId.ValueString(), plan.EnvironmentId.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read the existing edge rules (service_id=%s, environment_id=%s), got error: %s",
			plan.ServiceId.ValueString(), plan.EnvironmentId.ValueString(), err))
		return
	}
	if cfg := existing.ServiceInstance.EdgeConfig; cfg != nil {
		stored, decErr := decodeEdgeRuleset(cfg.EdgeRules)
		if decErr != nil {
			resp.Diagnostics.AddError("Unexpected API response", fmt.Sprintf("Unable to read the existing edge rules: %s", decErr))
			return
		}
		if len(stored) > 0 {
			resp.Diagnostics.AddError("Edge rules already exist",
				fmt.Sprintf("Service %s already has %d edge rule(s) in environment %s, set outside this resource. Creating would replace them without showing what is removed. Import them first (tofu import <address> %s:%s), then apply to see the change.",
					plan.ServiceId.ValueString(), len(stored), plan.EnvironmentId.ValueString(), plan.ServiceId.ValueString(), plan.EnvironmentId.ValueString()))
			return
		}
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	tflog.Info(ctx, "created edge rules", map[string]interface{}{"service_id": plan.ServiceId.ValueString(), "environment_id": plan.EnvironmentId.ValueString(), "rules": len(plan.Rules)})
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *EdgeRulesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state EdgeRulesResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	tflog.Info(ctx, "updated edge rules", map[string]interface{}{"service_id": plan.ServiceId.ValueString(), "environment_id": plan.EnvironmentId.ValueString(), "rules": len(plan.Rules)})
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// write replaces the ruleset with plan's rules and fills plan from what
// Railway stored. A rule whose id ModifyPlan kept is sent with that id, which
// Railway keeps; Railway assigns an id to every other rule.
func (r *EdgeRulesResource) write(ctx context.Context, plan *EdgeRulesResourceModel, diags interface {
	AddError(string, string)
	HasError() bool
}) {
	rules := make([]edgeRule, len(plan.Rules))
	for i, m := range plan.Rules {
		rules[i] = edgeRuleFromModel(m)
		if known(m.Id) {
			rules[i].ID = m.Id.ValueString()
		}
	}
	response, err := updateServiceEdgeRules(ctx, *r.client, UpdateServiceEdgeRulesInput{
		ServiceId:     plan.ServiceId.ValueString(),
		EnvironmentId: plan.EnvironmentId.ValueString(),
		EdgeRules:     encodeEdgeRuleset(rules),
	})
	if err != nil {
		hint := ""
		if strings.Contains(err.Error(), "no domains routed through the edge") {
			hint = " Railway only accepts Edge Rules on a service with a domain: create its railway_service_domain or railway_custom_domain first (reference it, or use depends_on)."
		}
		diags.AddError("Client Error", fmt.Sprintf("Unable to write edge rules (service_id=%s, environment_id=%s), got error: %s.%s",
			plan.ServiceId.ValueString(), plan.EnvironmentId.ValueString(), redactEdgeSecrets(err.Error(), plan.Rules), hint))
		return
	}
	stored, err := decodeEdgeRuleset(response.UpdateServiceEdgeRules.EdgeRules)
	if err != nil {
		diags.AddError("Unexpected API response", fmt.Sprintf("Unable to read back the edge rules Railway stored: %s", err))
		return
	}
	if len(stored) != len(plan.Rules) {
		diags.AddError("Unexpected API response", fmt.Sprintf("Railway stored %d edge rules, expected %d.", len(stored), len(plan.Rules)))
		return
	}
	for i := range plan.Rules {
		if known(plan.Rules[i].Id) && plan.Rules[i].Id.ValueString() != stored[i].ID {
			diags.AddError("Unexpected API response", fmt.Sprintf("Railway changed the id of edge rule %s to %s.", plan.Rules[i].Id.ValueString(), stored[i].ID))
			return
		}
		plan.Rules[i].Id = types.StringValue(stored[i].ID)
	}
	plan.Id = types.StringValue(plan.ServiceId.ValueString() + ":" + plan.EnvironmentId.ValueString())
}

// ModifyPlan plans each rule's id. Priorities are unique within a ruleset,
// so a rule keeps the id of the prior rule with the same priority, wherever
// it sits in the list; any other rule's id is unknown until Railway assigns
// one. It works on the raw list so unknown values inside rules are kept.
func (r *EdgeRulesResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var planned types.List
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("rules"), &planned)...)
	if resp.Diagnostics.HasError() || !known(planned) {
		return
	}
	priorIds := map[int64]string{}
	if !req.State.Raw.IsNull() {
		var prior types.List
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("rules"), &prior)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if known(prior) {
			for _, el := range prior.Elements() {
				obj, ok := el.(types.Object)
				if !ok || !known(obj) {
					continue
				}
				priority, _ := obj.Attributes()["priority"].(types.Int64)
				id, _ := obj.Attributes()["id"].(types.String)
				if known(priority) && known(id) {
					priorIds[priority.ValueInt64()] = id.ValueString()
				}
			}
		}
	}
	elements := planned.Elements()
	out := make([]attr.Value, len(elements))
	changed := false
	for i, el := range elements {
		out[i] = el
		obj, ok := el.(types.Object)
		if !ok || !known(obj) {
			continue
		}
		attrs := make(map[string]attr.Value, len(obj.Attributes()))
		for k, v := range obj.Attributes() {
			attrs[k] = v
		}
		want := types.StringUnknown()
		if priority, ok := attrs["priority"].(types.Int64); ok && known(priority) {
			if id, ok := priorIds[priority.ValueInt64()]; ok {
				want = types.StringValue(id)
			}
		}
		if attrs["id"].Equal(want) {
			continue
		}
		attrs["id"] = want
		newObj, diags := types.ObjectValue(obj.AttributeTypes(ctx), attrs)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
		out[i] = newObj
		changed = true
	}
	if !changed {
		return
	}
	newList, diags := types.ListValue(planned.ElementType(ctx), out)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("rules"), newList)...)
}

func (r *EdgeRulesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state EdgeRulesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	response, err := getServiceEdgeRules(ctx, *r.client, state.ServiceId.ValueString(), state.EnvironmentId.ValueString())
	if err != nil {
		if isNotFound(err) {
			tflog.Info(ctx, "service instance for edge rules not found, removing from state")
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read edge rules (service_id=%s, environment_id=%s), got error: %s",
			state.ServiceId.ValueString(), state.EnvironmentId.ValueString(), err))
		return
	}
	var raw map[string]interface{}
	if cfg := response.ServiceInstance.EdgeConfig; cfg != nil {
		raw = cfg.EdgeRules
	}
	stored, err := decodeEdgeRuleset(raw)
	if err != nil {
		resp.Diagnostics.AddError("Unexpected API response", fmt.Sprintf("Unable to read edge rules: %s", err))
		return
	}
	state.Rules = edgeRuleModels(stored, state.Rules)
	for _, rule := range state.Rules {
		if rule.Match.ValueString() == edgeUnsupported || rule.Action.ValueString() == edgeUnsupported {
			resp.Diagnostics.AddWarning("Edge rule changed outside OpenTofu",
				fmt.Sprintf("Rule %s on service %s uses settings this resource cannot represent exactly (a nested condition group, an action, or fields it does not manage), so it may not do what its attributes show. The next apply replaces it with the configured rules.",
					rule.Id.ValueString(), state.ServiceId.ValueString()))
		}
	}
	state.Id = types.StringValue(state.ServiceId.ValueString() + ":" + state.EnvironmentId.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *EdgeRulesResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state EdgeRulesResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A nil ruleset is sent as JSON null, which clears every rule.
	_, err := updateServiceEdgeRules(ctx, *r.client, UpdateServiceEdgeRulesInput{
		ServiceId:     state.ServiceId.ValueString(),
		EnvironmentId: state.EnvironmentId.ValueString(),
	})
	noDomain := err != nil && strings.Contains(err.Error(), "no domains routed through the edge")
	if err != nil && !isNotFoundOrGone(err) && !noDomain {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to clear edge rules (service_id=%s, environment_id=%s), got error: %s",
			state.ServiceId.ValueString(), state.EnvironmentId.ValueString(), redactEdgeSecrets(err.Error(), state.Rules)))
		return
	}
	railwayAnswer := ""
	if err != nil {
		railwayAnswer = redactEdgeSecrets(err.Error(), state.Rules)
	}
	if err != nil {
		// Railway answers "Not Authorized" both for a service that is gone and
		// for a token that may not change it, and refuses any change once the
		// service has no domain. Only report success if no rule remains.
		remaining := 0
		got, readErr := getServiceEdgeRules(ctx, *r.client, state.ServiceId.ValueString(), state.EnvironmentId.ValueString())
		switch {
		case readErr != nil && isNotFound(readErr):
			// The service instance is gone, and its rules with it.
		case readErr != nil:
			resp.Diagnostics.AddError("Unable to confirm edge rules were cleared",
				fmt.Sprintf("Clearing the edge rules of service %s answered %q, and reading them back failed: %s. Check the service in Railway's dashboard.",
					state.ServiceId.ValueString(), railwayAnswer, readErr))
			return
		case got.ServiceInstance.EdgeConfig != nil:
			stored, decErr := decodeEdgeRuleset(got.ServiceInstance.EdgeConfig.EdgeRules)
			if decErr != nil {
				resp.Diagnostics.AddError("Unable to confirm edge rules were cleared",
					fmt.Sprintf("Clearing the edge rules of service %s answered %q, and the rules read back could not be decoded: %s.",
						state.ServiceId.ValueString(), railwayAnswer, decErr))
				return
			}
			remaining = len(stored)
		}
		switch {
		case remaining > 0 && noDomain:
			resp.Diagnostics.AddWarning("Edge rules left on Railway",
				fmt.Sprintf("Service %s has no domain any more, and Railway refuses to change Edge Rules without one, so its %d rule(s) stay stored on Railway. They take effect again if a domain is added. Add a domain and destroy again to remove them.",
					state.ServiceId.ValueString(), remaining))
		case remaining > 0:
			resp.Diagnostics.AddError("Unable to clear edge rules",
				fmt.Sprintf("Railway answered %q and service %s still has %d edge rule(s). Check that the token may change this service in environment %s.",
					railwayAnswer, state.ServiceId.ValueString(), remaining, state.EnvironmentId.ValueString()))
			return
		}
	}
	tflog.Info(ctx, "cleared edge rules", map[string]interface{}{"service_id": state.ServiceId.ValueString(), "environment_id": state.EnvironmentId.ValueString()})
}

// matchPriorEdgeRule finds the prior rule a stored rule corresponds to: by
// id, else by priority (unique within a ruleset).
func matchPriorEdgeRule(r edgeRule, prior []EdgeRuleModel) *EdgeRuleModel {
	for i := range prior {
		if r.ID != "" && known(prior[i].Id) && prior[i].Id.ValueString() == r.ID {
			return &prior[i]
		}
	}
	for i := range prior {
		if known(prior[i].Priority) && prior[i].Priority.ValueInt64() == r.Priority {
			return &prior[i]
		}
	}
	return nil
}

// matchPriorEdgeCondition finds the condition of the prior rule with the same
// attribute, header name (case-insensitive) and operator. With more than one
// candidate it picks the one whose prior value or sensitive_value equals the
// stored value; if none does, it returns nil, so the caller falls back to the
// fail-closed default.
func matchPriorEdgeCondition(c edgeCondition, rule *EdgeRuleModel) *EdgeConditionModel {
	if rule == nil {
		return nil
	}
	var found *EdgeConditionModel
	ambiguous := false
	var byValue *EdgeConditionModel
	for i := range rule.Conditions {
		p := &rule.Conditions[i]
		if p.Attribute.ValueString() != c.Attribute || p.Operator.ValueString() != c.Operator {
			continue
		}
		name := ""
		if c.HeaderName != nil {
			name = *c.HeaderName
		}
		if !strings.EqualFold(p.HeaderName.ValueString(), name) {
			continue
		}
		if c.Value != nil && ((known(p.Value) && p.Value.ValueString() == *c.Value) ||
			(known(p.SensitiveValue) && p.SensitiveValue.ValueString() == *c.Value)) && byValue == nil {
			byValue = p
		}
		if found != nil {
			ambiguous = true
		}
		found = p
	}
	if ambiguous {
		return byValue
	}
	return found
}

// redactEdgeSecrets removes every sensitive_value in rules from text taken
// from Railway (an error message), in case Railway echoes a value back.
// Longest secrets go first, so a secret that starts with another is not
// half replaced, and each is also matched JSON-escaped and in any case.
func redactEdgeSecrets(text string, ruleSets ...[]EdgeRuleModel) string {
	var secrets []string
	for _, rules := range ruleSets {
		for _, r := range rules {
			for _, c := range r.Conditions {
				if known(c.SensitiveValue) && c.SensitiveValue.ValueString() != "" {
					secrets = append(secrets, c.SensitiveValue.ValueString())
				}
			}
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		forms := []string{secret}
		if escaped, err := json.Marshal(secret); err == nil {
			forms = append(forms, strings.Trim(string(escaped), `"`))
		}
		for _, form := range forms {
			text = regexp.MustCompile(`(?i)`+regexp.QuoteMeta(form)).ReplaceAllLiteralString(text, "(sensitive value)")
		}
	}
	return text
}

func (r *EdgeRulesResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError("Unexpected Import Identifier",
			fmt.Sprintf("Expected import identifier with format: service_id:environment_id. Got: %q", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("environment_id"), parts[1])...)
}

func stringPtrOf(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	s := v.ValueString()
	return &s
}

func int64PtrOf(v types.Int64) *int64 {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	n := v.ValueInt64()
	return &n
}

func boolPtrOf(v types.Bool) *bool {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	b := v.ValueBool()
	return &b
}

func edgeRuleFromModel(m EdgeRuleModel) edgeRule {
	rule := edgeRule{
		Description: stringPtrOf(m.Description),
		Priority:    m.Priority.ValueInt64(),
		Enabled:     m.Enabled.IsNull() || m.Enabled.IsUnknown() || m.Enabled.ValueBool(),
		Match:       m.Match.ValueString(),
		Action:      m.Action.ValueString(),
	}
	if rule.Match == "" {
		rule.Match = edgeMatchAll
	}
	for _, c := range m.Conditions {
		cond := edgeCondition{
			Attribute:  c.Attribute.ValueString(),
			HeaderName: stringPtrOf(c.HeaderName),
			Operator:   c.Operator.ValueString(),
			Value:      stringPtrOf(c.Value),
			Values:     c.Values,
		}
		if cond.Value == nil {
			cond.Value = stringPtrOf(c.SensitiveValue)
		}
		rule.Conditions = append(rule.Conditions, cond)
	}
	if b := m.Block; b != nil {
		rule.BlockStatus, rule.BlockBody = int64PtrOf(b.Status), stringPtrOf(b.Body)
	}
	if rd := m.Redirect; rd != nil {
		rule.RedirectHost, rule.RedirectLocation = stringPtrOf(rd.Host), stringPtrOf(rd.Location)
		rule.RedirectStatus = int64PtrOf(rd.Status)
		rule.RedirectPreservePath, rule.RedirectPreserveQuery = boolPtrOf(rd.PreservePath), boolPtrOf(rd.PreserveQuery)
	}
	if c := m.CacheOverride; c != nil {
		rule.CacheTTLSeconds, rule.CacheBypass = int64PtrOf(c.TtlSeconds), boolPtrOf(c.Bypass)
	}
	return rule
}

// edgeRuleModels converts what Railway stored back to the resource model.
// It decides whether each scalar comparison value belongs in value or
// sensitive_value, and fails closed: a value equal to any secret in prior
// (the state before this read) is sensitive; otherwise the matching prior
// condition decides (rule by id, then priority; condition by attribute,
// header name and operator); a header comparison with no match is
// sensitive. List positions are never used, so rules or conditions
// added, removed or reordered on Railway cannot move a secret into value.
func edgeRuleModels(rules []edgeRule, prior []EdgeRuleModel) []EdgeRuleModel {
	secrets := map[string]bool{}
	for _, p := range prior {
		for _, c := range p.Conditions {
			if known(c.SensitiveValue) {
				secrets[c.SensitiveValue.ValueString()] = true
			}
		}
	}
	out := make([]EdgeRuleModel, 0, len(rules))
	for _, r := range rules {
		priorRule := matchPriorEdgeRule(r, prior)
		m := EdgeRuleModel{
			Id:          types.StringValue(r.ID),
			Description: types.StringPointerValue(r.Description),
			Priority:    types.Int64Value(r.Priority),
			Enabled:     types.BoolValue(r.Enabled),
			Match:       types.StringValue(r.Match),
			Action:      types.StringValue(r.Action),
		}
		for _, c := range r.Conditions {
			cm := EdgeConditionModel{
				Attribute:      types.StringValue(c.Attribute),
				HeaderName:     types.StringPointerValue(c.HeaderName),
				Operator:       types.StringValue(c.Operator),
				Value:          types.StringNull(),
				SensitiveValue: types.StringNull(),
				Values:         c.Values,
			}
			if c.Value != nil {
				sensitive := c.Attribute == "header"
				p := matchPriorEdgeCondition(c, priorRule)
				if p != nil {
					sensitive = !p.SensitiveValue.IsNull()
				}
				// A value OpenTofu already holds in plain value stays there
				// (it is public in the configuration); any other value equal
				// to a known secret is sensitive.
				publicHere := p != nil && known(p.Value) && p.Value.ValueString() == *c.Value
				if secrets[*c.Value] && !publicHere {
					sensitive = true
				}
				if sensitive {
					cm.SensitiveValue = types.StringValue(*c.Value)
				} else {
					cm.Value = types.StringValue(*c.Value)
				}
			}
			m.Conditions = append(m.Conditions, cm)
		}
		if r.BlockStatus != nil || r.BlockBody != nil {
			m.Block = &EdgeBlockModel{Status: types.Int64PointerValue(r.BlockStatus), Body: types.StringPointerValue(r.BlockBody)}
		}
		if r.Action == edgeActionRedirect {
			m.Redirect = &EdgeRedirectModel{
				Host:          types.StringPointerValue(r.RedirectHost),
				Location:      types.StringPointerValue(r.RedirectLocation),
				Status:        types.Int64PointerValue(r.RedirectStatus),
				PreservePath:  types.BoolPointerValue(r.RedirectPreservePath),
				PreserveQuery: types.BoolPointerValue(r.RedirectPreserveQuery),
			}
		}
		if r.Action == edgeActionCacheOverride {
			m.CacheOverride = &EdgeCacheModel{TtlSeconds: types.Int64PointerValue(r.CacheTTLSeconds), Bypass: types.BoolPointerValue(r.CacheBypass)}
		}
		out = append(out, m)
	}
	return out
}
