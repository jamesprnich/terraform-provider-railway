# Railway provides one private network per environment, named "railway".
# This adopts it; destroying the resource only removes it from state.
resource "railway_private_network" "internal" {
  project_id     = railway_project.example.id
  environment_id = railway_project.example.default_environment.id
  name           = "railway"
}
