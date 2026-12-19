# The same configuration after the CHANGELOG's upgrade steps for this
# release. When a release adds an upgrade step, apply it here.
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

  # 0.12.0: the endpoint exists once the service has deployed.
  depends_on = [railway_service_instance.web]
}
