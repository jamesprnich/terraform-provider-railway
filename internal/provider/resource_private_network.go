package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

var _ resource.Resource = &PrivateNetworkResource{}
var _ resource.ResourceWithImportState = &PrivateNetworkResource{}

func NewPrivateNetworkResource() resource.Resource {
	return &PrivateNetworkResource{}
}

type PrivateNetworkResource struct {
	client *graphql.Client
}

type PrivateNetworkResourceModel struct {
	Id            types.String `tfsdk:"id"`
	ProjectId     types.String `tfsdk:"project_id"`
	EnvironmentId types.String `tfsdk:"environment_id"`
	Name          types.String `tfsdk:"name"`
	DnsName       types.String `tfsdk:"dns_name"`
	NetworkId     types.Int64  `tfsdk:"network_id"`
	Tags          types.List   `tfsdk:"tags"`
}

func (r *PrivateNetworkResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_private_network"
}

func (r *PrivateNetworkResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version:             1,
		MarkdownDescription: "Railway private network. Railway provides one private network per environment (named `railway`); this resource adopts it by name so other resources can reference it. Destroying it only removes it from state.",
		Description:         "Railway private network. Railway provides one private network per environment (named `railway`); this resource adopts it by name so other resources can reference it. Destroying it only removes it from state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the private network (publicId).",
				Description:         "Identifier of the private network (publicId).",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the project the private network belongs to. Required for creation, populated automatically on import.",
				Description:         "Identifier of the project the private network belongs to. Required for creation, populated automatically on import.",
				Optional:            true,
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(uuidRegex(), "must be an id"),
				},
			},
			"environment_id": schema.StringAttribute{
				MarkdownDescription: "Identifier of the environment the private network belongs to.",
				Description:         "Identifier of the environment the private network belongs to.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(uuidRegex(), "must be an id"),
				},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Name of the private network.",
				Description:         "Name of the private network.",
				Required:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"dns_name": schema.StringAttribute{
				MarkdownDescription: "DNS name of the private network.",
				Description:         "DNS name of the private network.",
				Computed:            true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"network_id": schema.Int64Attribute{
				MarkdownDescription: "Numeric network identifier.",
				Description:         "Numeric network identifier.",
				Computed:            true,
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"tags": schema.ListAttribute{
				MarkdownDescription: "Tags Railway reports for the private network. Read-only since v0.12.0: Railway's API can no longer set them.",
				Description:         "Tags Railway reports for the private network. Read-only since v0.12.0: Railway's API can no longer set them.",
				ElementType:         types.StringType,
				Computed:            true,
			},
		},
	}
}

func (r *PrivateNetworkResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	data := providerDataFrom(req.ProviderData, &resp.Diagnostics)
	if data == nil {
		return
	}

	r.client = data.Client
}

// Create adopts the private network Railway already provides in the
// environment. Railway removed the privateNetworkCreateOrGet and
// privateNetworksForEnvironmentDelete mutations from its public API in the
// second half of 2026: every environment now gets its network automatically
// (named "railway"), and the API can only read it.
func (r *PrivateNetworkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data *PrivateNetworkResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	response, err := getPrivateNetworks(ctx, *r.client, data.EnvironmentId.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to list private networks (environment_id=%s), got error: %s", data.EnvironmentId.ValueString(), err))
		return
	}

	var names []string
	for _, network := range response.PrivateNetworks {
		names = append(names, network.Name)
		if network.Name != data.Name.ValueString() {
			continue
		}
		data.Id = types.StringValue(network.PublicId)
		if err := r.readPrivateNetworkState(ctx, data); err != nil {
			resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read private network %q after adopting it, got error: %s", data.Name.ValueString(), err))
			return
		}
		tflog.Debug(ctx, "adopted the environment's existing private network")
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	}

	resp.Diagnostics.AddError(
		"Private network not found",
		fmt.Sprintf("Railway no longer lets the API create private networks: it provides one per environment itself. "+
			"Environment %s has no private network named %q (it has: %s). Set name to one of those.",
			data.EnvironmentId.ValueString(), data.Name.ValueString(), strings.Join(names, ", ")),
	)
}

func (r *PrivateNetworkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data *PrivateNetworkResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	err := r.readPrivateNetworkState(ctx, data)

	if err != nil {
		if isNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read private network (id=%s, environment_id=%s), got error: %s", data.Id.ValueString(), data.EnvironmentId.ValueString(), err))
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Update has nothing to send: every configurable attribute forces
// replacement, and Railway has no mutation to change a network. It re-reads
// so state matches Railway.
func (r *PrivateNetworkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var data *PrivateNetworkResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.readPrivateNetworkState(ctx, data); err != nil {
		resp.Diagnostics.AddError("Client Error", fmt.Sprintf("Unable to read private network, got error: %s", err))
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

// Delete only forgets the network. Railway owns its lifecycle now and the
// API has no delete mutation; the network goes when its environment goes.
func (r *PrivateNetworkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data *PrivateNetworkResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)

	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.AddWarning(
		"Private network left in place on Railway",
		fmt.Sprintf("Railway manages private networks itself and its API cannot delete one. "+
			"Private network %q (id=%s) was removed from state only; it stays in environment %s until the environment is deleted.",
			data.Name.ValueString(), data.Id.ValueString(), data.EnvironmentId.ValueString()),
	)
	tflog.Info(ctx, "private network removed from state only; Railway has no delete mutation")
}

func (r *PrivateNetworkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ":")

	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError(
			"Unexpected Import Identifier",
			fmt.Sprintf("Expected import identifier with format: environment_id:network_public_id. Got: %q", req.ID),
		)

		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("environment_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

// readPrivateNetworkState queries the environment's private networks and populates the model.
func (r *PrivateNetworkResource) readPrivateNetworkState(ctx context.Context, data *PrivateNetworkResourceModel) error {
	response, err := getPrivateNetworks(ctx, *r.client, data.EnvironmentId.ValueString())

	if err != nil {
		return err
	}

	for _, network := range response.PrivateNetworks {
		if network.PublicId != data.Id.ValueString() {
			continue
		}

		data.Name = types.StringValue(network.Name)
		data.DnsName = types.StringValue(network.DnsName)
		data.NetworkId = types.Int64Value(network.NetworkId)
		data.ProjectId = types.StringValue(network.ProjectId)

		tagList, diags := types.ListValueFrom(ctx, types.StringType, network.Tags)
		if diags.HasError() {
			return fmt.Errorf("unable to convert tags: %s", diags.Errors())
		}

		data.Tags = tagList
		return nil
	}

	return &NotFoundError{ResourceType: "private network", Id: data.Id.ValueString()}
}
