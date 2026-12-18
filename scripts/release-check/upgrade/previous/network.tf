# Private networking as a configuration written for the previous release
# declares it. Railway provisions the network and endpoint itself, so the
# test imports them, which is the state a long-running deployment holds.
resource "railway_private_network" "internal" {
  project_id     = local.project_id
  environment_id = local.environment_id
  name           = "railway"
}

resource "railway_private_network_endpoint" "web" {
  private_network_id = railway_private_network.internal.id
  service_id         = railway_service.web.id
  environment_id     = local.environment_id
  service_name       = railway_service.web.name
}
