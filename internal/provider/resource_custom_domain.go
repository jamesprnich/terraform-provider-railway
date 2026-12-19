package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &CustomDomainResource{}
var _ resource.ResourceWithImportState = &CustomDomainResource{}

func NewCustomDomainResource() resource.Resource {
	return &CustomDomainResource{}
}

type CustomDomainResource struct {
	client *graphql.Client
}

type CustomDomainResourceModel struct {
	Id                  types.String `tfsdk:"id"`
	Domain              types.String `tfsdk:"domain"`
	EnvironmentId       types.String `tfsdk:"environment_id"`
	ServiceId           types.String `tfsdk:"service_id"`
	ProjectId           types.String `tfsdk:"project_id"`
	TargetPort          types.Int64  `tfsdk:"target_port"`
	HostLabel           types.String `tfsdk:"host_label"`
	Zone                types.String `tfsdk:"zone"`
	DNSRecordValue      types.String `tfsdk:"dns_record_value"`
	Verified            types.Bool   `tfsdk:"verified"`
	VerificationDnsHost types.String `tfsdk:"verification_dns_host"`
	VerificationToken   types.String `tfsdk:"verification_token"`
}

func (r *CustomDomainResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_custom_domain"
}

func (r *CustomDomainResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version:             1,
		MarkdownDescription: "Railway custom domain.",
		Description:         "Railway custom domain.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the custom domain.",
				Description:         "Identifier of the custom domain.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"domain": schema.StringAttribute{
				MarkdownDescription: "Custom domain.",
				Description:         "Custom domain.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.UTF8LengthAtLeast(1),
				},
			},
			"environment_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the environment the custom domain belongs to.",
				Description:         "Identifier of the environment the custom domain belongs to.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(uuidRegex(), "must be an id"),
				},
			},
			"service_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the service the custom domain belongs to.",
				Description:         "Identifier of the service the custom domain belongs to.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(uuidRegex(), "must be an id"),
				},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the project the custom domain belongs to.",
				Description:         "Identifier of the project the custom domain belongs to.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"target_port": schema.Int64Attribute{
				MarkdownDescription: "Target port for the custom domain.",
				Description:         "Target port for the custom domain.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Int64{
					int64validator.Between(1, 65535),
				},
			},
			"host_label": schema.StringAttribute{
				MarkdownDescription: "Host label of the CNAME that routes traffic to the Railway edge (e.g. `dev` for `dev.example.com`). Point a `CNAME` record at this host to `dns_record_value` in your DNS provider.",
				Description:         "Host label of the CNAME that routes traffic to the Railway edge.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"zone": schema.StringAttribute{
				MarkdownDescription: "Zone the CNAME belongs to (e.g. `example.com`).",
				Description:         "Zone the CNAME belongs to.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"dns_record_value": schema.StringAttribute{
				MarkdownDescription: "CNAME target the user must point their DNS at (e.g. `your-service.up.railway.app`). Selected by Railway's `purpose == TRAFFIC_ROUTE` — order-independent, so this stays correct even if Railway reorders the DNS record list.",
				Description:         "CNAME target the user must point their DNS at.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			// The three attributes below expose Railway's dedicated domain-verification
			// fields on `CustomDomainStatus` (`verified`, `verificationDnsHost`,
			// `verificationToken`). Before v0.11.4 the provider only surfaced the CNAME
			// traffic-routing record and silently discarded the TXT verification record,
			// forcing consumers to shell out to the Railway GraphQL API to fetch the
			// verification token themselves.
			"verified": schema.BoolAttribute{
				MarkdownDescription: "Whether Railway has confirmed the domain's ownership TXT record is in place. Reflects `status.verified` on Railway's `CustomDomainStatus`. Read at refresh time — flips from `false` to `true` after the user creates the required TXT record and Railway's verifier polls it.",
				Description:         "Whether Railway has confirmed the domain's ownership TXT record is in place.",
				Computed:            true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"verification_dns_host": schema.StringAttribute{
				MarkdownDescription: "Hostname where the user must create a TXT record for Railway to verify domain ownership (e.g. `_railway-verify.dev.example.com`). Reflects `status.verificationDnsHost`.",
				Description:         "Hostname where the user must create a TXT record for domain ownership verification.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"verification_token": schema.StringAttribute{
				MarkdownDescription: "Value the user must place in the TXT record at `verification_dns_host`. Reflects `status.verificationToken`.",
				Description:         "Value to place in the TXT record at verification_dns_host.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

// selectTrafficRouteCNAME returns the DNS record Railway designates as the
// customer-facing CNAME — the one they must point their zone at. Selection is
// by Railway's semantic `purpose` field with a fallback to `recordType`, never
// by array position: the raw `dnsRecords` list contains at least the CNAME
// and a TXT verification record, and Railway does not guarantee any ordering.
// Pre-v0.11.4 the provider took `dnsRecords[0]`, which was correct only by
// luck and would silently substitute the TXT value for the CNAME on a
// Railway-side reorder. Returns nil when no CNAME is present (e.g. Railway
// hasn't computed status yet).
func selectTrafficRouteCNAME(records []CustomDomainStatusDnsRecordsDNSRecords) *CustomDomainStatusDnsRecordsDNSRecords {
	// First pass: purpose == TRAFFIC_ROUTE is Railway's semantic label for
	// "this is the record the consumer must point at us". Prefer it.
	for i := range records {
		if records[i].Purpose == DNSRecordPurposeDnsRecordPurposeTrafficRoute {
			return &records[i]
		}
	}
	// Fallback: no record carries an explicit purpose (older Railway responses
	// or the UNSPECIFIED case). Match by recordType == CNAME instead.
	for i := range records {
		if records[i].RecordType == DNSRecordTypeDnsRecordTypeCname {
			return &records[i]
		}
	}
	return nil
}

func (r *CustomDomainResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	data := providerDataFrom(req.ProviderData, &resp.Diagnostics)
	if data == nil {
		return
	}

	r.client = data.Client
}

func (r *CustomDomainResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data *CustomDomainResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	service, err := getService(ctx, *r.client, data.ServiceId.ValueString())

	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read service for custom domain %q (service_id=%s, environment_id=%s), got error: %s", data.Domain.ValueString(), data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), err))
		return
	}

	input := CustomDomainCreateInput{
		Domain:        data.Domain.ValueString(),
		ServiceId:     data.ServiceId.ValueString(),
		EnvironmentId: data.EnvironmentId.ValueString(),
		ProjectId:     service.Service.ProjectId,
	}

	if !data.TargetPort.IsNull() && !data.TargetPort.IsUnknown() {
		port := int(data.TargetPort.ValueInt64())
		input.TargetPort = &port
	}

	response, err := createCustomDomain(ctx, *r.client, input)

	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to create custom domain %q (service_id=%s, environment_id=%s), got error: %s", data.Domain.ValueString(), data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), err))
		return
	}

	tflog.Debug(ctx, "created a custom domain")

	domain := response.CustomDomainCreate.CustomDomain

	// Save state immediately so Terraform can track (and destroy) the resource
	// even if the process crashes before the final state save. Resolve Unknown
	// computed values to concrete values before saving.
	data.Id = types.StringValue(domain.Id)
	data.ProjectId = types.StringValue(service.Service.ProjectId)
	if data.TargetPort.IsUnknown() {
		data.TargetPort = types.Int64Null()
	}
	if data.HostLabel.IsUnknown() {
		data.HostLabel = types.StringNull()
	}
	if data.Zone.IsUnknown() {
		data.Zone = types.StringNull()
	}
	if data.DNSRecordValue.IsUnknown() {
		data.DNSRecordValue = types.StringNull()
	}
	if data.Verified.IsUnknown() {
		data.Verified = types.BoolNull()
	}
	if data.VerificationDnsHost.IsUnknown() {
		data.VerificationDnsHost = types.StringNull()
	}
	if data.VerificationToken.IsUnknown() {
		data.VerificationToken = types.StringNull()
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Now populate full state from the response.
	data.Domain = types.StringValue(domain.Domain)
	data.EnvironmentId = types.StringValue(domain.EnvironmentId)
	data.ServiceId = types.StringValue(domain.ServiceId)

	if domain.TargetPort != 0 {
		data.TargetPort = types.Int64Value(int64(domain.TargetPort))
	} else if data.TargetPort.IsNull() || data.TargetPort.IsUnknown() {
		data.TargetPort = types.Int64Null()
	}

	applyCustomDomainStatus(&data, &domain.Status)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// applyCustomDomainStatus copies Railway's status block (dnsRecords + the
// verified/verificationDnsHost/verificationToken triple) onto the resource
// model. Selection is type-based (see selectTrafficRouteCNAME) so we never
// substitute the TXT verification value for the CNAME target on a
// Railway-side reorder. Called from both Create and Read to keep the two
// state-population paths consistent.
func applyCustomDomainStatus(data **CustomDomainResourceModel, status *CustomDomainStatus) {
	m := *data

	if cname := selectTrafficRouteCNAME(status.DnsRecords); cname != nil {
		m.HostLabel = types.StringValue(cname.Hostlabel)
		m.Zone = types.StringValue(cname.Zone)
		m.DNSRecordValue = types.StringValue(cname.RequiredValue)
	} else {
		m.HostLabel = types.StringNull()
		m.Zone = types.StringNull()
		m.DNSRecordValue = types.StringNull()
	}

	m.Verified = types.BoolValue(status.Verified)

	if status.VerificationDnsHost != "" {
		m.VerificationDnsHost = types.StringValue(status.VerificationDnsHost)
	} else {
		m.VerificationDnsHost = types.StringNull()
	}
	if status.VerificationToken != "" {
		m.VerificationToken = types.StringValue(status.VerificationToken)
	} else {
		m.VerificationToken = types.StringNull()
	}
}

func (r *CustomDomainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data *CustomDomainResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	var domain CustomDomain

	response, err := listCustomDomains(ctx, *r.client, data.EnvironmentId.ValueString(), data.ServiceId.ValueString(), data.ProjectId.ValueString())

	if err != nil {
		if isNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to list custom domains for %q (service_id=%s, environment_id=%s), got error: %s", data.Domain.ValueString(), data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), err))
		return
	}

	for _, customDomain := range response.Domains.CustomDomains {
		if customDomain.Domain == data.Domain.ValueString() {
			domain = customDomain.CustomDomain
			break
		}
	}

	if domain.Id == "" {
		resp.State.RemoveResource(ctx)
		return
	}

	data.Id = types.StringValue(domain.Id)
	data.Domain = types.StringValue(domain.Domain)
	data.EnvironmentId = types.StringValue(domain.EnvironmentId)
	data.ServiceId = types.StringValue(domain.ServiceId)

	if domain.TargetPort != 0 {
		data.TargetPort = types.Int64Value(int64(domain.TargetPort))
	} else if data.TargetPort.IsNull() || data.TargetPort.IsUnknown() {
		data.TargetPort = types.Int64Null()
	}

	applyCustomDomainStatus(&data, &domain.Status)

	service, err := getService(ctx, *r.client, domain.ServiceId)

	if err != nil {
		if isNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read service for custom domain %q (service_id=%s, environment_id=%s), got error: %s", data.Domain.ValueString(), data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), err))
		return
	}

	data.ProjectId = types.StringValue(service.Service.ProjectId)

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *CustomDomainResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan *CustomDomainResourceModel
	var state *CustomDomainResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	if !plan.TargetPort.Equal(state.TargetPort) {
		targetPort := 0
		if !plan.TargetPort.IsNull() && !plan.TargetPort.IsUnknown() {
			targetPort = int(plan.TargetPort.ValueInt64())
		}

		_, err := updateCustomDomain(ctx, *r.client, plan.EnvironmentId.ValueString(), state.Id.ValueString(), targetPort)

		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to update custom domain (domain=%s, id=%s), got error: %s", plan.Domain.ValueString(), state.Id.ValueString(), err))
			return
		}

		tflog.Debug(ctx, "updated custom domain target port")
	}

	// Read back from API to confirm the update
	response, err := listCustomDomains(ctx, *r.client, plan.EnvironmentId.ValueString(), plan.ServiceId.ValueString(), plan.ProjectId.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read custom domain after update (domain=%s), got error: %s", plan.Domain.ValueString(), err))
		return
	}

	for _, customDomain := range response.Domains.CustomDomains {
		if customDomain.Domain == plan.Domain.ValueString() {
			if customDomain.TargetPort != 0 {
				plan.TargetPort = types.Int64Value(int64(customDomain.TargetPort))
			} else {
				plan.TargetPort = types.Int64Null()
			}
			break
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *CustomDomainResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data *CustomDomainResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	// Railway sometimes answers "Failed to delete ..., please try again".
	err := retryTransientDeleteContext(ctx, 60*time.Second, func() error {
		_, err := deleteCustomDomain(ctx, *r.client, data.Id.ValueString())
		return err
	})

	if err != nil && !isNotFoundOrGone(err) && !isOperationInProgress(err) {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to delete custom domain, got error: %s", err))
		return
	}

	tflog.Debug(ctx, "deleted a custom domain")
}

func (r *CustomDomainResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")

	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		resp.Diagnostics.AddError(
			"Unexpected Import Identifier",
			fmt.Sprintf("Expected import identifier with format: service_id:environment_name:domain. Got: %q", req.ID),
		)

		return
	}

	service, err := getService(ctx, *r.client, parts[0])

	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read service, got error: %s", err))
		return
	}

	projectId := service.Service.ProjectId
	environmentId, err := findEnvironment(ctx, *r.client, projectId, parts[1])

	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read environment, got error: %s", err))
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("domain"), parts[2])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("environment_id"), environmentId)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), projectId)...)
}
