# Railway creates a service's endpoint when the service first deploys, so
# depend on the deploy. This adopts the endpoint; destroying the resource
# only removes it from state.
resource "railway_private_network_endpoint" "api" {
  private_network_id = railway_private_network.internal.id
  service_id         = railway_service.api.id
  environment_id     = railway_project.example.default_environment.id

  # Optional
  # dns_name = "api-internal"

  depends_on = [railway_service_instance.api]
}
