package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
)

var _ resource.Resource = &PrivateNetworkEndpointResource{}
var _ resource.ResourceWithImportState = &PrivateNetworkEndpointResource{}

func NewPrivateNetworkEndpointResource() resource.Resource {
	return &PrivateNetworkEndpointResource{}
}

type PrivateNetworkEndpointResource struct {
	client *graphql.Client
}

type PrivateNetworkEndpointResourceModel struct {
	Id               types.String   `tfsdk:"id"`
	PrivateNetworkId types.String   `tfsdk:"private_network_id"`
	ServiceId        types.String   `tfsdk:"service_id"`
	EnvironmentId    types.String   `tfsdk:"environment_id"`
	ServiceName      types.String   `tfsdk:"service_name"`
	DnsName          types.String   `tfsdk:"dns_name"`
	PrivateIps       types.List     `tfsdk:"private_ips"`
	Tags             types.List     `tfsdk:"tags"`
	Timeouts         timeouts.Value `tfsdk:"timeouts"`
}

func (r *PrivateNetworkEndpointResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_private_network_endpoint"
}

func (r *PrivateNetworkEndpointResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version:             1,
		MarkdownDescription: "Railway private network endpoint: a service's address on its environment's private network. Railway creates the endpoint when the service deploys; this resource adopts it and can rename its `dns_name`. Destroying it only removes it from state.",
		Description:         "Railway private network endpoint: a service's address on its environment's private network. Railway creates the endpoint when the service deploys; this resource adopts it and can rename its `dns_name`. Destroying it only removes it from state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the private network endpoint (publicId).",
				Description:         "Identifier of the private network endpoint (publicId).",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"private_network_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the private network to connect to.",
				Description:         "Identifier of the private network to connect to.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"service_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the service to connect.",
				Description:         "Identifier of the service to connect.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(uuidRegex(), "must be an id"),
				},
			},
			"environment_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the environment.",
				Description:         "Identifier of the environment.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(uuidRegex(), "must be an id"),
				},
			},
			"service_name": schema.StringAttribute{
				MarkdownDescription: "Not used since v0.12.0: Railway creates the endpoint itself, so there is no create input to send it in. Kept so existing configurations still plan.",
				Description:         "Not used since v0.12.0: Railway creates the endpoint itself, so there is no create input to send it in. Kept so existing configurations still plan.",
				DeprecationMessage:  "service_name is ignored since v0.12.0 and will be removed in a later major release.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"dns_name": schema.StringAttribute{
				MarkdownDescription: "DNS name of the endpoint within the private network. Can be changed via rename.",
				Description:         "DNS name of the endpoint within the private network. Can be changed via rename.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"private_ips": schema.ListAttribute{
				MarkdownDescription: "List of private IP addresses assigned to the endpoint.",
				Description:         "List of private IP addresses assigned to the endpoint.",
				ElementType:         types.StringType,
				Computed:            true,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
			},
			"tags": schema.ListAttribute{
				MarkdownDescription: "Tags Railway reports for the endpoint. Read-only since v0.12.0: Railway's API can no longer set them.",
				Description:         "Tags Railway reports for the endpoint. Read-only since v0.12.0: Railway's API can no longer set them.",
				ElementType:         types.StringType,
				Computed:            true,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
			},
			"timeouts": timeouts.Attributes(ctx, timeouts.Opts{
				Create: true,
				Read:   true,
			}),
		},
	}
}

func (r *PrivateNetworkEndpointResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	data := providerDataFrom(req.ProviderData, &resp.Diagnostics)
	if data == nil {
		return
	}

	r.client = data.Client
}

// Create adopts the endpoint Railway gives a deployed service on the
// environment's private network, then renames it if dns_name is set.
// Railway removed privateNetworkEndpointCreateOrGet and
// privateNetworkEndpointDelete from its public API in the second half of
// 2026; endpoints now appear when the service deploys.
func (r *PrivateNetworkEndpointResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data *PrivateNetworkEndpointResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	planDnsName := data.DnsName

	createTimeout, diags := data.Timeouts.Create(ctx, 5*time.Minute)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Wait for Railway to provision the endpoint (it does so when the service
	// deploys), and for two consecutive reads to agree, so the post-apply
	// refresh sees a warm, consistent GET.
	var endpoint getPrivateNetworkEndpointPrivateNetworkEndpoint
	consecutiveSuccesses := 0
	waitErr := retry.RetryContext(ctx, createTimeout, func() *retry.RetryError {
		readResp, readErr := getPrivateNetworkEndpoint(ctx, *r.client, data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), data.ServiceId.ValueString())
		if readErr != nil && !isNotFound(readErr) {
			consecutiveSuccesses = 0
			return retry.RetryableError(fmt.Errorf("GET endpoint returned error: %w", readErr))
		}
		if readErr != nil || readResp.PrivateNetworkEndpoint.PublicId == "" {
			consecutiveSuccesses = 0
			return retry.RetryableError(errors.New("no private network endpoint for this service yet: Railway creates it once the service has deployed"))
		}
		endpoint = readResp.PrivateNetworkEndpoint
		consecutiveSuccesses++
		if consecutiveSuccesses < 2 {
			return retry.RetryableError(fmt.Errorf("need %d more consecutive successful reads", 2-consecutiveSuccesses))
		}
		return nil
	})
	if waitErr != nil {
		resp.Diagnostics.AddError("Private network endpoint not available",
			fmt.Sprintf("Railway creates a service's private network endpoint itself, when the service deploys; the API can no longer create one. "+
				"No endpoint appeared for service_id=%s in environment_id=%s on private_network_id=%s within the create timeout: %s",
				data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), waitErr))
		return
	}

	data.Id = types.StringValue(endpoint.PublicId)
	data.DnsName = types.StringValue(endpoint.DnsName)
	ipList, diags := types.ListValueFrom(ctx, types.StringType, endpoint.PrivateIps)
	resp.Diagnostics.Append(diags...)
	tagList, diags := types.ListValueFrom(ctx, types.StringType, endpoint.Tags)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	data.PrivateIps = ipList
	data.Tags = tagList
	if data.ServiceName.IsUnknown() {
		data.ServiceName = types.StringNull()
	}

	// Save state before the rename so a failed rename leaves a tracked resource.
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !planDnsName.IsNull() && !planDnsName.IsUnknown() && planDnsName.ValueString() != endpoint.DnsName {
		_, err := renamePrivateNetworkEndpoint(ctx, *r.client, planDnsName.ValueString(), data.Id.ValueString(), data.PrivateNetworkId.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to rename private network endpoint (service_id=%s, environment_id=%s, private_network_id=%s), got error: %s", data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), err))
			return
		}
		data.DnsName = planDnsName
		tflog.Debug(ctx, "renamed private network endpoint")
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *PrivateNetworkEndpointResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data *PrivateNetworkEndpointResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	// Railway's GET endpoint has severe eventual consistency issues — it
	// returns empty data (not a 404 error) for both "resource exists but
	// query is slow" and "resource was actually deleted." Under load the
	// GET can return null for 5+ minutes for existing resources.
	//
	// Unlike AWS/GCP/Azure APIs which return proper 404s for deleted
	// resources, Railway makes it impossible to distinguish consistency
	// lag from actual deletion. Strategy:
	//
	// - Existing resource (has id in state): single GET. If empty,
	//   preserve state — the consistency waiter in Create already
	//   verified the resource exists. If the resource was truly deleted
	//   externally, Terraform's next destroy will handle it.
	// - Import (no id in state): retry with backoff since we need the
	//   API data to populate state.
	//
	// Deletion detection relies on the Delete method and isNotFound
	// errors, not on Read returning empty.
	hasExistingId := !data.Id.IsNull() && !data.Id.IsUnknown() && data.Id.ValueString() != ""

	var endpoint getPrivateNetworkEndpointPrivateNetworkEndpoint

	if hasExistingId {
		response, err := getPrivateNetworkEndpoint(ctx, *r.client, data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), data.ServiceId.ValueString())

		if isNotFound(err) {
			tflog.Info(ctx, "private network endpoint not found, removing from state")
			resp.State.RemoveResource(ctx)
			return
		}

		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read private network endpoint (service_id=%s, environment_id=%s, private_network_id=%s), got error: %s", data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), err))
			return
		}

		if response.PrivateNetworkEndpoint.PublicId == "" {
			tflog.Warn(ctx, "private network endpoint query returned empty data (eventual consistency), preserving existing state")
			return
		}

		endpoint = response.PrivateNetworkEndpoint
	} else {
		readTimeout, diags := data.Timeouts.Read(ctx, 30*time.Second)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}

		err := retry.RetryContext(ctx, readTimeout, func() *retry.RetryError {
			response, readErr := getPrivateNetworkEndpoint(ctx, *r.client, data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), data.ServiceId.ValueString())

			if isNotFound(readErr) {
				return retry.NonRetryableError(readErr)
			}

			if readErr != nil {
				return retry.RetryableError(readErr)
			}

			if response.PrivateNetworkEndpoint.PublicId == "" {
				return retry.RetryableError(fmt.Errorf("endpoint returned with empty PublicId, still propagating"))
			}

			endpoint = response.PrivateNetworkEndpoint
			return nil
		})

		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read private network endpoint during import (service_id=%s, environment_id=%s, private_network_id=%s), got error: %s", data.ServiceId.ValueString(), data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), err))
			return
		}
	}

	data.Id = types.StringValue(endpoint.PublicId)
	data.DnsName = types.StringValue(endpoint.DnsName)

	ipList, diags := types.ListValueFrom(ctx, types.StringType, endpoint.PrivateIps)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	data.PrivateIps = ipList

	tagList, diags := types.ListValueFrom(ctx, types.StringType, endpoint.Tags)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	data.Tags = tagList

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *PrivateNetworkEndpointResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data *PrivateNetworkEndpointResourceModel
	var state *PrivateNetworkEndpointResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	data.Id = state.Id

	// Rename the endpoint if dns_name changed
	if !data.DnsName.Equal(state.DnsName) && !data.DnsName.IsNull() && !data.DnsName.IsUnknown() {
		_, err := renamePrivateNetworkEndpoint(ctx, *r.client, data.DnsName.ValueString(), data.Id.ValueString(), data.PrivateNetworkId.ValueString())

		if err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to rename private network endpoint, got error: %s", err))
			return
		}

		tflog.Debug(ctx, "renamed private network endpoint")
	}

	// Read back the state
	response, err := getPrivateNetworkEndpoint(ctx, *r.client, data.EnvironmentId.ValueString(), data.PrivateNetworkId.ValueString(), data.ServiceId.ValueString())

	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read private network endpoint after update, got error: %s", err))
		return
	}

	endpoint := response.PrivateNetworkEndpoint

	if endpoint.PublicId == "" {
		resp.Diagnostics.AddError("Client Error", "Private network endpoint not found after update")
		return
	}

	data.DnsName = types.StringValue(endpoint.DnsName)

	ipList, diags := types.ListValueFrom(ctx, types.StringType, endpoint.PrivateIps)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	data.PrivateIps = ipList

	tagList, diags := types.ListValueFrom(ctx, types.StringType, endpoint.Tags)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	data.Tags = tagList

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete only forgets the endpoint: Railway owns its lifecycle and the API
// has no delete mutation. The endpoint goes when the service is deleted.
func (r *PrivateNetworkEndpointResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data *PrivateNetworkEndpointResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.AddWarning(
		"Private network endpoint left in place on Railway",
		fmt.Sprintf("Railway manages private network endpoints itself and its API cannot delete one. "+
			"Endpoint %s (service_id=%s) was removed from state only; it stays until the service is deleted.",
			data.Id.ValueString(), data.ServiceId.ValueString()),
	)
	tflog.Info(ctx, "private network endpoint removed from state only; Railway has no delete mutation")
}

func (r *PrivateNetworkEndpointResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")

	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		resp.Diagnostics.AddError(
			"Unexpected Import Identifier",
			fmt.Sprintf("Expected import identifier with format: environment_id:private_network_id:service_id. Got: %q", req.ID),
		)

		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("environment_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("private_network_id"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service_id"), parts[2])...)
}
