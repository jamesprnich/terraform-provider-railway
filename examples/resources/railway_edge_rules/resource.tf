# Origin lock: refuse any request that does not carry the secret header your
# CDN adds. Declare the domain first: Railway only accepts Edge Rules on a
# service with a domain routed through its edge.
variable "origin_lock_secret" {
  type      = string
  sensitive = true
}

resource "railway_custom_domain" "web" {
  domain         = "app.example.com"
  environment_id = railway_project.example.default_environment.id
  service_id     = railway_service.web.id
}

resource "railway_edge_rules" "web" {
  service_id     = railway_service.web.id
  environment_id = railway_project.example.default_environment.id
  depends_on     = [railway_custom_domain.web]

  rules = [
    {
      description = "Origin lock"
      # Lowest priority value runs first. Keep the lock first: an "allow"
      # rule that runs before it lets matching requests skip it.
      priority = 1
      # "none": block when the condition does NOT match, including when the
      # header is missing. A "neq" condition never matches a missing header.
      match = "none"
      conditions = [{
        attribute       = "header"
        header_name     = "x-origin-lock"
        operator        = "eq"
        sensitive_value = var.origin_lock_secret
      }]
      action = "block"
      block  = { status = 403 }
    },
    {
      description = "No internal paths from the internet"
      priority    = 10
      conditions  = [{ attribute = "path", operator = "matches", value = "/internal*" }]
      action      = "block"
    },
  ]
}
