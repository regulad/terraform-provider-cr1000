variable "admin_password" {
  type      = string
  sensitive = true
  ephemeral = true
}

resource "cr1000_system" "this" {
  host_name                = "CR1000B"
  domain_name              = "home.example"
  location                 = "Office"
  session_lifetime_seconds = 600
  concurrent_sessions      = 10
  https_port               = 443

  remote_system_log_level = "warning"
  remote_system_log_host  = "192.168.1.10"

  # Raise admin_password_wo_version to write admin_password_wo. Once it is
  # written, give the provider the new password.
  admin_password_wo         = var.admin_password
  admin_password_wo_version = 1
}
