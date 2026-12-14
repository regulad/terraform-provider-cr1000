# No dynamic DNS entries: whatever else is added on the router is removed.
resource "cr1000_dynamic_dns" "this" {
  entries = {}
}

# Or entries, by the host name each updates:
variable "dyndns_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "cr1000_dynamic_dns" "home" {
  entries = {
    "home.example.com" = {
      service   = "dyndns"
      user_name = "example"

      # Raise password_wo_version to write password_wo.
      password_wo         = var.dyndns_password
      password_wo_version = 1
    }
  }
}
