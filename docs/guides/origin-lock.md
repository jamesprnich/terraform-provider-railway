---
page_title: "Origin Lock Guide"
---

# Origin Lock Guide

An origin lock makes a Railway service answer only requests that came through your CDN (for example Cloudflare). The CDN adds a secret header to every request it forwards, and two Railway Edge Rules allow requests that carry it and refuse every other request. Removing the service's `*.up.railway.app` domain closes the other way in.

## 1. Add the secret header at your CDN

Configure your CDN to add a header, for example `X-Origin-Lock: <secret>`, to every request it sends to the origin. Keep the secret in a secret store and pass it to OpenTofu as a sensitive variable.

## 2. Declare the custom domain and the rules

```terraform
variable "origin_lock_secret" {
  type      = string
  sensitive = true
}

resource "railway_custom_domain" "web" {
  domain         = "app.example.com"
  environment_id = var.environment_id
  service_id     = railway_service.web.id
}

resource "railway_edge_rules" "web" {
  service_id     = railway_service.web.id
  environment_id = var.environment_id
  depends_on     = [railway_custom_domain.web]

  rules = [
    {
      description = "Allow requests from the CDN"
      priority    = 1
      conditions = [{
        attribute       = "header"
        header_name     = "x-origin-lock"
        operator        = "eq"
        sensitive_value = var.origin_lock_secret
      }]
      action = "allow"
    },
    {
      description = "Block everything else"
      priority    = 2
      conditions  = [{ attribute = "path", operator = "matches", value = "*" }]
      action      = "block"
    },
  ]
}
```

Points to note:

- **Use two rules: allow the secret, then block everything.** The first rule allows a request whose header equals the secret, and `allow` stops evaluation. The second rule matches every path, so it blocks every other request: one with no header, an empty header, a wrong value or the secret in a different case.
- **Do not use a single "block unless the header equals the secret" rule.** A rule with `match = "none"` (or a `neq` condition) on the header looks equivalent, but it lets requests **without** the header through: Railway does not apply a header condition to a request that does not carry that header, so the rule is skipped and the request reaches your service. Only requests that send a wrong value are blocked. This was observed on Railway in December 2026.
- **Put other rules before the allow rule.** Railway runs rules from the lowest `priority` value up, and `allow` stops evaluation, so a rule placed after the allow rule never runs for requests from your CDN (and every other request is already blocked). For example, to keep `/internal*` private even through the CDN, give that block rule a lower `priority` value than the allow rule. Do not add an `allow` rule before the lock: it lets the requests it matches skip it. Behind a CDN, `client_ip` is the CDN's address, not the visitor's, so do not use it to exempt anyone from the lock.
- **Use `sensitive_value`, not `value`.** OpenTofu then hides the secret in plans and output. It is still stored in plain text in OpenTofu's state, so keep state in an encrypted, access-controlled backend (or use OpenTofu state encryption). Railway also stores it, so anyone who can read the service's settings on Railway can see it.
- **Rules made in Railway's dashboard.** Creating `railway_edge_rules` on a service that already has rules is refused: import them first (`tofu import railway_edge_rules.web <service-id>:<environment-id>`) so the plan shows what changes. A rule edited on Railway in a way this resource cannot represent is reported as a warning and replaced with your configured rules on the next apply.
- **Declare the domain first.** Railway refuses Edge Rules on a service that has no domain routed through its edge. `depends_on` makes OpenTofu create the domain before the rules, and remove the rules before the domain.
- **One `railway_edge_rules` per service and environment.** Railway replaces the whole ruleset on every change, so two resources would overwrite each other.
- **Plan limit.** Railway's plan for the workspace limits the number of rules per service. On the workspace tested (December 2026) the limit was 5; Railway refused a sixth with "6 rules, plan allows 5". The origin lock uses two of them.
- **Rotating the secret** is an in-place update: change the variable and apply. Change the header at the CDN at the same time, because requests with the old value are refused as soon as the apply finishes.

## 3. Check the lock

After the apply, send requests straight to the service's Railway hostname, not through your CDN:

```shell
curl -s -o /dev/null -w '%{http_code}\n' https://<service>.up.railway.app/                              # no header: 403
curl -s -o /dev/null -w '%{http_code}\n' -H 'x-origin-lock: wrong' https://<service>.up.railway.app/   # wrong value: 403
```

Both must answer 403. Then request the site through your CDN and check it answers normally. `TestAccOriginLock_httpRequests` runs these checks on Railway, together with an empty header and the correct secret.

## 4. Remove the `*.up.railway.app` domain

A Railway domain is a `railway_service_domain`. To remove it, delete the resource from your configuration and apply: OpenTofu deletes only that domain. If the domain was created in Railway's dashboard and is not in your state, import it first and then remove it:

```shell
tofu import railway_service_domain.web <service-id>:<environment-name>:<name>.up.railway.app
```

What was tested on Railway (December 2026, `TestAccOriginLock_removeRailwayDomain`) with a service that has a Railway domain, a custom domain and the origin-lock rule:

- Removing the Railway domain deletes only that domain. The custom domain stays attached to the service and OpenTofu plans no change to it.
- The Edge Rules stay in force, because the custom domain is still routed through Railway's edge. Railway accepts them even while the custom domain is not yet verified.
- The removed `*.up.railway.app` hostname then answers 404 from Railway's edge.
- A custom domain's CNAME target (`dns_record_value`, for example `abcd1234.up.railway.app`) is its own hostname, separate from the service's Railway domain, so removing the Railway domain does not change the DNS record your CDN points at.

Railway's edge only serves a custom domain after Railway has verified its DNS. Before that, it answers 404 over HTTPS for that hostname whether or not the Railway domain exists. So, before you remove the Railway domain, check that `railway_custom_domain.web.verified` is `true`.

Not yet proven: that a *verified* custom domain keeps serving after the Railway domain is removed. The provider's tests cannot verify a domain, because that needs a DNS zone the test controls. It is being proven on a real QA deployment whose DNS is controlled. Until then, after removing the Railway domain, request your custom domain through your CDN and confirm it still answers.
