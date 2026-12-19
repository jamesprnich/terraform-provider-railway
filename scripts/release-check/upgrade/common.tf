# Upgrade test configuration, shared by both providers. It is shaped like a
# typical deployment: a project, two services from images, a volume and a
# private network endpoint. scripts/release-check/upgrade-test.sh applies it
# with the previous published release, then plans and applies it with the
# provider built from the commit under test.

variable "name" {
  type = string
}

# Empty: the test creates its own project in var.workspace_id (a workspace
# token). Set: the test uses this existing project (a project token).
variable "project_id" {
  type    = string
  default = ""
}

variable "environment_id" {
  type    = string
  default = ""
}

variable "workspace_id" {
  type    = string
  default = ""
}

provider "railway" {
  # A new project's only environment is a non-fork "production".
  strict_env_scoping = false
}

resource "railway_project" "test" {
  count = var.project_id == "" ? 1 : 0

  name         = var.name
  workspace_id = var.workspace_id == "" ? null : var.workspace_id
}

locals {
  project_id     = var.project_id != "" ? var.project_id : railway_project.test[0].id
  environment_id = var.environment_id != "" ? var.environment_id : railway_project.test[0].default_environment.id
}

resource "railway_service" "web" {
  name           = "${var.name}-web"
  project_id     = local.project_id
  environment_id = local.environment_id
}

resource "railway_service" "worker" {
  name           = "${var.name}-worker"
  project_id     = local.project_id
  environment_id = local.environment_id
}

resource "railway_service_instance" "web" {
  service_id     = railway_service.web.id
  environment_id = local.environment_id
  source_image   = "traefik/whoami:v1.10.3"
}

resource "railway_service_instance" "worker" {
  service_id     = railway_service.worker.id
  environment_id = local.environment_id
  source_image   = "traefik/whoami:v1.10.3"
}

resource "railway_volume" "worker_data" {
  project_id     = local.project_id
  service_id     = railway_service.worker.id
  environment_id = local.environment_id
  mount_path     = "/data"
}
