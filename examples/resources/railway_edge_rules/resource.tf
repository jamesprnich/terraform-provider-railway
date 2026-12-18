# Origin lock: allow only requests that carry the secret header your CDN
# adds, and block everything else. Declare the domain first: Railway only
# accepts Edge Rules on a service with a domain routed through its edge.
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

  # Railway runs rules from the lowest priority value up, and "allow" stops
  # evaluation. Rules that must also apply to requests from the CDN go
  # before the allow rule.
  rules = [
    {
      description = "No internal paths from the internet"
      priority    = 1
      conditions  = [{ attribute = "path", operator = "matches", value = "/internal*" }]
      action      = "block"
    },
    {
      description = "Allow requests from the CDN"
      priority    = 2
      conditions = [{
        attribute       = "header"
        header_name     = "x-origin-lock"
        operator        = "eq"
        sensitive_value = var.origin_lock_secret
      }]
      action = "allow"
    },
    {
      # Do not replace these two rules with one "block unless the header
      # equals the secret" rule (match = "none"): Railway skips a header
      # condition when the request has no such header, so requests WITHOUT
      # the header would get through.
      description = "Block everything else"
      priority    = 3
      conditions  = [{ attribute = "path", operator = "matches", value = "*" }]
      action      = "block"
      block       = { status = 403 }
    },
  ]
}
